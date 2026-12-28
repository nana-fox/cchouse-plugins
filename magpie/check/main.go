// Run only in a disposable offline Linux arm64 guest with loopback and /proc.
// Usage: check REFERENCE CANDIDATE
package main

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"syscall"
	"time"
)

const message = `{"model":"fixture/demo","max_tokens":16,"messages":[{"role":"user","content":"ping"}],"stream":true}`

func must(err error) {
	if err != nil {
		panic(err)
	}
}

func launch(binary, upstream string) (*http.Client, string, func()) {
	home, err := os.MkdirTemp("", "magpie-")
	must(err)
	endpoint, err := os.MkdirTemp("", "instance-")
	must(err)
	socket := filepath.Join(endpoint, "http.sock")
	if upstream != "" {
		dir := filepath.Join(home, ".config", "magpie")
		must(os.MkdirAll(dir, 0700))
		data := fmt.Sprintf(`{"providers":[{"id":"fixture","name":"fixture","chat":"%s/v1","models":["demo"]},{"id":"shorten","name":"shorten","responses":"%s/v1","models":["demo"]}]}`, upstream, upstream)
		must(os.WriteFile(filepath.Join(dir, "providers.json"), []byte(data), 0600))
	}
	path, err := filepath.Abs(binary)
	must(err)
	cmd := exec.Command(path, "cch-plugin")
	cmd.Args[0] = "magpie"
	cmd.Dir = home
	cmd.Env = []string{"HOME=" + home, "CCH_PLUGIN_DATA=" + home, "CCH_PLUGIN_SOCKET=" + socket,
		"CCH_PLUGIN_ID=magpie", "PATH=/usr/local/bin:/usr/bin:/bin", "LANG=C.UTF-8",
		"USER=cchp-magpie", "LOGNAME=cchp-magpie"}
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	must(cmd.Start())
	client := &http.Client{
		Timeout:       6 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		Transport: &http.Transport{DisableKeepAlives: true, DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, "unix", socket)
		}},
	}
	stop := func() {
		syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		_ = cmd.Wait()
		os.RemoveAll(endpoint)
		os.RemoveAll(home)
	}
	for attempt := range 600 {
		resp, err := client.Get("http://localhost/healthz")
		if err == nil {
			resp.Body.Close()
			if healthy(resp.StatusCode) {
				return client, socket, stop
			}
		}
		if attempt == 599 {
			if err != nil {
				fmt.Println("probe failed", err)
			} else {
				fmt.Println("probe status", resp.StatusCode)
			}
		}
		time.Sleep(20 * time.Millisecond)
	}
	stop()
	panic("health check failed")
}

func healthy(code int) bool { return code >= 200 && code < 300 }

func sample(c *http.Client, method, path, body string) int {
	req, err := http.NewRequest(method, "http://localhost"+path, strings.NewReader(body))
	must(err)
	req.Header.Set("Content-Type", "application/json")
	resp, err := c.Do(req)
	if err != nil {
		fmt.Println(method, path, "request failed")
		return 0
	}
	defer resp.Body.Close()
	_, err = io.Copy(io.Discard, resp.Body)
	must(err)
	fmt.Println(method, path, resp.StatusCode, resp.Header.Get("Content-Type"))
	return resp.StatusCode
}

func routes(binary string, candidate bool) {
	c, socket, stop := launch(binary, "")
	defer stop()
	for _, path := range []string{"/healthz", "/v1/models", "/_magpie/claude-mcp/example", "/v1/models/demo", "/v1/models?limit=1", "/v1/models?key=x",
		"/v1/magpie/keys", "/v1/magpie/admin/", "/v1/magpie/accounts", "/v1/%6dodels", "/v1//models",
		"/v1/./models", "/v1/%2e%2e/v1/models", "/v1/models/", "/v1/messages", "/v1/responses", "/v1/responses/compact"} {
		code := sample(c, "GET", path, "")
		if candidate && ((path == "/healthz" || path == "/v1/models") && code != 200 ||
			path != "/healthz" && path != "/v1/models" && code != 404) {
			panic(path)
		}
	}
	for _, method := range []string{"HEAD", "PUT", "DELETE", "OPTIONS"} {
		if sample(c, method, "/v1/models", "") != 404 && candidate {
			panic(method)
		}
	}
	for _, name := range []string{"messages", "messages?beta=true", "messages/count_tokens", "chat/completions",
		"responses", "responses/compact", "embeddings", "rerank", "images/generations", "images/edits",
		"audio/transcriptions", "audio/translations", "audio/speech", "videos", "decisions", "systemone",
		"models", "messages?key=x", "messages/", "%6dessages", "magpie/keys", "magpie/admin/", "magpie/restart"} {
		code := sample(c, "POST", "/v1/"+name, "{}")
		if candidate && name == "responses/compact" && code != 400 {
			panic("compact validation")
		}
		if candidate && (name == "models" || name == "messages?key=x" || name == "messages/" ||
			name == "%6dessages" || strings.HasPrefix(name, "magpie/")) && code != 404 {
			panic(name)
		}
	}
	for _, path := range []string{"/responses/compact", "/v1/responses/compact/", "/v1/responses/compact?beta=true", "/v1/responses/%63ompact", "/v1/responses//compact"} {
		if sample(c, "POST", path, "{}") != 404 && candidate {
			panic(path)
		}
	}
	if sample(c, "POST", "/_magpie/claude-mcp/example", "{}") != 404 && candidate {
		panic("callback")
	}
	sample(c, "POST", "/v1/messages", message)
	conn, err := net.Dial("unix", socket)
	must(err)
	defer conn.Close()
	conn.SetDeadline(time.Now().Add(12 * time.Second))
	fmt.Fprint(conn, "GET /v1/models HTTP/1.1\r\nHost: local")
	start := time.Now()
	_, err = conn.Read(make([]byte, 1))
	fmt.Println("partial header", time.Since(start).Round(time.Millisecond), err == io.EOF)
	if candidate && err != io.EOF {
		panic("header deadline")
	}
	if !healthy(sample(c, "GET", "/healthz", "")) {
		panic("unhealthy")
	}
}

