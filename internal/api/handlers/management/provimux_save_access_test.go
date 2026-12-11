package management

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
)

// Provimux: the save check of access.allow-unauthenticated (provimux_save_access.go), row by row, through the real
// ConfigV8 (PATCH, PUT, DELETE) and the deprecated PutConfigYAML. A refusal is 422 and leaves the file, its ETag
// and the running config as they were.
//
//  1. Home mode: saved.
//  2. allow-unauthenticated off after the save: saved.
//  3. On, server.host as bound, bound on loopback (a hostname that resolved there included): saved.
//  4. Turned on, server.host as bound, bound off loopback ("", 0.0.0.0, a LAN address): 422.
//  5. On, server.host changed to 127.0.0.1, ::1, [::1] or localhost, in this save or an earlier one: saved.
//  6. Already on, server.host changed to "", 0.0.0.0 or a LAN address: 422.
//  7. On, server.host changed to another hostname: 422, as it is not resolved.
//  8. Refused before the save (a hand edit): saved, an unrelated edit and the fix alike.
//  9. No start recorded: the literal rule alone.

// saveAccessState is the part of a config the check reads.
type saveAccessState struct {
	host string
	open bool // access.allow-unauthenticated
}

func (s saveAccessState) yaml() string {
	return fmt.Sprintf("config-version: 8\nserver:\n  host: %q\n  port: 8317\naccess:\n  allow-unauthenticated: %t\n  api-keys: []\n", s.host, s.open)
}

func (s saveAccessState) patch() string {
	return fmt.Sprintf(`{"server":{"host":%q},"access":{"allow-unauthenticated":%t}}`, s.host, s.open)
}

type saveAccessFixture struct {
	t      *testing.T
	h      *Handler
	router *gin.Engine
	path   string
}

