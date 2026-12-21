package readings

import (
	"errors"
	"net/http"
	"testing"

	"github.com/router-for-me/CLIProxyAPI/v8/internal/provimux/providers"
)

func TestEntryHostsIndependentOfRefreshAndCache(t *testing.T) {
	check := func() {
		t.Helper()
		for _, host := range []string{"api.together.ai", "api.together.xyz"} {
			if got, ok := providers.EntryProviderForAPIKeyHost(host); !ok || got != "togetherai" {
				t.Fatalf("static owner of %s = %q", host, got)
			}
		}
		if _, ok := providers.EntryProviderForAPIKeyHost("extra.ai"); ok {
			t.Fatal("refresh introduced an unreviewed host")
		}
	}
	check()
	root := t.TempDir()
	ids := providers.ListingProviders()
	snapshot := testSnapshot(1)
	// A later publication cannot change the compiled table, even on restart.
	meta := struct {
		Meta
		Providers []map[string]any `json:"providers"`
	}{testMeta(snapshot, ids...), []map[string]any{{"id": "groq", "access": "api", "api_key_hosts": []string{"api.together.ai", "extra.ai"}}}}
	data := map[string][]byte{"/api/v3/meta": mustJSON(t, meta)}
	for _, id := range ids {
		data["/api/v3/readings/"+id] = mustJSON(t, One[ProviderReadings]{snapshot, ProviderReadings{id, []Reading{testReading(testModel, 1)}}})
	}
	offline := func(*http.Request) (*http.Response, error) { return nil, errors.New("offline") }
	c := newTestClient(t, root, func(r *http.Request) (*http.Response, error) {
		return respond(r, http.StatusOK, "", data[r.URL.Path]), nil
	})
	if c.Held() != nil {
		t.Fatal("expected cold client")
	}
	check()
	if err := c.Refresh(t.Context()); err != nil {
		t.Fatal(err)
	}
	check()
	c = newTestClient(t, root, offline)
	held := c.Held()
	if held == nil || c.CacheLoadError() != nil || len(c.file.Providers) != 21 {
		t.Fatalf("expected complete cached selection: %v", c.CacheLoadError())
	}
	check()
	if c.Refresh(t.Context()) == nil || c.Held() != held {
		t.Fatal("offline refresh must retain the complete cache")
	}
	check()
}
