// Offline Linux integration check. Run as root in a disposable guest only.
// The launcher is root, the plugin and every probe run as uid 1200.
package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
)

func must(err error) {
	if err != nil {
		panic(err)
	}
}

func check(ok bool, why string) {
	if !ok {
		panic(why)
	}
}

func put(path, data string, mode os.FileMode) {
	must(os.WriteFile(path, []byte(data), mode))
	must(os.Chown(path, 1200, 1200))
}

type service struct {
	home   string
	client *http.Client
	conn   net.Conn
	reader *bufio.Reader
	seq    int
	stop   func()
}

func launch(kind int) *service { return start(kind, "") }

func start(kind int, home string) *service {
	if home == "" {
		var err error
		home, err = os.MkdirTemp("", "service-")
		must(err)
		must(os.Chown(home, 1200, 1200))
		for _, sub := range []string{".config", ".config/magpie", ".claude"} {
			p := filepath.Join(home, sub)
			must(os.Mkdir(p, 0700))
			must(os.Chown(p, 1200, 1200))
		}
	}
	socket := home + fmt.Sprintf("/api-%d", time.Now().UnixNano())
	s := &service{home: home}
	cmd := exec.Command(os.Args[1], "cch-plugin", "--cch-manage-v1")
	cmd.Dir = home
	cmd.Env = []string{"HOME=" + home, "CCH_PLUGIN_DATA=" + home, "CCH_PLUGIN_SOCKET=" + socket, "CCH_PLUGIN_ID=magpie", "PATH=" + home + ":/usr/bin:/bin", "USER=cchp-magpie"}
	if os.Geteuid() == 0 {
		cmd.SysProcAttr = &syscall.SysProcAttr{Credential: &syscall.Credential{Uid: 1200, Gid: 1200}}
	}
	if _, err := os.Stat("/tmp/fixture-ca.pem"); err == nil {
		cmd.Env = append(cmd.Env, "SSL_CERT_FILE=/tmp/fixture-ca.pem")
	}
	var logs bytes.Buffer
	cmd.Stdout, cmd.Stderr = &logs, &logs
	if kind > 0 {
		pair, err := syscall.Socketpair(syscall.AF_UNIX, kind|syscall.SOCK_CLOEXEC, 0)
		must(err)
		peer := os.NewFile(uintptr(pair[0]), "launcher")
		s.conn, err = net.FileConn(peer)
		must(err)
		peer.Close()
		s.reader = bufio.NewReader(s.conn)
		cmd.ExtraFiles = []*os.File{os.NewFile(uintptr(pair[1]), "child")}
		var st syscall.Stat_t
		must(syscall.Fstat(pair[1], &st))
		cmd.Env = append(cmd.Env, fmt.Sprintf("MANAGE_INODE=%d", st.Ino))
	} else if kind < 0 {
		f, err := os.Open("/dev/null")
		must(err)
		cmd.ExtraFiles = []*os.File{f}
	}
	must(cmd.Start())
	for _, f := range cmd.ExtraFiles {
		f.Close()
	}
	s.client = &http.Client{Timeout: 2 * time.Second, Transport: &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "unix", socket)
	}}}
	s.stop = func() {
		if s.conn != nil {
			s.conn.Close()
		}
		cmd.Process.Kill()
		cmd.Wait()
		private(logs.String())
	}
	for i := 0; i < 150; i++ {
		if _, err := os.Stat(socket); err == nil {
			return s
		}
		time.Sleep(20 * time.Millisecond)
	}
	s.stop()
	panic("model service did not start")
}

func private(s string) {
	for _, needle := range []string{"example.invalid", "13700000000", "fake-SECRET", "hidden-plan", "private-error", "cch-first.example.com", "cch-second.example.com", "cch-no-cert.invalid", "private-route", "private-jump"} {
		check(!strings.Contains(s, needle), "leaked identity, config or diagnostic")
	}
}

func (s *service) models() {
	resp, err := s.client.Get("http://plugin/v1/models")
	must(err)
	defer resp.Body.Close()
	check(resp.StatusCode == 200, "models unavailable")
}

