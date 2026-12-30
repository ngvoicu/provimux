package auth

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
)

// Provimux: row 15 of the design's 15.6, settled by reading this package's source as the compiler does. The rule sits
// in Pick, one line before the binding is looked up; that is enough only if Pick is the one place a named
// conversation's binding in the session cache decides an account. Every read of the cache that can hand an account back
// is listed here with the function it is in. A read upstream adds, or moves, fails this test, and whoever syncs reads
// it again.

// provimuxCacheReads is every place in this package, outside Provimux's own files and tests, that reads a binding out
// of the session cache, by method and function, and every caller of the selector's own readers. Pick honours a
// binding, after the rule (and its keepalive branch, which the rule notes and never returns); LookupAffinity only
// observes (it selects nothing); explicitAffinityBinding is Pick's look-up; and peekRequestBinding (with its wrappers
// boundAuthForRequest and peekBoundAuthForRequest) is used only where session-affinity-rebind-on is "never" for the
// model (rebindNeverForModel), where the rule is not in effect.
// In 8.1.33, Pick can also adopt a concurrent binding after a restore or a failed conditional bind.
// Both cache calls that can return that account run after provimuxReturn.
var provimuxCacheReads = map[string][]string{
	"Get":                              {"selector.go:LookupAffinity"},
	"PeekWithBinding":                  {"selector.go:peekRequestBinding"},
	"getAndRefreshWithBindingProvider": {"selector.go:explicitAffinityBinding"},
	"getWithAffinityOnly":              {"selector.go:Pick"},
	"latestParentAffinityAuth":         {"selector.go:Pick", "selector.go:pickAntigravityKeepaliveReadOnly"},
	"latestSessionAuth":                {"selector.go:LookupAffinity", "selector.go:peekRequestBinding"},
	"latestSessionAuthWithState":       {"selector.go:Pick", "selector.go:pickAntigravityKeepaliveReadOnly"},
	"latestSessionBindingWithProvider": {"selector.go:Pick", "selector.go:explicitAffinityBinding"},
	"latestSessionBindingWithState":    {"selector.go:ownSessionCrossAccountHistory"},
	"peekWithAffinityOnly":             {"selector.go:pickAntigravityKeepaliveReadOnly"},
	"peekWithBindingProvider":          {"selector.go:explicitAffinityBinding"},
	"releasedSessionHistory":           {"selector.go:Pick"},
	// Binding reads while resolving concurrent requests.
	"peekConcurrentExplicitBinding":                              {"selector.go:Pick"},
	"setSessionAliasesPreserveForeignOwnersIfUnchangedWithEpoch": {"selector.go:Pick"},
	// Release checks and timing metadata never return an account.
	"isReleasedAfterForModel": {"selector.go:Pick"},
	"TTL":                     {"selector.go:Pick", "selector.go:onResultWithExplicitBinding"},
	"now":                     {"selector.go:now"},
	// The selector's readers, by caller.
	"explicitAffinityBinding": {"selector.go:Pick", "selector.go:pickAntigravityKeepaliveReadOnly"},
	"peekRequestBinding":      {"conductor_home.go:findAllAntigravityCreditsCandidateAuths", "conductor_selection.go:reconcilePoolCooldownTerminalErrorAt", "conductor_selection.go:shouldRetryAfterErrorWithAttempted", "selector.go:peekBoundAuthForRequest"},
	"peekBoundAuthForRequest": {"conductor_home.go:isSessionAffinityBoundToOtherAuth", "selector.go:boundAuthForRequest"},
	"boundAuthForRequest":     {"conductor_execution.go:normalizeSessionAffinityNeverTerminalError"},
}

// provimuxCacheWrites are the session cache's methods that read no binding for a selection: they write, refresh,
// remove or count. Every other method called on the cache is a read and must be in provimuxCacheReads.
var provimuxCacheWrites = map[string]bool{
	"invalidateAuthUnprotectedWithModels": true, "invalidateSessionsWithVerified": true,
	"setSessionAliasesAdoptedPreserveOtherLiveBindings": true, "touchWithDetails": true,
	"CompareAndDelete": true, "InvalidateAuthCount": true, "InvalidateAuthUnprotectedCount": true, "InvalidateSessions": true, "InvalidationEpoch": true,
	"MarkCrossAccount": true, "MarkSessionCrossAccountForAuth": true, "MarkSessionCrossAccountForScopeAndAuth": true, "Stop": true, "Touch": true,
	"setAliasesWithCrossAccountPreserveForeignOwnersIfEpoch": true, "setSessionAliasesPreserveForeignOwnersIfEpoch": true,
}

// provimuxNeverOnlyReaders are read only where rebind-on is "never" for the model: a caller outside the selector's own
// wrappers must test that first, unless it is an observer.
var provimuxNeverOnlyReaders = map[string]bool{"peekRequestBinding": true, "boundAuthForRequest": true, "peekBoundAuthForRequest": true}

// provimuxBindingObservers read a binding and choose no account with it. isSessionAffinityBoundToOtherAuth (8.1.9)
// marks an Antigravity credits attempt on another account than the binding's as a cross-account one.
var provimuxBindingObservers = map[string]bool{"conductor_home.go:isSessionAffinityBoundToOtherAuth": true}