// newSaveAccessFixture is a handler of a config file in state from, started on bound (nil: no start recorded).
func newSaveAccessFixture(t *testing.T, from saveAccessState, bound *provimuxBound, home bool) *saveAccessFixture {
	t.Helper()
	gin.SetMode(gin.TestMode)
	path := filepath.Join(t.TempDir(), "config.yaml")
	if err := os.WriteFile(path, []byte(from.yaml()), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := config.LoadConfig(path)
	if err != nil {
		t.Fatal(err)
	}
	cfg.Home.Enabled = home
	h := &Handler{cfg: cfg, configFilePath: path}
	t.Cleanup(func() { provimuxBoundListeners.Delete(h) })
	if bound != nil {
		h.ProvimuxListenerBound(bound.host, bound.loopback)
	}
	router := gin.New()
	for _, method := range []string{http.MethodGet, http.MethodPut, http.MethodPatch, http.MethodDelete} {
		router.Handle(method, "/v8/management/config", h.ConfigV8)
		router.Handle(method, "/v8/management/config/*path", h.ConfigV8)
	}
	router.PUT("/v0/management/config.yaml", h.PutConfigYAML)
	return &saveAccessFixture{t: t, h: h, router: router, path: path}
}

func (f *saveAccessFixture) do(method, url, body string) *httptest.ResponseRecorder {
	rec := httptest.NewRecorder()
	f.router.ServeHTTP(rec, httptest.NewRequest(method, url, strings.NewReader(body)))
	return rec
}

// save sends one write and checks its answer: 200, or a 422 that changed nothing.
func (f *saveAccessFixture) save(method, url, body string, refused bool) {
	f.t.Helper()
	before, errBefore := os.ReadFile(f.path)
	etag, cfg := f.do(http.MethodGet, "/v8/management/config", "").Header().Get("ETag"), f.h.cfg
	rec := f.do(method, url, body)
	if !refused {
		if rec.Code != http.StatusOK {
			f.t.Fatalf("%s %s %s: %d %s, want 200", method, url, body, rec.Code, rec.Body.String())
		}
		return
	}
	var answer struct{ Error, Message string }
	after, errAfter := os.ReadFile(f.path)
	if rec.Code != http.StatusUnprocessableEntity || json.Unmarshal(rec.Body.Bytes(), &answer) != nil ||
		answer.Error != "invalid_config" || !strings.Contains(answer.Message, `server.host: "127.0.0.1"`) {
		f.t.Fatalf("%s %s %s: %d %s, want 422 invalid_config naming the fix", method, url, body, rec.Code, rec.Body.String())
	}
	if errBefore != nil || errAfter != nil || !bytes.Equal(before, after) || f.h.cfg != cfg ||
		f.do(http.MethodGet, "/v8/management/config", "").Header().Get("ETag") != etag {
		f.t.Fatalf("%s %s %s: the refused save changed the file, its ETag or the running config", method, url, body)
	}
}

func TestProvimuxSaveAccessTable(t *testing.T) {
	type state = saveAccessState
	anywhere := &provimuxBound{"", false}
	loopback := &provimuxBound{"127.0.0.1", true}
	cases := []struct {
		row      int
		from, to state
		bound    *provimuxBound
		home     bool
		refused  bool
	}{
		{1, state{"", false}, state{"", true}, anywhere, true, false},
		{2, state{"127.0.0.1", true}, state{"0.0.0.0", false}, loopback, false, false},
		{3, state{"127.0.0.1", false}, state{"127.0.0.1", true}, loopback, false, false},
		{3, state{"gateway.local", false}, state{"gateway.local", true}, &provimuxBound{"gateway.local", true}, false, false},
		{4, state{"", false}, state{"", true}, anywhere, false, true},
		{4, state{"0.0.0.0", false}, state{"0.0.0.0", true}, &provimuxBound{"0.0.0.0", false}, false, true},
		{4, state{"192.168.1.20", false}, state{"192.168.1.20", true}, &provimuxBound{"192.168.1.20", false}, false, true},
		{4, state{"localhost", false}, state{"localhost", true}, &provimuxBound{"localhost", false}, false, true},
		{5, state{"", false}, state{"127.0.0.1", true}, anywhere, false, false},
		{5, state{"", false}, state{"::1", true}, anywhere, false, false},
		{5, state{"", false}, state{"[::1]", true}, anywhere, false, false},
		{5, state{"", false}, state{"LocalHost", true}, anywhere, false, false},
		{5, state{"127.0.0.1", false}, state{"127.0.0.1", true}, anywhere, false, false}, // host changed by an earlier save
		{6, state{"127.0.0.1", true}, state{"", true}, loopback, false, true},
		{6, state{"127.0.0.1", true}, state{"0.0.0.0", true}, loopback, false, true},
		{6, state{"127.0.0.1", true}, state{"10.0.0.5", true}, loopback, false, true},
		{7, state{"127.0.0.1", true}, state{"gateway.lan", true}, loopback, false, true},
		{8, state{"0.0.0.0", true}, state{"0.0.0.0", true}, &provimuxBound{"0.0.0.0", false}, false, false},
		{8, state{"0.0.0.0", true}, state{"127.0.0.1", true}, &provimuxBound{"0.0.0.0", false}, false, false},
		{9, state{"", false}, state{"", true}, nil, false, true},
		{9, state{"", false}, state{"gateway.local", true}, nil, false, true},
		{9, state{"", false}, state{"localhost", true}, nil, false, false},
		{9, state{"", false}, state{"::1", true}, nil, false, false},
	}
	for _, tc := range cases {
		name := fmt.Sprintf("row %d %+v to %+v", tc.row, tc.from, tc.to)
		t.Run(name+" v8 PATCH", func(t *testing.T) {
			newSaveAccessFixture(t, tc.from, tc.bound, tc.home).save(http.MethodPatch, "/v8/management/config", tc.to.patch(), tc.refused)
		})
		t.Run(name+" v0 PUT config.yaml", func(t *testing.T) {
			newSaveAccessFixture(t, tc.from, tc.bound, tc.home).save(http.MethodPut, "/v0/management/config.yaml", tc.to.yaml(), tc.refused)
		})
	}
}

// Every write method of ConfigV8 reaches the check: a whole document, one path, a deleted path, an unrelated edit.
func TestProvimuxSaveAccessMethods(t *testing.T) {
	anywhere := &provimuxBound{"", false}
	handEdited := saveAccessState{"0.0.0.0", true}
	for _, tc := range []struct {
		name              string
		from              saveAccessState
		bound             *provimuxBound
		method, url, body string
		refused           bool
	}{
		{"PUT the document", saveAccessState{"", false}, anywhere, http.MethodPut, "/v8/management/config",
			`{"config-version":8,"server":{"port":8317},"access":{"allow-unauthenticated":true,"api-keys":[]}}`, true},
		{"PUT the document on loopback", saveAccessState{"", false}, anywhere, http.MethodPut, "/v8/management/config",
			`{"config-version":8,"server":{"host":"127.0.0.1","port":8317},"access":{"allow-unauthenticated":true,"api-keys":[]}}`, false},
		{"PUT the flag", saveAccessState{"", false}, anywhere, http.MethodPut, "/v8/management/config/access/allow-unauthenticated", `true`, true},
		{"PUT the host", saveAccessState{"127.0.0.1", true}, &provimuxBound{"127.0.0.1", true}, http.MethodPut, "/v8/management/config/server/host", `"0.0.0.0"`, true},
		{"DELETE the host", saveAccessState{"127.0.0.1", true}, &provimuxBound{"127.0.0.1", true}, http.MethodDelete, "/v8/management/config/server/host", "", true},
		{"DELETE the flag (row 2)", handEdited, &provimuxBound{"0.0.0.0", false}, http.MethodDelete, "/v8/management/config/access/allow-unauthenticated", "", false},
		{"an unrelated edit (row 8)", handEdited, &provimuxBound{"0.0.0.0", false}, http.MethodPatch, "/v8/management/config/server", `{"port":8319}`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			newSaveAccessFixture(t, tc.from, tc.bound, false).save(tc.method, tc.url, tc.body, tc.refused)
		})
	}
}
