package provimux

import (
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"reflect"
	"regexp"
	"strings"
	"testing"

	"github.com/MoeForge/moego/ojson"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/provimux/keeperpin"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/runtime/executor/helps"
	coreauth "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/auth"
)

var (
	keeperPromptID  = regexp.MustCompile(`^x-anthropic-billing-header:.* cc_prompt_id=([0-9a-f-]{36});`)
	keeperMaxTokens = regexp.MustCompile(`"max_tokens":\d+`)
)

// A Claude login's requests go out cloaked as Claude Code: the system prompt opens with a billing line that carries
// cc_prompt_id, and the request carries that id and a beta list as headers. A guarded keeper refresh re-sends a turn
// with a one-token output limit, so it reads the turn's cache only when the gateway builds the same request again:
// everything but the output limit and the request's own id is equal, for both cache lifetimes. That includes the ids
// of the answer before the turn, which the gateway must not replace by those of the turn or of an earlier refresh.
func TestKeeperPinGatewayCloakedLoginRepeatsTheTurn(t *testing.T) {
	const extendedCache = "extended-cache-ttl-2025-04-11"
	for _, tc := range []struct{ lifetime, marker string }{
		{"5m", `"cache_control":{"type":"ephemeral"}`},
		{"1h", `"cache_control":{"type":"ephemeral","ttl":"1h"}`},
	} {
		for _, stream := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s stream=%t", tc.lifetime, stream), func(t *testing.T) {
				helps.ResetClaudeDiagnosticsForTest()
				t.Cleanup(helps.ResetClaudeDiagnosticsForTest)
				f := newKeeperFixture(t, func(cfg *config.Config) {
					// A login caches for an hour unless the configuration says otherwise.
					if tc.lifetime == "5m" {
						cfg.Claude.Cloak.CacheTTL = config.ClaudeCloakCacheTTL5m
					}
				}, "b")
				login, _ := f.manager.GetByID("keeper-b")
				login.Metadata["access_token"] = "sk-ant-oat-keeper-fixture"
				if _, err := f.manager.Update(coreauth.WithSkipPersist(t.Context()), login); err != nil {
					t.Fatal(err)
				}
				var headers []http.Header
				f.peer.respond(func(req *http.Request, _ keeperArrival) *http.Response {
					headers = append(headers, req.Header.Clone())
					media, answer := "application/json", keeperResponse
					if stream {
						media, answer = "text/event-stream", keeperSSE
					}
					id := fmt.Sprintf("fixture_%d", len(headers))
					reply := keeperPeerReply(req, http.StatusOK, media, strings.NewReader(strings.Replace(answer, "msg_keeper_fixture", "msg_"+id, 1)))
					reply.Header.Set("Request-Id", "req_"+id)
					return reply
				})
				post := func(path string, header http.Header, maxTokens int, later string) *httptest.ResponseRecorder {
					t.Helper()
					body := fmt.Sprintf(`{"model":%q,"max_tokens":%d,"stream":%t,"system":[{"type":"text","text":"You help.",%s}],`+
						`"messages":[{"role":"user","content":[{"type":"text","text":"keep fixture",%s}]}%s]}`,
						keeperModel, maxTokens, stream, tc.marker, tc.marker, later)
					out := httptest.NewRecorder()
					f.handler.ServeHTTP(out, f.request(http.MethodPost, path, keeperClient, body, header))
					if out.Code != http.StatusOK {
						t.Fatalf("%s answered %d: %s", path, out.Code, out.Body)
					}
					return out
				}

				session := keeperHeaders()
				prompts := map[string]bool{}
				for _, later := range []string{"", `,{"role":"assistant","content":"ok"},{"role":"user","content":"go on"}`} {
					before := len(f.peer.calls())
					turn := post("/v1/messages", session, 4096, later)
					quote := fmt.Sprintf(`%s; entry="%s"; cache="%s"`, turn.Header().Get("X-Provimux-Account"), turn.Header().Get("X-Provimux-Entry"), tc.lifetime)
					for range 2 {
						post(keeperpin.MessagesPath, keeperQuoteHeader(session, quote), 1, later)
					}

					sent, sentHeaders := f.peer.calls()[before:], headers[before:]
					if len(sent) != 3 || sent[0].guarded || !sent[1].guarded || !sent[2].guarded {
						t.Fatalf("want a turn and two guarded refreshes, got %v", sent)
					}
					line := ojson.Get(sent[0].body, "system.0.text").String()
					prompt := keeperPromptID.FindStringSubmatch(line)
					if prompt == nil || sentHeaders[0]["x-claude-code-prompt-id"][0] != prompt[1] {
						t.Fatalf("the turn names no cc_prompt_id, or another one in its header: %s %v", sent[0].body, sentHeaders[0])
					}
					prompts[prompt[1]] = true
					if strings.Contains(line, " cc_prev_req=req_fixture_") != (later != "") {
						t.Fatalf("only a turn with an answer before it names that answer: %s", line)
					}
					betas := strings.Join(sentHeaders[0]["anthropic-beta"], ",")
					if strings.Contains(betas, extendedCache) != (tc.lifetime == "1h") {
						t.Fatalf("a %s turn sent the betas %q", tc.lifetime, betas)
					}
					for i := 1; i < len(sent); i++ {
						if got, want := keeperRepeatable(sentHeaders[i]), keeperRepeatable(sentHeaders[0]); !reflect.DeepEqual(got, want) {
							t.Errorf("refresh %d headers\n%v\nwant the turn's\n%v", i, got, want)
						}
						if got, want := sent[i].body, keeperMaxTokens.ReplaceAllString(sent[0].body, `"max_tokens":1`); got != want {
							t.Errorf("refresh %d body\n%s\nwant the turn's\n%s", i, got, want)
						}
					}
				}
				if len(prompts) != 2 {
					t.Errorf("the conversation's two prompts sent the prompt ids %v, want one each", prompts)
				}
			})
		}
	}
}

// keeperRepeatable returns the headers a repeated request shares with the first: all but its own id.
func keeperRepeatable(header http.Header) http.Header {
	header = maps.Clone(header)
	delete(header, "x-client-request-id")
	return header
}