type reply struct {
	Seq  int
	OK   bool
	Code string
	Body struct {
		Revision  string
		Complete  bool
		Total     int
		Models    string
		Providers []struct {
			ID, Name   string
			ModelCount *int `json:"model_count"`
		}
	}
}

func (s *service) send(action string) {
	s.seq++
	must(s.conn.SetDeadline(time.Now().Add(8 * time.Second)))
	_, err := fmt.Fprintf(s.conn, "{\"seq\":%d,\"action\":%q,\"body\":{}}\n", s.seq, action)
	must(err)
}

func (s *service) receive(complete bool, total int) reply {
	line, err := s.reader.ReadString('\n')
	must(err)
	private(line)
	var r reply
	must(json.Unmarshal([]byte(line), &r))
	if !r.OK || r.Seq != s.seq || r.Body.Total != total || r.Body.Complete != complete {
		panic(fmt.Sprintf("seq=%d ok=%t complete=%t total=%d, expected %d %t %d", r.Seq, r.OK, r.Body.Complete, r.Body.Total, s.seq, complete, total))
	}
	return r
}

func (s *service) read(action string, complete bool, total int) reply {
	s.send(action)
	return s.receive(complete, total)
}

const helper = `#!/bin/sh
for f in /proc/$$/fd/*; do
 if [ "$(readlink "$f")" = "socket:[$MANAGE_INODE]" ]; then touch "$HOME/leak"; fi
done
echo private-error >&2
case "$(cat "$HOME/mode")" in
 hang) touch "$HOME/started"; trap '' TERM; sleep 30 & wait ;;
 silent) exit 0 ;;
 missing) echo '{"loggedIn":false}' ;;
 error) echo '{"loggedIn":true}'; exit 2 ;;
 out) echo '{"loggedIn":false}'; exit 1 ;;
 *) echo '{"loggedIn":true,"email":"person@example.invalid","subscriptionType":"hidden-plan"}' ;;
esac
`

