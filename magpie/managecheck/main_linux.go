// Offline Linux integration check. Run as root in a disposable guest only.
// The launcher is root, the plugin and every probe run as uid 1200.
package main

import (
	"bufio"
	"bytes"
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

func launch(kind int) *service {
	home, err := os.MkdirTemp("", "service-")
	must(err)
	must(os.Chown(home, 1200, 1200))
	for _, sub := range []string{".config", ".config/magpie", ".claude"} {
		p := filepath.Join(home, sub)
		must(os.Mkdir(p, 0700))
		must(os.Chown(p, 1200, 1200))
	}
	socket := home + "/api"
	s := &service{home: home}
	cmd := exec.Command(os.Args[1], "cch-plugin", "--cch-manage-v1", "--cch-web-v1")
	cmd.Dir = home
	cmd.Env = []string{"HOME=" + home, "CCH_PLUGIN_DATA=" + home, "CCH_PLUGIN_SOCKET=" + socket, "CCH_PLUGIN_ID=magpie", "PATH=" + home + ":/usr/bin:/bin", "USER=cchp-magpie"}
	if os.Geteuid() == 0 {
		cmd.SysProcAttr = &syscall.SysProcAttr{Credential: &syscall.Credential{Uid: 1200, Gid: 1200}}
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
	for _, needle := range []string{"example.invalid", "13700000000", "fake-SECRET", "hidden-plan", "private-error"} {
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
	Body struct {
		Complete  bool
		Total     int
		Providers []struct{ ID, Name string }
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

// Even a process sharing the service uid cannot install a session.
func (s *service) webPeer(root bool) {
	path := s.home + "/web.sock"
	stat, err := os.Stat(path)
	must(err)
	check(stat.Mode().Perm() == 0600 && stat.Mode()&os.ModeSocket != 0, "web permissions")
	c, err := net.Dial("unix", path)
	must(err)
	defer c.Close()
	must(c.SetDeadline(time.Now().Add(4 * time.Second)))
	_, err = io.WriteString(c, "C"+strings.Repeat("a", 32)+"\xc0\x00"+strings.Repeat("b", 64))
	if root {
		must(err)
	}
	var reply [1]byte
	n, err := c.Read(reply[:])
	if root {
		must(err)
		check(n == 1 && reply[0] == 'R', "missing readiness")
	} else {
		check(n == 0 && err != nil && !os.IsTimeout(err), "non-root web connection accepted")
	}
}

func main() {
	if os.Geteuid() == 1200 && len(os.Args) == 3 && os.Args[2] == "untrusted" {
		s := launch(syscall.SOCK_STREAM)
		defer s.stop()
		s.models()
		s.webPeer(false)
		s.send("inspect")
		must(s.conn.SetDeadline(time.Now().Add(500 * time.Millisecond)))
		_, err := s.reader.ReadByte()
		if timeout, ok := err.(net.Error); !ok || !timeout.Timeout() {
			panic("non-root fd was used or closed")
		}
		return
	}
	check(os.Geteuid() == 0 && len(os.Args) == 2, "need root launcher and binary")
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
	s.webPeer(true)
	s.models()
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