func TestProvimuxSessionReturnPickIsWhereBindingsAreHonoured(t *testing.T) {
	fset := token.NewFileSet()
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	got := map[string][]string{}
	for _, name := range files {
		if strings.HasSuffix(name, "_test.go") || strings.HasPrefix(name, "provimux_") {
			continue
		}
		src, errRead := os.ReadFile(name)
		if errRead != nil {
			t.Fatal(errRead)
		}
		file, errParse := parser.ParseFile(fset, name, src, 0)
		if errParse != nil {
			t.Fatal(errParse)
		}
		for _, decl := range file.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok || fn.Body == nil {
				continue
			}
			ast.Inspect(fn.Body, func(n ast.Node) bool {
				call, ok := n.(*ast.CallExpr)
				if !ok {
					return true
				}
				sel, ok := call.Fun.(*ast.SelectorExpr)
				if !ok {
					return true
				}
				method := sel.Sel.Name
				onCache := false
				if inner, okInner := sel.X.(*ast.SelectorExpr); okInner && inner.Sel.Name == "cache" {
					onCache = true
				}
				switch {
				case method == "explicitAffinityBinding" || provimuxNeverOnlyReaders[method]:
				case onCache && !provimuxCacheWrites[method]:
				default:
					return true
				}
				where := name + ":" + fn.Name.Name
				got[method] = append(got[method], where)
				if provimuxNeverOnlyReaders[method] && name != "selector.go" && !provimuxBindingObservers[where] {
					before := string(src[fset.Position(fn.Body.Pos()).Offset:fset.Position(call.Pos()).Offset])
					if !strings.Contains(before, "rebindNeverForModel") && !strings.Contains(before, "rebindOnNever") {
						t.Errorf("%s reads a binding with %s without testing rebind-on never first", where, method)
					}
				}
				return true
			})
		}
	}
	for method, places := range got {
		sort.Strings(places)
		got[method] = dedupe(places)
	}
	for method, want := range provimuxCacheReads {
		if strings.Join(got[method], ",") != strings.Join(want, ",") {
			t.Errorf("%s is read in %v; the rule was placed for %v. Read the new place: if it honours a named conversation's binding, the rule must decide there too", method, got[method], want)
		}
	}
	for method := range got {
		if _, known := provimuxCacheReads[method]; !known {
			t.Errorf("unexpected read %s in %v: a method on the cache that is not a known write is a read; classify it", method, got[method])
		}
	}
}

func dedupe(sorted []string) []string {
	out := sorted[:0]
	for i, s := range sorted {
		if i == 0 || s != sorted[i-1] {
			out = append(out, s)
		}
	}
	return out
}

// TestProvimuxSessionReturnTwoLines: the two lines of 15.3 are where the design puts them: the field is the selector's,
// and in Pick the rule is the statement right before the binding is looked up, with Pick's own values.
func TestProvimuxSessionReturnTwoLines(t *testing.T) {
	fset := token.NewFileSet()
	src, err := os.ReadFile("selector.go")
	if err != nil {
		t.Fatal(err)
	}
	file, err := parser.ParseFile(fset, "selector.go", src, 0)
	if err != nil {
		t.Fatal(err)
	}
	text := func(n ast.Node) string {
		return string(src[fset.Position(n.Pos()).Offset:fset.Position(n.End()).Offset])
	}
	foundField, foundCall := false, false
	for _, decl := range file.Decls {
		switch d := decl.(type) {
		case *ast.GenDecl:
			for _, spec := range d.Specs {
				ts, ok := spec.(*ast.TypeSpec)
				if !ok || ts.Name.Name != "SessionAffinitySelector" {
					continue
				}
				for _, field := range ts.Type.(*ast.StructType).Fields.List {
					if len(field.Names) == 1 && field.Names[0].Name == "provimux" && text(field.Type) == "provimuxSessionReturn" {
						foundField = true
					}
				}
			}
		case *ast.FuncDecl:
			if d.Name.Name != "Pick" || d.Recv == nil || !strings.Contains(text(d.Recv), "SessionAffinitySelector") {
				continue
			}
			// Since 8.1.9 the first look-up is upstream's keepalive branch (it looks the binding up read-only), then
			// explicitAffinityBinding: the rule is the statement right before the branch.
			for i, stmt := range d.Body.List {
				ifStmt, ok := stmt.(*ast.IfStmt)
				if !ok || ifStmt.Init != nil || text(ifStmt.Cond) != "isKeepalive" || !strings.Contains(text(ifStmt.Body), "pickAntigravityKeepaliveReadOnly") {
					continue
				}
				if i > 0 && text(d.Body.List[i-1]) == `s.provimuxReturn(explicitID != "" && !isSubagent && !isFork, cacheKey, fallbackKey, provimuxMayUse(isKeepalive, available), now)` {
					foundCall = true
				}
			}
		}
	}
	if !foundField || !foundCall {
		t.Fatalf("selector.go: the field found %v, the call right before the look-up found %v", foundField, foundCall)
	}
}