func main() {
	if os.Geteuid() == 1200 && len(os.Args) == 3 && os.Args[2] == "untrusted" {
		s := launch(syscall.SOCK_STREAM)
		defer s.stop()
		s.models()
		s.send("inspect")
		must(s.conn.SetDeadline(time.Now().Add(500 * time.Millisecond)))
		_, err := s.reader.ReadByte()
		if timeout, ok := err.(net.Error); !ok || !timeout.Timeout() {
			panic("non-root fd was used or closed")
		}
		return
	}
	check(os.Geteuid() == 0 && len(os.Args) == 2, "need root launcher and binary")
	writes()
	removeWhileStreaming()
	recipients()
	untrusted := exec.Command(os.Args[0], os.Args[1], "untrusted")
	untrusted.SysProcAttr = &syscall.SysProcAttr{Credential: &syscall.Credential{Uid: 1200, Gid: 1200}}
	untrusted.Stdout, untrusted.Stderr = os.Stdout, os.Stderr
	must(untrusted.Run())
	fmt.Println("non-root peer ignored")
	for _, k := range []int{0, -1, syscall.SOCK_DGRAM} {
		s := launch(k)
		s.models()
		s.stop()
	}
	fmt.Println("absent, wrong file and datagram descriptors: model service OK")
	s := launch(syscall.SOCK_STREAM)
	defer s.stop()
	s.read("recheck", true, 0)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, `{"id":"demo","model":"demo","choices":[{"message":{"role":"assistant","content":"pong"},"finish_reason":"stop"}]}`)
	}))
	defer upstream.Close()
	config := s.home + "/.config/magpie/providers.json"
	put(config, fmt.Sprintf(`{"providers":[{"id":"fixture","name":"13700000000","chat":"%s/v1","models":["demo"],"key":"fake-SECRET"}]}`, upstream.URL), 0600)
	put(s.home+"/claude", helper, 0700)
	cred := s.home + "/.claude/.credentials.json"
	put(cred, `{"claudeAiOauth":{"accessToken":"fake-SECRET"}}`, 0600)
	must(os.Chmod(cred, 0000))
	s.read("recheck", false, 1)
	must(os.Chmod(cred, 0600))
	for _, mode := range []string{"silent", "missing", "error"} {
		put(s.home+"/mode", mode, 0600)
		s.read("recheck", false, 1)
	}
	put(s.home+"/mode", "hang", 0600)
	start := time.Now()
	s.send("recheck")
	for i := 0; i < 100; i++ {
		if _, err := os.Stat(s.home + "/started"); err == nil {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	_, err := os.Stat(s.home + "/started")
	must(err)
	resp, err := s.client.Post("http://plugin/v1/chat/completions", "application/json", strings.NewReader(`{"model":"fixture/demo","messages":[{"role":"user","content":"ping"}]}`))
	must(err)
	body, err := io.ReadAll(resp.Body)
	must(err)
	resp.Body.Close()
	check(resp.StatusCode == 200 && bytes.Contains(body, []byte("pong")), "local inference failed")
	fmt.Println("inference during blocked recheck", time.Since(start))
	s.receive(false, 1)
	check(time.Since(start) < 8*time.Second, "slow reply")
	fmt.Println("hung probe reply", time.Since(start))
	put(s.home+"/mode", "in", 0600)
	s.read("recheck", true, 2)
	_, err = os.Stat(s.home + "/leak")
	check(os.IsNotExist(err), "inherited management socket")
	_, err = os.Stat(s.home + "/.config/magpie/logins.json")
	check(os.IsNotExist(err), "copied login")
	put(s.home+"/mode", "out", 0600)
	s.read("recheck", true, 1)
	put(s.home+"/.config/magpie/logins.json", `[{"agent":"claude","user":"person@example.invalid","auth":{"claudeAiOauth":{"accessToken":"fake-SECRET"}},"lapsed":"private-error","on":false}]`, 0600)
	start = time.Now()
	for time.Since(start) < 40*time.Second {
		s.read("inspect", true, 1)
		s.models()
		time.Sleep(500 * time.Millisecond)
	}
	s.read("recheck", true, 1)
	fmt.Println("no resurrection", time.Since(start), "last seq", s.seq)
	_, err = s.conn.Write([]byte("{\n"))
	must(err)
	_, err = s.reader.ReadByte()
	check(err == io.EOF, "bad frame must close management")
	s.models()
	fmt.Println("management checks passed")
}

func (s *service) change(action string, fields map[string]string, want string) reply {
	s.seq++
	must(s.conn.SetDeadline(time.Now().Add(5 * time.Second)))
	must(json.NewEncoder(s.conn).Encode(map[string]any{"seq": s.seq, "action": action, "body": fields}))
	line, err := s.reader.ReadString('\n')
	must(err)
	private(line)
	var r reply
	must(json.Unmarshal([]byte(line), &r))
	check(r.Seq == s.seq && r.OK == (want == "") && r.Code == want, "mutation reply")
	return r
}

func contents(path string) string { b, err := os.ReadFile(path); must(err); return string(b) }

func (s *service) list() string {
	res, err := s.client.Get("http://plugin/v1/models")
	must(err)
	defer res.Body.Close()
	b, err := io.ReadAll(res.Body)
	must(err)
	check(res.StatusCode == 200, "bad model response")
	private(string(b))
	return string(b)
}

func writes() {
	const providers = `{"providers":[{"id":"first","name":"First","chat":"http://127.0.0.1:18181/v1","models":["gpt-5"]},{"id":"second","name":"Second","chat":"http://127.0.0.1:18181/v1","models":["gpt-5"]}]}`
	const prefs = `{"picksJoin":["claude"],"pickedModels":{"claude":["first/gpt-5"]}}`
	for _, scenario := range []string{"unused", "selected", "batch", "follow", "on", "off", "rename-id"} {
		func() {
			fmt.Println("client isolation", scenario)
			s := launch(syscall.SOCK_STREAM)
			defer func() { s.stop() }()
			cfg := s.home + "/.config/magpie/providers.json"
			client := s.home + "/.claude/settings.json"
			settings := s.home + "/.config/magpie/settings.json"
			original := `{"model":"first/gpt-5"}`
			if scenario == "unused" {
				original = `{"model":"second/gpt-5"}`
			}
			put(cfg, providers, 0600)
			put(client, original, 0600)
			put(settings, prefs, 0600)
			snap := s.read("inspect", true, 2).Body
			id := snap.Providers[0].ID
			check(strings.Contains(s.list(), "first/gpt-5"), "fixture model missing")
			fields := map[string]string{"id": id, "revision": snap.Revision}
			check(contents(client) == original && contents(settings) == prefs, "inspection changed client")
			switch scenario {
			case "unused", "selected":
				r := s.change("remove", fields, "")
				check(r.Body.Total == 1 && !strings.Contains(s.list(), "first/gpt-5") && strings.Contains(s.list(), "second/gpt-5"), "removal not visible")
				check(contents(client) == original && contents(settings) == prefs, "write changed client")
				s.stop()
				s = start(syscall.SOCK_STREAM, s.home)
				s.read("inspect", true, 1)
				check(!strings.Contains(s.list(), "first/gpt-5"), "removed model after restart")
			case "follow":
				fields = map[string]string{"revision": snap.Revision, "name": "13700000000", "preset": "anthropic", "secret": "fake-SECRET-before"}
				added := s.change("save", fields, "").Body
				check(added.Total == 3 && len(added.Providers) == 3 && added.Providers[2].ModelCount == nil && added.Providers[2].Name == "Anthropic", "add not visible")
				var state struct{ Providers []struct{ ID string } }
				must(json.Unmarshal([]byte(contents(cfg)), &state))
				prefix := state.Providers[2].ID + "/"
				check(strings.Contains(s.list(), prefix), "offline catalog missing")
				fields["id"] = added.Providers[2].ID
				fields["revision"] = added.Revision
				fields["name"] = "Replacement"
				delete(fields, "secret")
				renamed := s.change("save", fields, "").Body
				check(renamed.Providers[2].ID == fields["id"] && strings.Contains(contents(cfg), "fake-SECRET-before") && strings.Contains(contents(cfg), "Replacement") && strings.Contains(s.list(), prefix), "rename changed identity")
				fields["revision"] = renamed.Revision
				fields["secret"] = "fake-SECRET-after"
				fields["base_url"] = "https://api.anthropic.com"
				rotated := s.change("save", fields, "").Body
				check(rotated.Providers[2].ID == fields["id"] && strings.Contains(s.list(), prefix), "rotation changed identity")
				check(contents(client) == original && contents(settings) == prefs, "write changed client")
				s.stop()
				s = start(syscall.SOCK_STREAM, s.home)
				s.read("inspect", true, 3)
				check(strings.Contains(s.list(), prefix) && strings.Contains(contents(cfg), "fake-SECRET-after"), "lost rotation on restart")
				must(filepath.Walk(s.home, func(path string, info os.FileInfo, err error) error {
					must(err)
					if info.Mode().IsRegular() {
						check(!strings.Contains(contents(path), "fake-SECRET-before"), "obsolete key on disk")
					}
					return nil
				}))
			default:
				action := scenario
				body := map[string]any{"id": id, "revision": snap.Revision}
				if scenario == "batch" {
					action = "remove"
					delete(body, "id")
					body["ids"] = []string{id}
				}
				if scenario == "rename-id" {
					action = "save"
					body["from"] = id
					body["id"] = snap.Providers[1].ID
					body["preset"] = "anthropic"
					body["name"] = "changed"
				}
				s.seq++
				must(s.conn.SetDeadline(time.Now().Add(5 * time.Second)))
				must(json.NewEncoder(s.conn).Encode(map[string]any{"seq": s.seq, "action": action, "body": body}))
				_, err := s.reader.ReadByte()
				check(err == io.EOF, "bad frame accepted")
				s.models()
				check(contents(cfg) == providers, "forbidden change")
			}
			time.Sleep(600 * time.Millisecond)
			check(contents(client) == original && contents(settings) == prefs, "indirect client write")
			fmt.Println("unchanged", scenario)
		}()
	}
}

// A local stream holds the old route. New lists must reflect removal
// without interrupting the response that is already in progress.
func removeWhileStreaming() {
	s := launch(syscall.SOCK_STREAM)
	defer s.stop()
	s.client.Timeout = 10 * time.Second
	release := make(chan struct{})
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprintln(w, `data: {"id":"fixture","object":"chat.completion.chunk","model":"demo","choices":[{"index":0,"delta":{"role":"assistant","content":"before"}}]}`)
		fmt.Fprintln(w)
		w.(http.Flusher).Flush()
		select {
		case <-release:
		case <-r.Context().Done():
			return
		}
		fmt.Fprintln(w, `data: {"id":"fixture","object":"chat.completion.chunk","model":"demo","choices":[{"index":0,"delta":{"content":"after"},"finish_reason":"stop"}]}`)
		fmt.Fprint(w, "\n"+"data: [DONE]\n\n")
	}))
	defer up.Close()
	defer func() {
		select {
		case <-release:
		default:
			close(release)
		}
	}()
	put(s.home+"/.config/magpie/providers.json", fmt.Sprintf(`{"providers":[{"id":"stream","name":"stream","chat":"%s/v1","models":["demo"],"key":"fake-SECRET"}]}`, up.URL), 0600)
	snap := s.read("inspect", true, 1).Body
	check(strings.Contains(s.list(), "stream/demo"), "stream fixture missing")
	res, err := s.client.Post("http://plugin/v1/chat/completions", "application/json", strings.NewReader(`{"stream":true,"model":"stream/demo","messages":[{"role":"user","content":"ping"}]}`))
	must(err)
	defer res.Body.Close()
	check(res.StatusCode == 200, "stream request")
	r := bufio.NewReader(res.Body)
	for {
		line, err := r.ReadString('\n')
		must(err)
		if strings.Contains(line, "before") {
			break
		}
	}
	removed := s.change("remove", map[string]string{"id": snap.Providers[0].ID, "revision": snap.Revision}, "")
	check(removed.Body.Total == 0 && removed.Body.Models == "empty" && !strings.Contains(s.list(), "stream/demo"), "stale list during stream")
	close(release)
	tail, err := io.ReadAll(r)
	must(err)
	check(bytes.Contains(tail, []byte("after")) && bytes.Contains(tail, []byte("[DONE]")), "stream interrupted")
	fmt.Println("active stream survived removal")
}

