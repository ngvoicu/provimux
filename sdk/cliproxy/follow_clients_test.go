package cliproxy

import (
	"bytes"
	"context"
	"fmt"
	moejson "github.com/MoeForge/moego/json"
	cfgaccess "github.com/router-for-me/CLIProxyAPI/v8/internal/access/config_access"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/logging"
	access "github.com/router-for-me/CLIProxyAPI/v8/sdk/access"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/api/handlers"
	"io"
	"net/http"
	"strings"
	"testing"
)

func followCall(t *testing.T, h *sentHarness, method, path, body, key, ua string) (int, []byte, http.Header) {
	return followCallProto(t, h, method, path, body, key, ua, "")
}

func followCallProto(t *testing.T, h *sentHarness, method, path, body, key, ua, proto string) (int, []byte, http.Header) {
	t.Helper()
	r, _ := http.NewRequest(method, h.server.URL+path, strings.NewReader(body))
	if key != "" {
		r.Header.Set("Authorization", "Bearer "+key)
	}
	if ua != "" {
		r.Header.Set("User-Agent", ua)
	}
	if proto != "" {
		r.Header.Set(handlers.ProvimuxProtocolHeader, proto)
	}
	if body != "" {
		r.Header.Set("Content-Type", "application/json")
	}
	resp, e := h.server.Client().Do(r)
	if e != nil {
		t.Fatal(e)
	}
	defer resp.Body.Close()
	raw, e := io.ReadAll(resp.Body)
	if e != nil {
		t.Fatal(e)
	}
	return resp.StatusCode, raw, resp.Header
}
func followConfigureKeys(h *sentHarness, keys ...string) {
	cfg := h.service.currentConfig().SDKConfig
	cfg.APIKeys = keys
	cfgaccess.Register(&cfg)
	h.service.accessManager.SetProviders(access.RegisteredProviders())
}

// followAnswered is every answered item of a protocol-3 model list, as JSON: what the caller's own answers named.
func followAnswered(t *testing.T, body []byte) []byte {
	t.Helper()
	var list struct {
		Data []struct {
			Accounts []struct {
				Forecast *struct {
					Answered []any `json:"answered"`
				} `json:"forecast"`
			} `json:"accounts"`
		} `json:"data"`
	}
	if err := moejson.Unmarshal(body, &list); err != nil {
		return body // not a list: compared as it is
	}
	var items []any
	for _, model := range list.Data {
		for _, row := range model.Accounts {
			if row.Forecast != nil {
				items = append(items, row.Forecast.Answered...)
			}
		}
	}
	out, _ := moejson.Marshal(items)
	return out
}

