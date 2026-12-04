package openai

import (
	"bytes"
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/MoeForge/moego/ojson"
	"github.com/gin-gonic/gin"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/translator"
)

func TestCodexEffortUnsupportedOnDestinationSendsOriginal(t *testing.T) {
	gin.SetMode(gin.TestMode)
	for _, path := range []string{"serial", "execute"} {
		for _, forwarding := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/forwarding=%t", path, forwarding), func(t *testing.T) {
				route := effortGatewayOptions{mixedModels: forwarding, secondThinkingLevels: []string{"low", "medium", "high"}}

				control := newEffortConversation(t, route, path)
				root := control.turn(control.g.model, "", "low", "", "root")
				control.turn(control.g.secondModel, root, "low", "", "child")
				original := control.g.upstream.all()[1]

				c := newEffortConversation(t, route, path)
				root = c.turn(c.g.model, "", "low", "xhigh", "root")
				child := c.turn(c.g.secondModel, root, "low", "", "child")
				c.turn(c.g.model, child, "low", "", "back to the first model")
				seen := c.g.upstream.all()
				if got := effortGot(seen); !slices.Equal(got, []string{"xhigh", "low", "low"}) {
					t.Fatalf("switch and return sent %v", got)
				}
				if !original.websocket || !seen[1].websocket || !bytes.Equal(seen[1].body, original.body) {
					t.Fatalf("destination got %s, original was %s", seen[1].body, original.body)
				}
			})
		}
	}
}

type effortDeletingNormalizer struct{ prompt string }

func (h effortDeletingNormalizer) NormalizeRequest(_ context.Context, _, to translator.Format, _ string, body []byte, _ bool) []byte {
	doc := ojson.NewDoc(body)
	if to != translator.FormatCodex || doc.Get("input.0.content.0.text").String() != h.prompt || doc.Get("input.1.type").String() != "configuration_update" {
		return body
	}
	_ = doc.Delete("input.1")
	return doc.Bytes()
}

func (effortDeletingNormalizer) TranslateRequest(context.Context, translator.Format, translator.Format, string, []byte, bool) ([]byte, bool) {
	return nil, false
}

func (effortDeletingNormalizer) NormalizeResponseBefore(_ context.Context, _, _ translator.Format, _ string, _, _, body []byte, _ bool) []byte {
	return body
}

func (effortDeletingNormalizer) TranslateResponse(context.Context, translator.Format, translator.Format, string, []byte, []byte, []byte, bool) ([]byte, bool) {
	return nil, false
}

func (effortDeletingNormalizer) NormalizeResponseAfter(_ context.Context, _, _ translator.Format, _ string, _, _, body []byte, _ bool) []byte {
	return body
}

func TestCodexEffortNormalizerDeletionPersists(t *testing.T) {
	gin.SetMode(gin.TestMode)
	for _, prompt := range []string{"root", "child"} {
		t.Run(prompt, func(t *testing.T) {
			translator.SetPluginHooks(effortDeletingNormalizer{prompt: prompt})
			t.Cleanup(func() { translator.SetPluginHooks(nil) })
			for _, path := range []string{"serial", "duplex", "execute"} {
				t.Run(path, func(t *testing.T) {
					c := newEffortConversation(t, effortGatewayOptions{}, path)
					root := c.turn(c.g.model, "", "low", "high", "root")
					child := c.turn(c.g.model, root, "low", "", "child")
					c.turn(c.g.model, child, "low", "", "grandchild")
					want := []string{"low", "low", "low"}
					if prompt == "child" {
						want[0] = "high"
					}
					if got := effortGot(c.g.upstream.all()); !slices.Equal(got, want) {
						t.Fatalf("normalizer removed update on %s: got %v, want %v", prompt, got, want)
					}
				})
			}
		})
	}
}

func TestCodexEffortPaddedHighCarries(t *testing.T) {
	gin.SetMode(gin.TestMode)
	for _, path := range []string{"serial", "duplex", "execute"} {
		t.Run(path, func(t *testing.T) {
			c := newEffortConversation(t, effortGatewayOptions{}, path)
			root := c.turn(c.g.model, "", "low", strings.Repeat(" ", 61)+"high", "root")
			c.turn(c.g.model, root, "low", "", "child")
			if got := effortGot(c.g.upstream.all()); !slices.Equal(got, []string{"high", "high"}) {
				t.Fatalf("padded high sent %v", got)
			}
		})
	}
}
