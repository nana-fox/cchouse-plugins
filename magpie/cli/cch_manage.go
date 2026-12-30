package cli

import (
	"bufio"
	"bytes"
	"encoding/json"
	"io"
	"net"
	"strconv"
	"time"
	"unicode/utf8"
)

// Read only the three scalar/empty fields. Walking tokens instead of
// unmarshalling a struct also rejects duplicate and case-folded keys. No
// value can nest past the empty object, including in an unknown field.
func cchRequest(line []byte, previous uint64) (seq uint64, action string, ok bool) {
	if !utf8.Valid(line) {
		return
	}
	dec := json.NewDecoder(bytes.NewReader(line))
	dec.UseNumber()
	take := func(want json.Token) bool { v, err := dec.Token(); return err == nil && v == want }
	if !take(json.Delim('{')) {
		return
	}
	seen := map[string]bool{}
	for dec.More() {
		k, err := dec.Token()
		key, _ := k.(string)
		if err != nil || seen[key] {
			return
		}
		seen[key] = true
		switch key {
		case "seq":
			token, _ := dec.Token()
			n, _ := token.(json.Number)
			seq, err = strconv.ParseUint(string(n), 10, 64)
			if err != nil || seq <= previous || (previous == 0 && seq != 1) {
				return
			}
		case "action":
			token, _ := dec.Token()
			if token != "inspect" && token != "recheck" && token != "console" {
				return
			}
			action = token.(string)
		case "body":
			if !take(json.Delim('{')) || !take(json.Delim('}')) {
				return
			}
		default:
			return
		}
	}
	if len(seen) != 3 || !take(json.Delim('}')) {
		return
	}
	_, err := dec.Token()
	return seq, action, err == io.EOF
}

type cchReply struct {
	Seq  uint64 `json:"seq"`
	OK   bool   `json:"ok"`
	Body any    `json:"body,omitempty"`
	Code string `json:"code,omitempty"`
}

func cchManage(conn net.Conn, collect func(string) (any, string)) {
	defer conn.Close()
	r := bufio.NewReaderSize(conn, 16<<10)
	var prev uint64
	for {
		// No timeout between requests. A partial frame cannot hold the reader.
		if conn.SetReadDeadline(time.Time{}) != nil {
			return
		}
		if _, err := r.Peek(1); err != nil {
			return
		}
		if conn.SetReadDeadline(time.Now().Add(2*time.Second)) != nil {
			return
		}
		line, err := r.ReadSlice('\n')
		if err != nil {
			return
		}
		seq, action, valid := cchRequest(line, prev)
		if !valid {
			return
		}
		prev = seq
		limit := 4 * time.Second
		if action == "recheck" {
			limit = 7500 * time.Millisecond
		}
		if conn.SetWriteDeadline(time.Now().Add(limit)) != nil {
			return
		}
		body, code := collect(action)
		msg := cchReply{Seq: seq, OK: code == "", Body: body}
		if code != "" {
			msg.Body = nil
			msg.Code = "unavailable"
			if code == "storage" {
				msg.Code = code
			}
		}
		out, err := json.Marshal(msg)
		if err != nil || len(out) >= 64<<10 {
			return
		}
		if _, err = conn.Write(append(out, '\n')); err != nil {
			return
		}
	}
}
