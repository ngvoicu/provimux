package provimux

// Provimux: who reaches the API, and the config and logins kept owner-only, on the real gateway (cmd/server,
// built once by drainBinary) on a free port of 127.0.0.1. No provider is called: the cases read /v1/models.

import (
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	osexec "os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

type accessGateway struct {
	t      *testing.T
	dir    string
	path   string
	base   string
	logBuf *lockedBuffer
	exited chan struct{}
	code   int
}

// accessConfigYAML is a config with the given server.host and access section.
func accessConfigYAML(host string, port int, access string, authDir string) string {
	return fmt.Sprintf(`config-version: 8
models:
  live-lists: false
  published-lists: false
server:
  host: %q
  port: %d
management:
  disable-control-panel: true
oauth:
  auth-dir: %q
%s`, host, port, authDir, access)
}

// startAccessGateway starts the gateway with the given config text (written 0600 unless mode says otherwise)
// and, when wantReady, waits until it answers HTTP.
func startAccessGateway(t *testing.T, dir string, cfgText string, mode os.FileMode, port int, wantReady bool) *accessGateway {
	t.Helper()
	bin := drainBinary(t)
	base := fmt.Sprintf("http://127.0.0.1:%d", port)
	if strings.Contains(cfgText, `host: "::1"`) {
		base = fmt.Sprintf("http://[::1]:%d", port)
	}
	g := &accessGateway{t: t, dir: dir, path: filepath.Join(dir, "config.yaml"), base: base,
		logBuf: &lockedBuffer{}, exited: make(chan struct{}), code: -1}
	if err := os.WriteFile(g.path, []byte(cfgText), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(g.path, mode); err != nil {
		t.Fatal(err)
	}
	cmd := osexec.Command(bin, "--config", g.path, "--local-model")
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "HOME="+dir, "MANAGEMENT_PASSWORD=")
	cmd.Stdout, cmd.Stderr = g.logBuf, g.logBuf
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	go func() {
		_ = cmd.Wait()
		g.code = cmd.ProcessState.ExitCode()
		close(g.exited)
	}()
	t.Cleanup(func() {
		_ = cmd.Process.Kill()
		<-g.exited
		if t.Failed() {
			t.Logf("gateway log:\n%s", g.logBuf.String())
		}
	})
	if !wantReady {
		return g
	}
	deadline := time.Now().Add(60 * time.Second)
	for time.Now().Before(deadline) {
		select {
		case <-g.exited:
			t.Fatalf("gateway exited (%d) before it was ready", g.code)
		default:
		}
		if resp, err := http.Get(g.base + "/"); err == nil {
			_ = resp.Body.Close()
			return g
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatal("gateway did not answer within 60 s")
	return nil
}

// models is the status of GET /v1/models with key ("" for none).
func (g *accessGateway) models(key string) int {
	g.t.Helper()
	req, _ := http.NewRequest(http.MethodGet, g.base+"/v1/models", nil)
	if key != "" {
		req.Header.Set("Authorization", "Bearer "+key)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		g.t.Fatalf("GET /v1/models: %v", err)
	}
	_, _ = io.Copy(io.Discard, resp.Body)
	_ = resp.Body.Close()
	return resp.StatusCode
}

// eventually waits until models(key) is want (a reload is applied a moment after the file changes).
func (g *accessGateway) eventually(key string, want int) {
	g.t.Helper()
	deadline := time.Now().Add(20 * time.Second)
	got := 0
	for time.Now().Before(deadline) {
		if got = g.models(key); got == want {
			return
		}
		time.Sleep(100 * time.Millisecond)
	}
	g.t.Fatalf("GET /v1/models with key %q: %d, want %d", key, got, want)
}

// rewrite replaces the config file, as an operator's editor does, once the gateway watches it.
func (g *accessGateway) rewrite(cfgText string) {
	g.t.Helper()
	deadline := time.Now().Add(30 * time.Second)
	for !strings.Contains(g.logBuf.String(), "file watcher started") {
		if time.Now().After(deadline) {
			g.t.Fatal("the gateway did not start watching its config")
		}
		time.Sleep(50 * time.Millisecond)
	}
	time.Sleep(time.Second)
	if err := os.WriteFile(g.path, []byte(cfgText), 0o600); err != nil {
		g.t.Fatal(err)
	}
}

func TestAccessEmptyClientKeyListRefusesEveryRequest(t *testing.T) {
	dir := t.TempDir()
	port := freePort(t)
	g := startAccessGateway(t, dir, accessConfigYAML("127.0.0.1", port, "access:\n  api-keys: []\n", filepath.Join(dir, "auths")), 0o600, port, true)
	for _, key := range []string{"", "anything-at-all-1"} {
		if got := g.models(key); got != http.StatusUnauthorized {
			t.Fatalf("empty list, key %q: %d, want 401", key, got)
		}
	}
	if !strings.Contains(g.logBuf.String(), "access.api-keys is empty: every request to the API is refused") {
		t.Fatal("the log does not say that the empty list refuses every request")
	}
}

// The README's promise, on a running gateway: removing a key shuts out only that person, and removing the last
// key shuts out everyone.
func TestAccessRemovingTheLastKeyShutsOutEveryone(t *testing.T) {
	dir := t.TempDir()
	port := freePort(t)
	auth := filepath.Join(dir, "auths")
	two := accessConfigYAML("127.0.0.1", port, "access:\n  api-keys:\n    - \"key-of-ana-0001\"\n    - \"key-of-bo-00002\"\n", auth)
	g := startAccessGateway(t, dir, two, 0o600, port, true)
	g.eventually("key-of-ana-0001", http.StatusOK)
	g.eventually("key-of-bo-00002", http.StatusOK)

	g.rewrite(accessConfigYAML("127.0.0.1", port, "access:\n  api-keys:\n    - \"key-of-bo-00002\"\n", auth))
	g.eventually("key-of-ana-0001", http.StatusUnauthorized)
	if got := g.models("key-of-bo-00002"); got != http.StatusOK {
		t.Fatalf("bo after removing ana: %d, want 200", got)
	}

	g.rewrite(accessConfigYAML("127.0.0.1", port, "access:\n  api-keys: []\n", auth))
	g.eventually("key-of-bo-00002", http.StatusUnauthorized)
	if got := g.models(""); got != http.StatusUnauthorized {
		t.Fatalf("no key after removing the last key: %d, want 401", got)
	}
}

func TestAccessAllowUnauthenticatedOnLoopback(t *testing.T) {
	dir := t.TempDir()
	port := freePort(t)
	g := startAccessGateway(t, dir, accessConfigYAML("127.0.0.1", port, "access:\n  allow-unauthenticated: true\n  api-keys: []\n", filepath.Join(dir, "auths")), 0o600, port, true)
	if got := g.models(""); got != http.StatusOK {
		t.Fatalf("allow-unauthenticated on 127.0.0.1, no key: %d, want 200", got)
	}
	if !strings.Contains(g.logBuf.String(), "access.allow-unauthenticated is on") {
		t.Fatal("the log does not say the API answers without a client key")
	}
}

// ::1 is a loopback listener too (it used to fail with "too many colons in address").
func TestAccessAllowUnauthenticatedOnIPv6Loopback(t *testing.T) {
	if ln, err := net.Listen("tcp", "[::1]:0"); err != nil {
		t.Skipf("no IPv6 loopback here: %v", err)
	} else {
		_ = ln.Close()
	}
	dir := t.TempDir()
	port := freePort(t)
	g := startAccessGateway(t, dir, accessConfigYAML("::1", port, "access:\n  allow-unauthenticated: true\n  api-keys: []\n", filepath.Join(dir, "auths")), 0o600, port, true)
	if got := g.models(""); got != http.StatusOK {
		t.Fatalf("allow-unauthenticated on ::1, no key: %d, want 200", got)
	}
}

// On a listener other machines can reach, the setting keeps the gateway from starting, with a clear message.
func TestAccessAllowUnauthenticatedOffLoopbackDoesNotStart(t *testing.T) {
	for _, host := range []string{"", "0.0.0.0"} {
		t.Run(fmt.Sprintf("host %q", host), func(t *testing.T) {
			dir := t.TempDir()
			port := freePort(t)
			g := startAccessGateway(t, dir, accessConfigYAML(host, port, "access:\n  allow-unauthenticated: true\n  api-keys: []\n", filepath.Join(dir, "auths")), 0o600, port, false)
			select {
			case <-g.exited:
			case <-time.After(60 * time.Second):
				t.Fatal("the gateway kept running")
			}
			if g.code == 0 {
				t.Fatal("exit status 0, want a failure")
			}
			log := g.logBuf.String()
			for _, want := range []string{"access.allow-unauthenticated: true serves requests without a client key",
				"only on a loopback listener", "Set server.host: \"127.0.0.1\""} {
				if !strings.Contains(log, want) {
					t.Fatalf("log does not say %q:\n%s", want, log)
				}
			}
		})
	}
}

// Decided at start, from the listener really bound: a gateway started on every interface, then reloaded with
// host 127.0.0.1 and the opt-in, keeps its socket and keeps refusing requests without a key.
func TestAccessReloadCannotOpenAGatewayOffLoopback(t *testing.T) {
	dir := t.TempDir()
	port := freePort(t)
	auth := filepath.Join(dir, "auths")
	g := startAccessGateway(t, dir, accessConfigYAML("0.0.0.0", port, "access:\n  api-keys: [\"key-of-ana-0001\"]\n", auth), 0o600, port, true)
	g.eventually("key-of-ana-0001", http.StatusOK)
	g.rewrite(accessConfigYAML("127.0.0.1", port, "access:\n  allow-unauthenticated: true\n  api-keys: []\n", auth))
	g.eventually("key-of-ana-0001", http.StatusUnauthorized) // the reload is applied
	if got := g.models(""); got != http.StatusUnauthorized {
		t.Fatalf("no key after the reload: %d, want 401", got)
	}
	if !strings.Contains(g.logBuf.String(), "needs a restart") {
		t.Fatal("the log does not say the opt-in needs a restart")
	}
}

// The config is set to 0600 at start (and the log says so); a new auth folder is created 0700; in an existing one
// only the files Provimux writes are set to 0600, and an unrelated helper keeps its mode.
func TestAccessConfigAndAuthDirOwnerOnlyAtStart(t *testing.T) {
	dir := t.TempDir()
	port := freePort(t)
	auth := filepath.Join(dir, "auths")
	g := startAccessGateway(t, dir, accessConfigYAML("127.0.0.1", port, "access:\n  api-keys: [\"key-of-ana-0001\"]\n", auth), 0o644, port, true)
	g.eventually("key-of-ana-0001", http.StatusOK)
	if got := fileMode(t, g.path); got != 0o600 {
		t.Fatalf("config mode %04o after start, want 0600", got)
	}
	if !strings.Contains(g.logBuf.String(), "was readable by other users (mode 0644)") {
		t.Fatal("the log does not say the config was made owner-only")
	}
	if got := fileMode(t, auth); got != 0o700 {
		t.Fatalf("new auth dir %04o, want 0700", got)
	}

	dir2 := t.TempDir()
	port2 := freePort(t)
	auth2 := filepath.Join(dir2, "auths")
	if err := os.Mkdir(auth2, 0o755); err != nil {
		t.Fatal(err)
	}
	modes := map[string]os.FileMode{"login.json": 0o644, "helper.sh": 0o755, "notes.txt": 0o644}
	for name, perm := range modes {
		path := filepath.Join(auth2, name)
		if err := os.WriteFile(path, []byte("{}"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(path, perm); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Chmod(auth2, 0o755); err != nil {
		t.Fatal(err)
	}
	g2 := startAccessGateway(t, dir2, accessConfigYAML("127.0.0.1", port2, "access:\n  api-keys: [\"key-of-ana-0001\"]\n", auth2), 0o600, port2, true)
	g2.eventually("key-of-ana-0001", http.StatusOK)
	for name, want := range map[string]os.FileMode{"login.json": 0o600, "helper.sh": 0o755, "notes.txt": 0o644} {
		if got := fileMode(t, filepath.Join(auth2, name)); got != want {
			t.Errorf("%s: %04o, want %04o", name, got, want)
		}
	}
	if got := fileMode(t, auth2); got != 0o755 {
		t.Errorf("existing auth dir %04o, want it kept at 0755", got)
	}
	if !strings.Contains(g2.logBuf.String(), "readable by their owner only (0600)") {
		t.Fatal("the log does not say the login file was made owner-only")
	}
}

func fileMode(t *testing.T, path string) os.FileMode {
	t.Helper()
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	return info.Mode().Perm()
}