func TestFollowClientsAndIncludes(t *testing.T) {
	includes := []string{"/v1/models", "/v1/models?include=accounts", "/v1/models?include=entries", "/v1/models?include=accounts,entries", "/v1/models?include=entries&include=accounts", "/v1/models?client_version=1&include=entries", "/v1/models/review-public", "/v1beta/models", "/v1beta/models/review-public"}
	for _, restricted := range []bool{false, true} {
		t.Run(fmt.Sprint(restricted), func(t *testing.T) {
			h := newSentHarness(t, reviewRouter+fmt.Sprintf("models:\n  only-virtual-models:\n    enabled: %v\n", restricted))
			useAnsweredBook(t, newSentClock())
			type view struct {
				raw    []byte
				status int
			}
			vs := map[string]view{}
			for _, p := range includes {
				for _, ua := range []string{"fixture-client", "claude-cli/fixture"} {
					status, b, _ := followCall(t, h, "GET", p, "", sentClientKey, ua)
					vs[p+ua] = view{b, status}
				}
			}
			st, _, heads := followCall(t, h, "POST", "/v1/chat/completions", chatBody("review-public", false, ""), sentOtherClientKey, "")
			entry := heads.Get(logging.ProvimuxEntryHeader)
			if st != 200 || entry != "openrouter/lab/native" {
				t.Fatal("post fixture", st, entry)
			}
			for _, p := range includes {
				for _, ua := range []string{"fixture-client", "claude-cli/fixture"} {
					status, b, _ := followCall(t, h, "GET", p, "", sentClientKey, ua)
					old := vs[p+ua]
					if (status != old.status || !bytes.Equal(b, old.raw)) && p != "/v1/models/review-public" && p != "/v1beta/models/review-public" {
						t.Errorf("other key changed %s %s status=%d previous=%d", p, ua, status, old.status)
					}
					if bytes.Contains(followAnswered(t, b), []byte(entry)) {
						t.Errorf("other key exposed in %s %s", p, ua)
					}
				}
			}
			_, mine, _ := followCallProto(t, h, "GET", "/v1/models", "", sentOtherClientKey, "", "3")
			if !bytes.Contains(followAnswered(t, mine), []byte(entry)) {
				t.Fatal("missing own history")
			}
			// Legacy ?include=entries and ?include=accounts must NOT carry extension fields.
			for _, legacy := range []string{"/v1/models?include=entries", "/v1/models?include=accounts"} {
				_, rawLegacy, _ := followCall(t, h, "GET", legacy, "", sentOtherClientKey, "")
				if bytes.Contains(rawLegacy, []byte(`"accounts"`)) || bytes.Contains(rawLegacy, []byte(`"gateway_protocol"`)) || bytes.Contains(rawLegacy, []byte(`"contract"`)) {
					t.Fatalf("legacy %s leaked Provimux extension fields: %s", legacy, rawLegacy)
				}
			}
			_, mg, _ := followCall(t, h, "GET", "/v8/management/provimux/model-routes", "", namesManagementKey, "")
			if !bytes.Contains(mg, []byte(entry)) {
				t.Fatal("management cannot see B")
			}
			followConfigureKeys(h, sentClientKey)
			status, _, _ := followCallProto(t, h, "GET", "/v1/models", "", sentOtherClientKey, "", "3")
			if status != 401 {
				t.Fatalf("removed key got %d", status)
			}
			followConfigureKeys(h, sentClientKey, sentOtherClientKey, "fixture-fresh")
			_, again, _ := followCallProto(t, h, "GET", "/v1/models", "", sentOtherClientKey, "", "3")
			_, fresh, _ := followCallProto(t, h, "GET", "/v1/models", "", "fixture-fresh", "", "3")
			if !bytes.Contains(followAnswered(t, again), []byte(entry)) || bytes.Contains(followAnswered(t, fresh), []byte(entry)) {
				t.Error("key removal/re-add semantics")
			}
			followConfigureKeys(h)
			status, anon, _ := followCallProto(t, h, "GET", "/v1/models", "", "", "", "3")
			if status != 200 || bytes.Contains(followAnswered(t, anon), []byte(entry)) {
				t.Fatalf("keyless view before anonymous answer %d", status)
			}
			status, _, _ = followCall(t, h, "POST", "/v1/chat/completions", chatBody("review-public", false, ""), "", "")
			_, anon, _ = followCallProto(t, h, "GET", "/v1/models", "", "", "second-keyless-caller", "3")
			if status != 200 || !bytes.Contains(followAnswered(t, anon), []byte(entry)) {
				t.Error("two keyless callers did not share")
			}
			followConfigureKeys(h, sentClientKey, sentOtherClientKey)
			_, a, _ := followCallProto(t, h, "GET", "/v1/models", "", sentClientKey, "", "3")
			if bytes.Contains(followAnswered(t, a), []byte(entry)) {
				t.Error("key A saw anonymous history")
			}
		})
	}
}

type followTeamAccess struct{}

func (followTeamAccess) Identifier() string { return "fixture-provider" }
func (followTeamAccess) Authenticate(_ context.Context, r *http.Request) (*access.Result, *access.AuthError) {
	for _, key := range []string{sentClientKey, sentOtherClientKey} {
		if r.Header.Get("Authorization") == "Bearer "+key {
			return &access.Result{Provider: "fixture-provider", Principal: "fixture-team"}, nil
		}
	}
	return nil, access.NewInvalidCredentialError()
}

// The record is per caller as the
// gateway authenticates it; an access provider of an embedding that maps two keys to one subject makes them one caller.
func TestFollowTwoKeysSamePrincipal(t *testing.T) {
	h := newSentHarness(t, reviewRouter)
	useAnsweredBook(t, newSentClock())
	h.service.accessManager.SetProviders([]access.Provider{followTeamAccess{}})
	_, before, _ := followCallProto(t, h, "GET", "/v1/models", "", sentClientKey, "", "3")
	s, _, headers := followCall(t, h, "POST", "/v1/chat/completions", chatBody("review-public", false, ""), sentOtherClientKey, "")
	entry := headers.Get(logging.ProvimuxEntryHeader)
	a, after, _ := followCallProto(t, h, "GET", "/v1/models", "", sentClientKey, "", "3")
	if a != 200 || s != 200 || entry != "openrouter/lab/native" || bytes.Contains(followAnswered(t, before), []byte(entry)) {
		t.Fatal("fixture", a, s, entry)
	}
	t.Logf("distinct accepted keys, one access principal: key A sees B's entry=%v", bytes.Contains(followAnswered(t, after), []byte(entry)))
	if !bytes.Contains(followAnswered(t, after), []byte(entry)) {
		t.Error("two keys of one authenticated subject are no longer one caller")
	}
}
