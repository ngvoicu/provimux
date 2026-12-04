package cliproxy

import (
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"testing"
	"time"

	moejson "github.com/MoeForge/moego/json"
	"github.com/MoeForge/moego/regexp"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/provimux/modellists"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/provimux/modellists/pdentries"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/provimux/readings"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/registry"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/config"
	"gopkg.in/yaml.v3"
)

// prices-and-cache.md 5: the contract, strictly, and a gateway for the tests of GET /v1/models?include=entries on the
// wire, through the real server: real answers from the stand-in vendor make the rows' `answered`, providers.dev's
// stand-in (pdentries, loopback) gives the held summaries, and answers are checked against
// .github/provimux/design/prices-and-cache/openapi.yaml with unknown properties forbidden. Nothing leaves the process
// but loopback; every key, login, id and invented model is the test's own.

// ---- the contract, strictly ---------------------------------------------------------------------------------------

func figuresContractDir() string {
	_, file, _, _ := runtime.Caller(0)
	return filepath.Join(filepath.Dir(file), "..", "..", ".github", "provimux", "design", "prices-and-cache")
}

func figuresContractSchemas(t *testing.T) map[string]any {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(figuresContractDir(), "openapi.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	var doc map[string]any
	if err = yaml.Unmarshal(data, &doc); err != nil {
		t.Fatalf("openapi.yaml: %v", err)
	}
	return doc["components"].(map[string]any)["schemas"].(map[string]any)
}

// figuresValidate checks document against a schema of the contract. Strict: a property a schema does not list is an
// error wherever the schema has no additionalProperties. It reads what the contract uses: $ref, oneOf, type (with
// null), const, enum, required, properties, additionalProperties, items, maxItems, minimum, pattern, format date-time
// (RFC 3339 in UTC) and dependentRequired.
func figuresValidate(t *testing.T, schemas map[string]any, schema string, document []byte) {
	t.Helper()
	var value any
	if err := moejson.Unmarshal(document, &value); err != nil {
		t.Fatalf("not JSON: %v: %s", err, document)
	}
	if errs := figuresCheck(schemas, schemas[schema], value, "$"); len(errs) > 0 {
		sort.Strings(errs)
		t.Fatalf("against %s:\n%s\n%s", schema, strings.Join(errs, "\n"), document)
	}
}

func figuresCheck(schemas map[string]any, node, value any, path string) []string {
	schema, _ := node.(map[string]any)
	if schema == nil {
		return []string{path + ": no schema"}
	}
	if ref, ok := schema["$ref"].(string); ok {
		return figuresCheck(schemas, schemas[strings.TrimPrefix(ref, "#/components/schemas/")], value, path)
	}
	if options, ok := schema["oneOf"].([]any); ok {
		matched := 0
		for _, option := range options {
			if len(figuresCheck(schemas, option, value, path)) == 0 {
				matched++
			}
		}
		if matched != 1 {
			return []string{fmt.Sprintf("%s: %d oneOf branches match %v", path, matched, value)}
		}
		return nil
	}
	var types []string
	switch declared := schema["type"].(type) {
	case string:
		types = []string{declared}
	case []any:
		for _, item := range declared {
			types = append(types, fmt.Sprint(item))
		}
	}
	if len(types) > 0 && !figuresTypeMatches(types, value) {
		return []string{fmt.Sprintf("%s: %T %v is not %v", path, value, value, types)}
	}
	if want, ok := schema["const"]; ok && fmt.Sprint(want) != fmt.Sprint(value) {
		return []string{fmt.Sprintf("%s: %v is not the constant %v", path, value, want)}
	}
	if enum, ok := schema["enum"].([]any); ok {
		found := false
		for _, item := range enum {
			found = found || fmt.Sprint(item) == fmt.Sprint(value)
		}
		if !found {
			return []string{fmt.Sprintf("%s: %v not in %v", path, value, enum)}
		}
	}
	var errs []string
	switch typed := value.(type) {
	case string:
		if pattern, ok := schema["pattern"].(string); ok && !regexp.MustCompile(pattern).MatchString(typed) {
			errs = append(errs, fmt.Sprintf("%s: %q does not match %s", path, typed, pattern))
		}
		if schema["format"] == "date-time" {
			parsed, err := time.Parse(time.RFC3339Nano, typed)
			if err != nil || !strings.HasSuffix(typed, "Z") || parsed.Location() != time.UTC {
				errs = append(errs, fmt.Sprintf("%s: %q is not an RFC 3339 time in UTC", path, typed))
			}
		}
	case float64:
		if minimum, ok := schema["minimum"].(int); ok && typed < float64(minimum) {
			errs = append(errs, fmt.Sprintf("%s: %v below %d", path, typed, minimum))
		}
	case map[string]any:
		required, _ := schema["required"].([]any)
		for _, key := range required {
			if _, ok := typed[fmt.Sprint(key)]; !ok {
				errs = append(errs, fmt.Sprintf("%s: missing %v", path, key))
			}
		}
		if dependent, ok := schema["dependentRequired"].(map[string]any); ok {
			for key, needs := range dependent {
				if _, present := typed[key]; !present {
					continue
				}
				for _, need := range needs.([]any) {
					if _, ok := typed[fmt.Sprint(need)]; !ok {
						errs = append(errs, fmt.Sprintf("%s: %s without %v", path, key, need))
					}
				}
			}
		}
		properties, _ := schema["properties"].(map[string]any)
		additional, hasAdditional := schema["additionalProperties"]
		for key, item := range typed {
			property, listed := properties[key]
			switch {
			case listed:
				errs = append(errs, figuresCheck(schemas, property, item, path+"."+key)...)
			case hasAdditional:
				errs = append(errs, figuresCheck(schemas, additional, item, path+"["+key+"]")...)
			default:
				errs = append(errs, fmt.Sprintf("%s: %s is not in the contract", path, key))
			}
		}
	case []any:
		if maximum, ok := schema["maxItems"].(int); ok && len(typed) > maximum {
			errs = append(errs, fmt.Sprintf("%s: %d items, at most %d", path, len(typed), maximum))
		}
		for i, item := range typed {
			errs = append(errs, figuresCheck(schemas, schema["items"], item, fmt.Sprintf("%s[%d]", path, i))...)
		}
	}
	return errs
}

func figuresTypeMatches(types []string, value any) bool {
	for _, want := range types {
		switch typed := value.(type) {
		case nil:
			if want == "null" {
				return true
			}
		case string:
			if want == "string" {
				return true
			}
		case bool:
			if want == "boolean" {
				return true
			}
		case float64:
			if want == "number" || (want == "integer" && typed == float64(int64(typed))) {
				return true
			}
		case map[string]any:
			if want == "object" {
				return true
			}
		case []any:
			if want == "array" {
				return true
			}
		}
	}
	return false
}

// The validator itself: the contract's own examples pass, and each kind of fault it is relied on for fails.
func TestProvimuxContractValidator(t *testing.T) {
	schemas := figuresContractSchemas(t)
	data, err := os.ReadFile(filepath.Join(figuresContractDir(), "examples", "models-entries.json"))
	if err != nil {
		t.Fatal(err)
	}
	figuresValidate(t, schemas, "ModelList", data)

	// Validate every receipt and WS frame in examples/answers.json as well.
	answersRaw, err := os.ReadFile(filepath.Join(figuresContractDir(), "examples", "answers.json"))
	if err != nil {
		t.Fatal(err)
	}
	var answersDoc struct {
		Answers []struct {
			What    string             `json:"what"`
			Receipt moejson.RawMessage `json:"receipt"`
			WSFrame moejson.RawMessage `json:"ws_frame"`
		} `json:"answers"`
	}
	if err := moejson.Unmarshal(answersRaw, &answersDoc); err != nil {
		t.Fatalf("answers.json: %v", err)
	}
	if len(answersDoc.Answers) == 0 {
		t.Fatal("answers.json has no examples")
	}
	for _, ex := range answersDoc.Answers {
		if raw := strings.TrimSpace(string(ex.Receipt)); raw != "" && raw != "null" {
			figuresValidate(t, schemas, "AnsweredAttempt", ex.Receipt)
		}
		if raw := strings.TrimSpace(string(ex.WSFrame)); raw != "" && raw != "null" {
			figuresValidate(t, schemas, "AnsweredAttemptWebSocketFrame", ex.WSFrame)
		}
	}

	good := `{"object":"list","gateway_protocol":3,"data":[{"id":"m","object":"model","accounts":[` +
		`{"provider":"claude","kind":"apikey","priority":0,"host":null,"forecast":{"gateway_protocol":3,"account":"a.aaaaaaaaaaaaaaaaaaaa","model":"m","answered":["anthropic/m"],"expected":"anthropic/m","adds":{},"billing_mode":"included"}},` +
		`{"provider":"codex","kind":"oauth","priority":0,"host":"api.openai.com","forecast":{"gateway_protocol":3,"account":"a.bbbbbbbbbbbbbbbbbbbb","model":"m","answered":[],"expected":null,"adds":null,"billing_mode":null}},` +
		`{"provider":"claude","kind":"unknown","priority":0,"host":null,"forecast":null}]}]}`
	var value any
	if err = moejson.Unmarshal([]byte(good), &value); err != nil {
		t.Fatal(err)
	}
	if errs := figuresCheck(schemas, schemas["ModelList"], value, "$"); len(errs) != 0 {
		t.Fatalf("a good document fails: %v", errs)
	}
	for name, bad := range map[string]string{
		"an unknown property":        strings.Replace(good, `"object":"list"`, `"object":"list","extra":1`, 1),
		"legacy contract 2 field":    strings.Replace(good, `"gateway_protocol":3`, `"contract":2`, 1),
		"an unknown row property":    strings.Replace(good, `"priority":0`, `"priority":0,"entry":"anthropic/x"`, 1),
		"wrong gateway_protocol":     strings.Replace(good, `"gateway_protocol":3`, `"gateway_protocol":2`, 1),
		"wrong forecast protocol":    strings.Replace(good, `"forecast":{"gateway_protocol":3`, `"forecast":{"gateway_protocol":2`, 1),
		"a marker out of pattern":    strings.Replace(good, `a.aaaaaaaaaaaaaaaaaaaa`, `x.1`, 1),
		"invalid kind":               strings.Replace(good, `"kind":"apikey"`, `"kind":"login"`, 1),
		"invalid billing_mode":       strings.Replace(good, `"billing_mode":"included"`, `"billing_mode":"plan"`, 1),
		"five answered items":        strings.Replace(good, `["anthropic/m"]`, `["a/1","a/2","a/3","a/4","a/5"]`, 1),
		"an entry ref out of form":   strings.Replace(good, `"anthropic/m"`, `"no-slash"`, 1),
		"adds invalid ttl":           strings.Replace(good, `"adds":{}`, `"adds":{"cache.retention":"24h"}`, 1),
		"adds unknown key":           strings.Replace(good, `"adds":{}`, `"adds":{"other":"5m"}`, 1),
		"adds left out":              strings.Replace(good, `,"adds":null`, ``, 1),
		"expected left out":          strings.Replace(good, `"expected":null,`, ``, 1),
		"billing_mode left out":      strings.Replace(good, `,"billing_mode":null`, ``, 1),
		"host left out":              strings.Replace(good, `"host":null,`, ``, 1),
	} {
		if bad == good {
			t.Fatalf("%s: the fixture did not change", name)
		}
		if err = moejson.Unmarshal([]byte(bad), &value); err != nil {
			t.Fatal(err)
		}
		if errs := figuresCheck(schemas, schemas["ModelList"], value, "$"); len(errs) == 0 {
			t.Errorf("%s passes", name)
		}
	}
}

// ---- the gateway ---------------------------------------------------------------------------------------------------

const (
	figuresNative    = "provimux-test-native"
	figuresAlternate = "provimux-test-alternate"
)

// figuresContractConfig: a Claude key with an alias (its answers' entry is held), a model of its own without an alias
// (held; not one of "my names"), an alias never asked for; a house key (its answers name no entry); a rule by header
// that sends one Copilot name as two models (one held, one not).
const figuresContractConfig = `api-keys:
  claude:
    - name: provimux-test-claude
      models:
        - name: provimux-test-claude-sent
          alias: provimux-test-claude-key
        - name: provimux-test-claude-other
        - name: provimux-test-claude-idle-sent
          alias: provimux-test-claude-idle
      keys:
        - api-key: sk-provimux-test-claude-key
  openai-compatibility:
    - name: provimux-test-house
      base-url: https://llm.provimux-test.example/v1
      models:
        - name: provimux-test-house-sent
          alias: provimux-test-house
      keys:
        - api-key: sk-provimux-test-house
payload:
  override:
    - models:
        - name: ` + figuresNative + `
          headers:
            X-Client-Tier: special
      params:
        model: ` + figuresAlternate + `
models:
  answered-by: true
  published-lists: true
`

// The entries providers.dev's stand-in has: the twelve real summaries of testdata, and three made from the first for
// the invented models. github-copilot/provimux-test-alternate is not among them.
var figuresContractMade = []string{"anthropic/provimux-test-claude-sent", "anthropic/provimux-test-claude-other", "github-copilot/" + figuresNative}

type figuresGateway struct {
	*sentHarness
	t       *testing.T
	schemas map[string]any
	pd      *pdentries.Server
	clock   *sentClock
}

func newFiguresGateway(t *testing.T) *figuresGateway {
	t.Helper()
	return newFiguresGatewayWith(t, figuresContractConfig)
}

// newFiguresGatewayWith is newFiguresGateway on a config of the test's own.
func newFiguresGatewayWith(t *testing.T, configBody string) *figuresGateway {
	t.Helper()
	h := newSentHarness(t, configBody)
	clock := newSentClock()
	useAnsweredBook(t, clock)
	provimuxFiguresReset(t)
	t.Cleanup(func() { registry.UpdateModelCatalogSources(registry.CatalogSources{}, false) })
	version, generated, entries := provimuxFiguresEntries(t, 0)
	for _, ref := range figuresContractMade {
		provider, model, _ := strings.Cut(ref, "/")
		entries = append(entries, pdentries.Edit(entries[0], func(entry map[string]any) {
			entry["provider"], entry["model"], entry["ref"] = provider, model, ref
		}))
	}
	pd := pdentries.New(entries, version, generated)
	t.Cleanup(pd.Close)
	provimuxFiguresBase = pd.EntriesURL()
	g := &figuresGateway{sentHarness: h, t: t, schemas: figuresContractSchemas(t), pd: pd, clock: clock}
	g.apply(func(*config.ModelCatalogs) {}) // the config's policy in force, as a start puts it
	return g
}

// apply commits the current config with edit applied, as a reload does: the client list's switch, the management
// handler's config, the answered-by switch and the names rule.
func (g *figuresGateway) apply(edit func(*config.ModelCatalogs)) {
	g.t.Helper()
	next := g.service.currentConfig().CloneForRuntime()
	edit(&next.Models)
	g.service.applyWatcherConfigUpdate(next)
}

// hold runs the summaries' part of the round once and loads the matching readings catalog into the manager.
func (g *figuresGateway) hold() {
	g.t.Helper()
	g.service.provimuxFiguresRound(g.t.Context(), g.service.currentConfig())
	doc := provimuxFiguresHeld()
	if doc == nil || len(doc.Summaries) != 12+len(figuresContractMade) {
		g.t.Fatalf("fixture: held %+v, requests %d", doc, len(g.pd.Requests()))
	}
	byProvider := map[string][]readings.Reading{}
	for ref := range doc.Summaries {
		provider, model, ok := strings.Cut(ref, "/")
		if !ok {
			continue
		}
		v := modellists.ValuesOf([]string{ref})
		r := provimuxTestReading(provider, model, v.Window, v.MaxOutput)
		if v.LevelsKnown {
			r.APIs = map[string]readings.API{"responses": {EffortLevels: append([]string(nil), v.Levels...)}}
		}
		if v.InputKindsKnown {
			r.Modalities.Input = append([]string(nil), v.InputKinds...)
		}
		byProvider[provider] = append(byProvider[provider], r)
	}
	providers := make([]readings.ProviderReadings, 0, len(byProvider))
	for provider, list := range byProvider {
		providers = append(providers, readings.ProviderReadings{Provider: provider, Readings: list})
	}
	provimuxSetTestCatalog(g.t, g.sentHarness, provimuxBuildTestCatalog(g.t, providers...))
}

func (g *figuresGateway) get(path, key string) []byte {
	g.t.Helper()
	request, _ := http.NewRequest(http.MethodGet, g.server.URL+path, nil)
	request.Header.Set("Authorization", "Bearer "+key)
	response, err := g.server.Client().Do(request)
	if err != nil {
		g.t.Fatal(err)
	}
	defer func() { _ = response.Body.Close() }()
	body, _ := io.ReadAll(response.Body)
	if response.StatusCode != http.StatusOK {
		g.t.Fatalf("GET %s: %d %s", path, response.StatusCode, body)
	}
	return body
}
