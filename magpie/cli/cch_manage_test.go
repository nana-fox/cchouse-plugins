package cli

import (
	"bufio"
	"encoding/json"
	"net"
	"strings"
	"testing"
	"time"
)

const firstCheck = `{"seq":1,"action":"recheck","body":{}}`
const secondRead = `{"seq":2,"action":"inspect","body":{}}`

func TestCCHFrame(t *testing.T) {
	jump := []byte(strings.Replace(secondRead, "2", "3", 1))
	for _, prev := range []uint64{1, 3, 4} {
		if _, _, ok := cchRequest(jump, prev); ok != (prev == 1) {
			t.Fatal("sequence")
		}
	}
	for _, bad := range []string{
		"", "null", "{", firstCheck + "{}", firstCheck + "\xff", secondRead,
		strings.Replace(firstCheck, "1", "0", 1), strings.Replace(firstCheck, "1", "1.0", 1),
		strings.Replace(firstCheck, "1", "1e0", 1), strings.Replace(firstCheck, "1", "18446744073709551616", 1),
		strings.Replace(firstCheck, "seq", "SEQ", 1), strings.Replace(firstCheck, "recheck", "save", 1),
		strings.Replace(firstCheck, "recheck", "reset", 1), strings.Replace(firstCheck, "recheck", "remove", 1),
		strings.Replace(firstCheck, "{}", "null", 1), strings.Replace(firstCheck, "{}", `{"x":1}`, 1),
		`{"seq":1,"seq":1,"action":"inspect","body":{}}`,
		`{"seq":1,"action":"inspect","body":{},"bo\u0064y":{}}`,
		`{"seq":1,"action":"inspect","body":{},"extra":null}`,
		`{"seq":1,"action":"inspect","body":[[[[[[[[]]]]]]]]}`,
		`{"seq":1,"action":"inspect"}`,
	} {
		if _, _, ok := cchRequest([]byte(bad), 0); ok {
			t.Error("accepted malformed request")
		}
	}
	for i, frame := range []string{firstCheck, secondRead} {
		_, op, ok := cchRequest([]byte(frame), uint64(i))
		if !ok || (op.action == "recheck") != (i == 0) {
			t.Fatal("valid request rejected")
		}
	}
}

func TestCCHStreamFrames(t *testing.T) {
	for _, bad := range []string{firstCheck + "\n", "{\n", strings.Repeat(" ", 16384), "{", ""} {
		a, b := net.Pipe()
		go cchManage(a, func(force bool) (any, string) {
			if !force {
				return nil, "storage"
			}
			return json.RawMessage(`{"revision":"0123456789abcdef0123456789abcdef","models":"unknown","complete":true,"total":1,"providers":[{"id":"fedcba9876543210fedcba9876543210","name":"Claude Code","source":"discovered","kind":"subscription","model_count":null,"enabled":true}]}`), ""
		}, nil)
		b.SetDeadline(time.Now().Add(4 * time.Second))
		r := bufio.NewReader(b)
		for i, s := range []string{firstCheck, secondRead} {
			if i == 0 {
				s += strings.Repeat(" ", 16383-len(s))
			}
			if _, err := b.Write([]byte(s + "\n")); err != nil {
				t.Fatal(err)
			}
			reply, err := r.ReadString('\n')
			if err != nil || (i == 0 && !strings.HasPrefix(reply, `{"seq":1,"ok":true,"body":{"revision":`)) || (i == 1 && reply != `{"seq":2,"ok":false,"code":"storage"}`+"\n") {
				t.Fatal("frame mismatch")
			}
		}
		if bad != "" {
			b.Write([]byte(bad))
			if _, err := r.ReadByte(); err == nil || strings.Contains(err.Error(), "timeout") {
				t.Fatal("channel not closed")
			}
		}
		b.Close()
	}
}

func TestCCHWriteFrames(t *testing.T) {
	for _, bad := range []string{
		`{"secret":"a","secr\u0065t":"b"}`, `{"id":null}`, `{"secret":42}`, `{"Name":"a"}`, `{"off":"true"}`, `{"headers":{}}`, `{"proxy":"a"}`, `{"from":"b"}`, `{"anthropic":"anything"}`, `{"resolve":"x"}`, `{"secret":"x","secret":"x"}`,
	} {
		if _, _, ok := cchRequest([]byte(`{"seq":2,"action":"save","body":`+bad+`}`), 1); ok {
			t.Fatal("malformed body accepted")
		}
	}
	a, b := net.Pipe()
	defer b.Close()
	if err := b.SetDeadline(time.Now().Add(3 * time.Second)); err != nil {
		t.Fatal(err)
	}
	calls := 0
	go cchManage(a, func(force bool) (any, string) {
		if force {
			return struct{}{}, ""
		}
		return nil, "storage"
	}, func(action string, fields map[string]string) (any, string) {
		calls++
		if action == "reset" && calls == 1 {
			return struct{}{}, ""
		}
		if action == "save" && calls == 2 {
			return nil, "uncertain"
		}
		return nil, "unexpected"
	})
	r := bufio.NewReader(b)
	for i, want := range []string{"", "invalid", "storage", "", "uncertain", "invalid"} {
		action := []string{"recheck", "save", "inspect", "reset", "save", "save"}[i]
		if err := json.NewEncoder(b).Encode(map[string]any{"seq": i + 1, "action": action, "body": map[string]string{}}); err != nil {
			t.Fatal("send")
		}
		line, err := r.ReadBytes('\n')
		var res cchReply
		if err != nil || json.Unmarshal(line, &res) != nil || res.Code != want || res.OK != (want == "") {
			t.Fatalf("write sequence %d", i)
		}
	}
}
