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

// A flat, string-only body keeps both nesting and the writable surface small.
// Unknown actions and fields are protocol errors, never forwarded to a GUI.
type cchOp struct {
	action string
	fields map[string]string
}

func (op cchOp) valid() bool {
	switch op.action {
	case "inspect", "recheck", "reset":
		return len(op.fields) == 0
	case "save", "remove":
		for key := range op.fields {
			switch key {
			case "revision", "id":
			case "preset", "name", "secret", "base_url":
				if op.action != "save" {
					return false
				}
			default:
				return false
			}
		}
		return true
	}
	return false
}

func cchRequest(line []byte, previous uint64) (seq uint64, op cchOp, ok bool) {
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
			v, err := dec.Token()
			if err != nil {
				return
			}
			op.action, _ = v.(string)
		case "body":
			if !take(json.Delim('{')) {
				return
			}
			op.fields = make(map[string]string)
			for dec.More() {
				k, err := dec.Token()
				if err != nil {
					return
				}
				name, _ := k.(string)
				if _, dup := op.fields[name]; dup {
					return
				}
				v, err := dec.Token()
				value, isString := v.(string)
				if err != nil || !isString {
					return
				}
				op.fields[name] = value
			}
			if !take(json.Delim('}')) {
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
	return seq, op, err == io.EOF && op.valid() && (previous != 0 || op.action == "inspect" || op.action == "recheck")
}

type cchReply struct {
	Seq  uint64 `json:"seq"`
	OK   bool   `json:"ok"`
	Body any    `json:"body,omitempty"`
	Code string `json:"code,omitempty"`
}

func cchManage(conn net.Conn, collect func(bool) (any, string), write func(string, map[string]string) (any, string)) {
	defer conn.Close()
	r := bufio.NewReaderSize(conn, 16<<10)
	var prev uint64
	var inspected, repair bool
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
			clear(line)
			return
		}
		seq, op, valid := cchRequest(line, prev)
		clear(line)
		if !valid {
			return
		}
		prev = seq
		limit := 4 * time.Second
		if op.action == "recheck" {
			limit = 7500 * time.Millisecond
		}
		if conn.SetWriteDeadline(time.Now().Add(limit)) != nil {
			return
		}
		var body any
		var code string
		switch op.action {
		case "inspect", "recheck":
			body, code = collect(op.action == "recheck")
			repair = op.action == "inspect" && code == "storage"
			if op.action == "inspect" || code != "" {
				inspected = code == ""
			}
		default:
			if (op.action == "reset" && !repair) || (op.action != "reset" && !inspected) {
				code = "invalid"
			} else {
				body, code = write(op.action, op.fields)
			}
			repair = false
			inspected = code == "" || (inspected && (code == "exists" || code == "invalid"))
		}
		msg := cchReply{Seq: seq, OK: code == "", Body: body}
		if code != "" {
			msg.Body = nil
			msg.Code = "unavailable"
			switch code {
			case "storage", "invalid", "exists", "uncertain", "stale":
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
