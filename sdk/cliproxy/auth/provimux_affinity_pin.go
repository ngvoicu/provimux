package auth

import (
	"context"
	"fmt"
	"io"
	"math"
	"net/http"
	"reflect"
	"strings"
	"sync"
	"time"

	cliproxyexecutor "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/executor"
	cliproxysession "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/session"
	sdktranslator "github.com/router-for-me/CLIProxyAPI/v8/sdk/translator"
	log "github.com/sirupsen/logrus"
)

// ProvimuxAffinityPin is what a build makes of fixed sample requests: the samples themselves and,
// for each, the selector's results. It travels in the snapshot.
type ProvimuxAffinityPin struct {
	Layout  string                      `json:"layout"`
	Samples []ProvimuxAffinityPinSample `json:"samples"`
	Results []string                    `json:"results"`
}

// ProvimuxAffinityPinSample runs on a fresh selector (round-robin, TTL one hour, two accounts
// pin-a and pin-b of Provider): its steps in order.
type ProvimuxAffinityPinSample struct {
	Name     string `json:"name"`
	Provider string `json:"provider"`
	// Rule: the sample shows a rule every entry follows; a difference voids the whole snapshot.
	// Otherwise it shows how one kind of conversation is named; a difference leaves out the
	// entries of the kinds its keys have.
	Rule  bool                      `json:"rule,omitempty"`
	Steps []ProvimuxAffinityPinStep `json:"steps"`
}

// ProvimuxAffinityPinStep is one step of a sample. Op: "pick" (Enrich then Pick, as a request
// does), "pick-raw" (Pick alone: the first-message hashes, used when no identity was derived),
// "show-capacity" (the cache's default limit), "age-ms" (every entry gets Value milliseconds of
// lifetime left), "ok" and "fail" (the result of the last pick, a 429 for fail), "age" (every entry gets
// Value × TTL of lifetime left), "capacity" (the cache holds at most Value keys).
type ProvimuxAffinityPinStep struct {
	Op       string            `json:"op"`
	Model    string            `json:"model,omitempty"`
	Format   string            `json:"format,omitempty"`
	Headers  map[string]string `json:"headers,omitempty"`
	Body     string            `json:"body,omitempty"`
	Metadata map[string]string `json:"metadata,omitempty"`
	Value    float64           `json:"value,omitempty"`
}

var (
	provimuxAffinityPinOnce  sync.Once
	provimuxAffinityPinValue ProvimuxAffinityPin
	provimuxAffinityPinErr   error
)

// ProvimuxAffinityCurrentPin is this build's pin: its samples and its results, computed once.
func ProvimuxAffinityCurrentPin() (ProvimuxAffinityPin, error) {
	provimuxAffinityPinOnce.Do(func() {
		samples := provimuxAffinityPinSamples()
		results, errRun := provimuxAffinityRunPin(samples)
		provimuxAffinityPinValue = ProvimuxAffinityPin{Layout: provimuxAffinityEntryLayout(), Samples: samples, Results: results}
		provimuxAffinityPinErr = errRun
	})
	return provimuxAffinityPinValue, provimuxAffinityPinErr
}

// ProvimuxAffinityCheckPin runs a snapshot's samples through this build and compares the results
// with the ones the writing build recorded. It returns the kinds of conversation named differently
// (their entries are left out), or an error when a rule differs (the snapshot is ignored).
func ProvimuxAffinityCheckPin(pin ProvimuxAffinityPin) (map[string]bool, error) {
	if pin.Layout != provimuxAffinityEntryLayout() {
		return nil, fmt.Errorf("snapshot of a build whose session-cache entry holds other fields")
	}
	if len(pin.Samples) == 0 || len(pin.Samples) != len(pin.Results) {
		return nil, fmt.Errorf("snapshot without a usable pin")
	}
	results, errRun := provimuxAffinityRunPin(pin.Samples)
	if errRun != nil {
		return nil, errRun
	}
	differs := map[string]bool{}
	for i := range results {
		if results[i] == pin.Results[i] {
			continue
		}
		kinds := provimuxAffinityResultKinds(pin.Results[i])
		if pin.Samples[i].Rule || len(kinds) == 0 {
			return nil, fmt.Errorf("snapshot of a build whose session affinity keeps conversations differently (sample %q)", pin.Samples[i].Name)
		}
		for _, kind := range kinds {
			differs[kind] = true
		}
	}
	return differs, nil
}