// The throwaway guest resolves the three fixture names to loopback.
// Only the fixture CA is added to the child processes' trust store.
func recipients() {
	var unexpected atomic.Int32
	other := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { unexpected.Add(1) }))
	defer other.Close()
	jump := strings.Replace(other.URL, "127.0.0.1", "cch-second.example.com", 1) + "/private-jump"
	ca := "/tmp/fixture-ca.pem"
	must(os.WriteFile(ca, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: other.Certificate().Raw}), 0644))
	defer os.Remove(ca)
	// The gateway can retry transient failures for a minute. Give each
	// case its own service, home and origin, and overlap only their waits.
	var cases sync.WaitGroup
	for _, scenario := range []string{"redirect", "stream-redirect", "count-redirect", "wrong", "certificate", "connection"} {
		cases.Add(1)
		go func(scenario string) {
			defer cases.Done()
			fmt.Println("recipient", scenario)
			var attempts, success atomic.Int32
			key := "fake-SECRET-old-" + scenario
			up := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if strings.HasPrefix(r.URL.Path, "/private-route-new/v1/messages") && r.Header.Get("x-api-key") == "fake-SECRET-new" {
					success.Add(1)
					w.Header().Set("Content-Type", "application/json")
					io.WriteString(w, `{"id":"msg_sample","type":"message","role":"assistant","model":"demo","content":[{"type":"text","text":"accepted"}],"stop_reason":"end_turn","usage":{"input_tokens":1,"output_tokens":1}}`)
					return
				}
				if !strings.HasPrefix(r.URL.Path, "/private-route/v1/messages") || r.Header.Get("x-api-key") != key {
					unexpected.Add(1)
					w.WriteHeader(400)
					return
				}
				attempts.Add(1)
				if scenario == "wrong" {
					http.Error(w, "model does not support this protocol at "+r.Host+r.URL.Path+" "+key, 400)
					return
				}
				w.Header().Set("Location", jump)
				w.WriteHeader(307)
				io.WriteString(w, "see "+jump)
			}))
			up.Config.ErrorLog = log.New(io.Discard, "", 0)
			up.StartTLS()
			defer up.Close()
			host := "cch-first.example.com"
			if scenario == "certificate" {
				host = "cch-no-cert.invalid"
			}
			if scenario == "connection" {
				up.Close()
			}
			base := strings.Replace(up.URL, "127.0.0.1", host, 1)
			s := launch(syscall.SOCK_STREAM)
			defer s.stop()
			s.client.Timeout = 95 * time.Second
			snap := s.read("inspect", true, 0).Body
			fields := map[string]string{"revision": snap.Revision, "name": "13700000000", "preset": "anthropic", "secret": key, "base_url": base + "/private-route"}
			added := s.change("save", fields, "").Body
			check(added.Total == 1 && added.Providers[0].Name == "自定义服务" && added.Models == "unknown", "custom row")
			var list struct{ Data []struct{ ID string } }
			must(json.Unmarshal([]byte(s.list()), &list))
			check(len(list.Data) > 0 && attempts.Load() == 0, "address was probed or no catalog")
			model := list.Data[0].ID
			post := func(ok bool) {
				path := "/v1/messages"
				if scenario == "count-redirect" {
					path += "/count_tokens"
				}
				request := fmt.Sprintf(`{"model":%q,"messages":[{"role":"user","content":"ping"}],"max_tokens":32,"stream":%t}`, model, scenario == "stream-redirect")
				res, err := s.client.Post("http://plugin"+path, "application/json", strings.NewReader(request))
				must(err)
				defer res.Body.Close()
				data, err := io.ReadAll(res.Body)
				must(err)
				private(string(data))
				private(fmt.Sprint(res.Header))
				fmt.Println("recipient response", scenario, res.StatusCode, "attempts", attempts.Load(), "accepted", success.Load(), "unexpected", unexpected.Load(), "sse error", bytes.Contains(data, []byte("event: error")))
				if ok {
					check(res.StatusCode == 200 && strings.Contains(string(data), "accepted"), "new endpoint not used")
				} else if scenario == "stream-redirect" && res.StatusCode == http.StatusOK {
					// Once a keepalive commits the headers, the gateway reports
					// the refusal as a terminal Anthropic error event.
					check(strings.HasPrefix(res.Header.Get("Content-Type"), "text/event-stream"), "expected SSE")
					stream := strings.TrimSpace(string(data))
					_, tail, found := strings.Cut(stream, "event: error\ndata: ")
					var failure struct {
						Type  string
						Error struct{ Type, Message string }
					}
					check(found && !strings.Contains(stream, "event: content_block") && !strings.Contains(stream, "event: message_stop") &&
						json.Unmarshal([]byte(tail), &failure) == nil && failure.Type == "error" &&
						failure.Error.Type == "api_error" && failure.Error.Message != "", "missing terminal refusal")
				} else {
					check(res.StatusCode >= 400, "refusal not classified")
				}
			}
			post(false)
			check(unexpected.Load() == 0, "credential misdirected")
			if scenario == "certificate" || scenario == "connection" {
				check(attempts.Load() == 0, "unexpected HTTP request")
			} else {
				check(attempts.Load() > 0, "missing attempt")
			}
			if scenario == "wrong" {
				fields["revision"], fields["id"] = added.Revision, added.Providers[0].ID
				fields["base_url"] = base + "/private-route-new"
				s.change("save", fields, "invalid")
				fields["secret"] = "fake-SECRET-new"
				replaced := s.change("save", fields, "").Body
				check(replaced.Providers[0].ID == fields["id"], "moved id")
				post(true)
				check(success.Load() > 0 && unexpected.Load() == 0, "changed destination")
			}
			time.Sleep(300 * time.Millisecond)
			cfg := s.home + "/.config/magpie/providers.json"
			must(filepath.Walk(s.home, func(path string, info os.FileInfo, err error) error {
				must(err)
				if info.Mode().IsRegular() && path != cfg && path != cfg+".bak" {
					private(contents(path))
				}
				return nil
			}))
		}(scenario)
	}
	cases.Wait()
	check(unexpected.Load() == 0, "unexpected destination")
	fmt.Println("HTTPS recipient checks passed")
}