func compact(binary string, candidate bool) {
	const path = "/v1/responses/compact"
	var calls atomic.Int32
	mock := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		var req struct {
			Model  string
			Input  json.RawMessage
			Stream bool
		}
		if r.Method != "POST" || r.RequestURI != path || json.NewDecoder(r.Body).Decode(&req) != nil || req.Model != "demo" || !strings.Contains(string(req.Input), `"hello"`) || req.Stream {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"id":"resp_demo","object":"response.compaction","output":[{"type":"compaction","id":"cmp_demo","encrypted_content":"opaque-demo"}],"usage":{"input_tokens":2,"output_tokens":1,"total_tokens":3}}`)
	}))
	defer mock.Close()
	c, _, stop := launch(binary, mock.URL)
	defer stop()
	resp, err := c.Post("http://localhost"+path, "application/json", strings.NewReader(`{"model":"shorten/demo","input":"hello"}`))
	must(err)
	defer resp.Body.Close()
	var out struct {
		Object string
		Output []struct {
			Type    string
			Content string `json:"encrypted_content"`
		}
	}
	ok := json.NewDecoder(resp.Body).Decode(&out) == nil && out.Object == "response.compaction" && len(out.Output) == 1 && out.Output[0].Type == "compaction" && out.Output[0].Content == "opaque-demo"
	fmt.Println("compact", resp.StatusCode, "upstream calls", calls.Load(), "item preserved", ok)
	if candidate && (resp.StatusCode != 200 || calls.Load() != 1 || !ok) {
		panic("compact relay")
	}
}

func stream(binary string, candidate bool) {
	cancelled := make(chan struct{}, 1)
	mock := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/chat/completions" {
			http.NotFound(w, r)
			return
		}
		io.Copy(io.Discard, r.Body)
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, "data: {\"id\":\"demo\",\"object\":\"chat.completion.chunk\",\"model\":\"demo\",\"choices\":[{\"index\":0,\"delta\":{\"role\":\"assistant\",\"content\":\"first\"}}]}\n\n")
		w.(http.Flusher).Flush()
		select {
		case <-r.Context().Done():
			cancelled <- struct{}{}
		case <-time.After(9 * time.Second):
		}
	}))
	defer mock.Close()
	c, _, stop := launch(binary, mock.URL)
	defer stop()
	resp, err := c.Post("http://localhost/v1/chat/completions", "application/json", strings.NewReader(message))
	must(err)
	fmt.Println("stream", resp.StatusCode, resp.Header.Get("Content-Type"))
	rd := bufio.NewReader(resp.Body)
	first := false
	for {
		line, err := rd.ReadString('\n')
		if err != nil {
			break
		}
		if strings.Contains(line, "first") {
			first = true
			break
		}
	}
	resp.Body.Close()
	cancel := false
	select {
	case <-cancelled:
		cancel = true
	case <-time.After(3 * time.Second):
	}
	fmt.Println("received first event", first, "upstream cancelled", cancel)
	if !healthy(sample(c, "GET", "/healthz", "")) || candidate && (!first || !cancel) {
		panic("stream check")
	}
}

func main() {
	if len(os.Args) != 3 {
		panic("expected two binaries")
	}
	for i, binary := range os.Args[1:] {
		fmt.Println("checking", i)
		routes(binary, i == 1)
		compact(binary, i == 1)
		stream(binary, i == 1)
	}
	fmt.Println("comparison complete")
}