// provimuxAffinityKind is the kind of a session-cache key "<provider>::<identity>::<model>": the
// identity up to its first colon ("claude", "header", "pck", "msg", "derived", ...).
func provimuxAffinityKind(key string) string {
	parts := strings.Split(key, "::")
	if len(parts) < 3 {
		return key
	}
	identity := strings.Join(parts[1:len(parts)-1], "::")
	kind, _, _ := strings.Cut(identity, ":")
	return kind
}

func provimuxAffinityAnyKind(keys []string, kinds map[string]bool) bool {
	if len(kinds) == 0 {
		return false
	}
	for _, key := range keys {
		if kinds[provimuxAffinityKind(key)] {
			return true
		}
	}
	return false
}

// provimuxAffinityResultKinds lists the kinds of the keys a sample's result shows.
func provimuxAffinityResultKinds(result string) []string {
	seen := map[string]bool{}
	var kinds []string
	for _, line := range strings.Split(result, "\n") {
		fields := strings.Fields(line)
		if len(fields) < 2 || !strings.HasPrefix(fields[0], "pin-") {
			continue
		}
		for _, key := range strings.Split(fields[1], ",") {
			if kind := provimuxAffinityKind(key); kind != "" && !seen[kind] {
				seen[kind] = true
				kinds = append(kinds, kind)
			}
		}
	}
	return kinds
}

// provimuxAffinityEntryLayout is what a session-cache entry holds, as the compiler sees it.
// Types only: no value is read through reflection.
func provimuxAffinityEntryLayout() string {
	describe := func(typ reflect.Type) string {
		parts := make([]string, 0, typ.NumField())
		for i := 0; i < typ.NumField(); i++ {
			parts = append(parts, typ.Field(i).Name+":"+typ.Field(i).Type.String())
		}
		return typ.String() + "{" + strings.Join(parts, ";") + "}"
	}
	return describe(reflect.TypeOf(sessionEntry{})) + "\n" + describe(reflect.TypeOf(sessionBinding{}))
}

// provimuxAffinityRunPin runs samples, each on a fresh selector. The selector logs every pick at
// info level; those lines describe samples, not traffic, so they are not logged (this runs at
// start, before the server exists, a few milliseconds).
func provimuxAffinityRunPin(samples []ProvimuxAffinityPinSample) (results []string, err error) {
	defer func() {
		if recovered := recover(); recovered != nil {
			err = fmt.Errorf("session affinity: a pin sample failed: %v", recovered)
		}
	}()
	results = make([]string, len(samples))
	for i, sample := range samples {
		results[i] = provimuxAffinityRunSample(sample)
	}
	return results, nil
}

// provimuxQuietLogKey marks a context whose selector lines go nowhere: the pin's samples run real
// selectors, and their lines are not the gateway's. The process's log level is never touched (it
// would drop every other goroutine's lines while the samples run).
type provimuxQuietLogKey struct{}

var (
	provimuxQuietContext = context.WithValue(context.Background(), provimuxQuietLogKey{}, true)
	provimuxQuietLogger  = func() *log.Logger {
		logger := log.New()
		logger.SetOutput(io.Discard)
		logger.SetLevel(log.PanicLevel)
		return logger
	}()
)

// provimuxQuietSelectorLog is the selector's log entry for a context of the pin's samples; nil for
// any other.
func provimuxQuietSelectorLog(ctx context.Context) *log.Entry {
	if quiet, _ := ctx.Value(provimuxQuietLogKey{}).(bool); quiet {
		return log.NewEntry(provimuxQuietLogger)
	}
	return nil
}

func provimuxAffinityRunSample(sample ProvimuxAffinityPinSample) string {
	const ttl = time.Hour
	selector := NewSessionAffinitySelectorWithConfig(SessionAffinityConfig{Fallback: &RoundRobinSelector{}, TTL: ttl})
	defer selector.Stop()
	provider := sample.Provider
	authProvider := provider
	if authProvider == "" || authProvider == "mixed" {
		authProvider = "claude"
	}
	auths := []*Auth{{ID: "pin-a", Provider: authProvider, Status: StatusActive}, {ID: "pin-b", Provider: authProvider, Status: StatusActive}}
	cache := selector.cache
	var out strings.Builder
	var last struct {
		authID string
		model  string
		opts   cliproxyexecutor.Options
	}
	for _, step := range sample.Steps {
		switch step.Op {
		case "pick", "pick-raw":
			metadata := make(map[string]any, len(step.Metadata))
			for key, value := range step.Metadata {
				metadata[key] = value
			}
			headers := http.Header{}
			for key, value := range step.Headers {
				headers.Set(key, value)
			}
			body := []byte(step.Body)
			req := cliproxyexecutor.Request{Model: step.Model, Payload: body, Format: sdktranslator.Format(step.Format), Metadata: map[string]any{}}
			opts := cliproxyexecutor.Options{Headers: headers, OriginalRequest: body, SourceFormat: sdktranslator.Format(step.Format), Metadata: metadata}
			if step.Op == "pick" {
				_, opts = cliproxysession.Enrich(req, opts)
			}
			picked, errPick := selector.Pick(provimuxQuietContext, provider, step.Model, opts, auths)
			last.model, last.opts, last.authID = step.Model, opts, ""
			if errPick != nil {
				fmt.Fprintf(&out, "pick error %v\n", errPick)
			} else if picked != nil {
				last.authID = picked.ID
				fmt.Fprintf(&out, "pick %s\n", picked.ID)
			}
		case "ok", "fail":
			result := Result{AuthID: last.authID, Provider: provider, Model: last.model, Success: step.Op == "ok", Options: last.opts}
			if step.Op == "fail" {
				result.Error = &Error{HTTPStatus: http.StatusTooManyRequests, Message: "rate limited"}
			}
			selector.OnResult(result)
			fmt.Fprintf(&out, "%s\n", step.Op)
		case "age":
			cache.mu.Lock()
			now := time.Now()
			var groups []sessionEntry
			for element := cache.evictionOrder.Front(); element != nil; element = element.Next() {
				if group, ok := cache.groups[element.Value.(string)]; ok {
					groups = append(groups, group)
				}
			}
			for _, group := range groups {
				cache.replaceAliasGroupsLocked(group.authID, now.Add(time.Duration(step.Value*float64(ttl))), group.aliases, group.binding, group.crossAccount, group)
			}
			cache.mu.Unlock()
			fmt.Fprintf(&out, "age %.2f\n", step.Value)
		case "capacity":
			cache.mu.Lock()
			cache.maxEntries = int(step.Value)
			cache.mu.Unlock()
			fmt.Fprintf(&out, "capacity %d\n", int(step.Value))
		case "show-capacity":
			cache.mu.RLock()
			fmt.Fprintf(&out, "default capacity %d\n", cache.maxEntries)
			cache.mu.RUnlock()
		case "age-ms":
			cache.mu.Lock()
			now := time.Now()
			var groups []sessionEntry
			for element := cache.evictionOrder.Front(); element != nil; element = element.Next() {
				if group, ok := cache.groups[element.Value.(string)]; ok {
					groups = append(groups, group)
				}
			}
			for _, group := range groups {
				cache.replaceAliasGroupsLocked(group.authID, now.Add(time.Duration(step.Value)*time.Millisecond), group.aliases, group.binding, group.crossAccount, group)
			}
			cache.mu.Unlock()
			fmt.Fprintf(&out, "age %.0fms\n", step.Value)
		default:
			fmt.Fprintf(&out, "unknown step %q\n", step.Op)
		}
		// The cache after each step: every group in eviction order, with its keys, binding and
		// the lifetime it has left in hundredths of the TTL.
		cache.mu.RLock()
		now := time.Now()
		for element := cache.evictionOrder.Front(); element != nil; element = element.Next() {
			group, ok := cache.groups[element.Value.(string)]
			if !ok {
				continue
			}
			left := math.Round(float64(group.expiresAt.Sub(now))/float64(ttl)*100) / 100
			fmt.Fprintf(&out, "  %s %s session=%s provider=%s seq=%d left=%.2f\n", group.authID, strings.Join(group.aliases, ","),
				group.binding.sessionID, group.binding.provider, group.binding.sequence, left)
		}
		fmt.Fprintf(&out, "  entries=%d\n", len(cache.entries))
		cache.mu.RUnlock()
	}
	return out.String()
}
