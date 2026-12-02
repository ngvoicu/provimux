package cliproxy

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"go/ast"
	"go/constant"
	"go/importer"
	"go/parser"
	"go/token"
	gotypes "go/types"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"testing"
)

// Provimux: the executors' source, read with its types (go/types over the package's own source, its dependencies from
// their compiled export data), so that no call is followed by name. From every method of a listed kind's executor
// types the walk follows every function and method of the executors' package it reaches, transitively: a call, a
// function or a method used as a value, a goroutine, a deferred call, a call through an interface (to every method of
// the package that can answer it), and the function literals inside them. In everything it reaches:
//
//   - every call of the payload helpers that applies payload rules (an exported function or method of package helps
//     that statically reaches its rule application) passes a protocol the source tells: a constant, a translator
//     format variable assigned only from constants in the same function, or the executor's constant identifier; and
//     every such protocol is in the kind's set (provimuxPayloadProtocols), which is no larger than what its code passes;
//   - no expression has the type of another executor (a constructor's result, a field, a conversion, a delegation),
//     and the kind's types hold none.
//
// What it does not follow: a function value whose value comes from outside what it reads (a field set by a
// constructor or a test, a callback in the request's options, a library's handler). A variable of the function
// assigned there only literals or the package's functions is placed and followed; every other call of a function
// value must be on walkReviewedValues, each read, or the walk fails. Other packages' code is not walked: no package
// the executors depend on applies payload rules but the helpers (the test checks it), so the helpers' entry points
// are all there is to find.

const (
	walkExecutorPkg = "github.com/router-for-me/CLIProxyAPI/v8/internal/runtime/executor"
	walkHelpsPkg    = walkExecutorPkg + "/helps"
	walkAuthPkg     = "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/auth"
	walkRuleCore    = "applyPayloadConfigWithTrackedPathsForExecutorAndAuthDoc"
)

// walkListed is one package as go list tells it.
type walkListed struct {
	ImportPath, Dir, Export string
	GoFiles                 []string
	Imports                 []string
}

// walkSource is the executors' package and the helpers, type-checked from their source.
type walkSource struct {
	fset  *token.FileSet
	info  *gotypes.Info
	pkgs  map[string]*gotypes.Package
	files map[string][]*ast.File
	deps  map[string]walkListed
}

func walkTypeCheck(t *testing.T) *walkSource {
	t.Helper()
	cmd := exec.Command("go", "list", "-export", "-deps", "-json=ImportPath,Dir,Export,GoFiles,Imports", walkExecutorPkg)
	cmd.Dir = filepath.Join("..", "..")
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("go list: %v: %s", err, stderr.String())
	}
	src := &walkSource{fset: token.NewFileSet(), pkgs: map[string]*gotypes.Package{}, files: map[string][]*ast.File{}, deps: map[string]walkListed{},
		info: &gotypes.Info{Types: map[ast.Expr]gotypes.TypeAndValue{}, Defs: map[*ast.Ident]gotypes.Object{}, Uses: map[*ast.Ident]gotypes.Object{},
			Selections: map[*ast.SelectorExpr]*gotypes.Selection{}}}
	for decoder := json.NewDecoder(bytes.NewReader(out)); ; {
		var p walkListed
		if errDecode := decoder.Decode(&p); errors.Is(errDecode, io.EOF) {
			break
		} else if errDecode != nil {
			t.Fatal(errDecode)
		}
		src.deps[p.ImportPath] = p
	}
	imp := importer.ForCompiler(src.fset, "gc", func(path string) (io.ReadCloser, error) {
		p, ok := src.deps[path]
		if !ok || p.Export == "" {
			return nil, fmt.Errorf("no export data for %s", path)
		}
		return os.Open(p.Export)
	})
	for _, path := range []string{walkHelpsPkg, walkExecutorPkg} {
		p, ok := src.deps[path]
		if !ok {
			t.Fatalf("go list gave no %s", path)
		}
		for _, name := range p.GoFiles {
			file, errParse := parser.ParseFile(src.fset, filepath.Join(p.Dir, name), nil, 0)
			if errParse != nil {
				t.Fatal(errParse)
			}
			src.files[path] = append(src.files[path], file)
		}
		pkg, errCheck := (&gotypes.Config{Importer: imp}).Check(path, src.fset, src.files[path], src.info)
		if errCheck != nil {
			t.Fatalf("type-checking %s: %v", path, errCheck)
		}
		src.pkgs[path] = pkg
	}
	return src
}

// walkKey names a function or method across the two type-checks: "Name" or "Recv.Name".
func walkKey(fn *gotypes.Func) string {
	if recv := fn.Type().(*gotypes.Signature).Recv(); recv != nil {
		if named := walkNamed(recv.Type()); named != nil {
			return named.Obj().Name() + "." + fn.Name()
		}
	}
	return fn.Name()
}

// walkNamed is the named type of t, through a pointer.
func walkNamed(t gotypes.Type) *gotypes.Named {
	if ptr, ok := gotypes.Unalias(t).(*gotypes.Pointer); ok {
		t = ptr.Elem()
	}
	named, _ := gotypes.Unalias(t).(*gotypes.Named)
	return named
}

// walkDecls maps each function and method declared in files to its declaration.
func walkDecls(info *gotypes.Info, files []*ast.File) map[*gotypes.Func]*ast.FuncDecl {
	decls := map[*gotypes.Func]*ast.FuncDecl{}
	for _, file := range files {
		for _, decl := range file.Decls {
			if fn, ok := decl.(*ast.FuncDecl); ok && fn.Body != nil {
				if obj, okObj := info.Defs[fn.Name].(*gotypes.Func); okObj {
					decls[obj] = fn
				}
			}
		}
	}
	return decls
}

// walkFamily is the helpers' entry points that apply payload rules (exported, reaching the rule application through
// their own functions and methods), each with the index of its parameter named protocol (-1: none).
func walkFamily(t *testing.T, src *walkSource) map[string]int {
	t.Helper()
	decls := walkDecls(src.info, src.files[walkHelpsPkg])
	calls := map[*gotypes.Func][]*gotypes.Func{}
	for fn, decl := range decls {
		ast.Inspect(decl.Body, func(n ast.Node) bool {
			if id, ok := n.(*ast.Ident); ok {
				if callee, okFn := src.info.Uses[id].(*gotypes.Func); okFn && callee.Pkg() == src.pkgs[walkHelpsPkg] {
					calls[fn] = append(calls[fn], callee.Origin())
				}
			}
			return true
		})
	}
	reaches := map[*gotypes.Func]bool{}
	for fn := range decls {
		if fn.Name() == walkRuleCore {
			reaches[fn] = true
		}
	}
	if len(reaches) != 1 {
		t.Fatalf("helps: no %s", walkRuleCore)
	}
	for changed := true; changed; {
		changed = false
		for fn := range decls {
			if !reaches[fn] && slices.ContainsFunc(calls[fn], func(callee *gotypes.Func) bool { return reaches[callee] }) {
				reaches[fn], changed = true, true
			}
		}
	}
	family := map[string]int{}
	for fn := range reaches {
		if !fn.Exported() {
			continue
		}
		params, index := fn.Type().(*gotypes.Signature).Params(), -1
		for i := 0; i < params.Len(); i++ {
			if params.At(i).Name() == "protocol" {
				index = i
			}
		}
		family[walkKey(fn)] = index
	}
	return family
}

// The walk, for every listed kind; then the reviewer's two mutations are run against it in the container (the
// result says so): a helper method on the Meta executor's path that applies the rules with "gemini", and one that
// delegates to the Claude executor. Each must fail it.
func TestProvimuxListedKindsApplyPayloadRulesOnlyWithTheirProtocols(t *testing.T) {
	src := walkTypeCheck(t)
	execPkg := src.pkgs[walkExecutorPkg]

	// No package the executors depend on applies payload rules but the helpers: none of them imports the helpers.
	for path, p := range src.deps {
		if path != walkExecutorPkg && path != walkHelpsPkg && slices.Contains(p.Imports, walkHelpsPkg) {
			t.Errorf("%s, a dependency of the executors, imports the payload helpers: the walk does not read it", path)
		}
	}

	family := walkFamily(t, src)
	for key, index := range family {
		if index < 0 {
			t.Errorf("helps.%s applies payload rules and takes no parameter named protocol", key)
		}
	}
	if len(family) < 5 {
		t.Fatalf("fixture: the helpers' entry points %v", family)
	}

	decls := walkDecls(src.info, src.files[walkExecutorPkg])
	iface := src.pkgs[walkExecutorPkg].Imports()
	var providerExecutor *gotypes.Interface
	for _, imported := range iface {
		if imported.Path() == walkAuthPkg {
			providerExecutor, _ = imported.Scope().Lookup("ProviderExecutor").Type().Underlying().(*gotypes.Interface)
		}
	}
	if providerExecutor == nil {
		t.Fatal("fixture: no ProviderExecutor interface")
	}
	// The package's executor types: every named type that is a provider executor, or is named as one.
	executors := map[*gotypes.TypeName]bool{}
	scope := execPkg.Scope()
	for _, name := range scope.Names() {
		typeName, ok := scope.Lookup(name).(*gotypes.TypeName)
		if !ok {
			continue
		}
		if strings.HasSuffix(name, "Executor") || gotypes.Implements(gotypes.NewPointer(typeName.Type()), providerExecutor) || gotypes.Implements(typeName.Type(), providerExecutor) {
			executors[typeName] = true
		}
	}
	// Every method of the package by name, for a call through an interface.
	methodsByName := map[string][]*gotypes.Func{}
	for fn := range decls {
		if fn.Type().(*gotypes.Signature).Recv() != nil {
			methodsByName[fn.Name()] = append(methodsByName[fn.Name()], fn)
		}
	}

	kinds := map[string][]string{
		"claude":               {"ClaudeExecutor"},
		"codex":                {"CodexAutoExecutor", "CodexExecutor", "CodexWebsocketsExecutor"},
		"openai-compatibility": {"OpenAICompatExecutor"},
		"meta":                 {"MetaExecutor"},
	}
	if len(kinds) != len(provimuxPayloadProtocols) {
		t.Fatalf("the walk covers %v, provimuxPayloadProtocols lists %v", kinds, provimuxPayloadProtocols)
	}
	names := make([]string, 0, len(kinds))
	for kind := range kinds {
		names = append(names, kind)
	}
	sort.Strings(names)
	for _, kind := range names {
		own := map[*gotypes.TypeName]bool{}
		for _, typeName := range kinds[kind] {
			obj, ok := scope.Lookup(typeName).(*gotypes.TypeName)
			if !ok || !executors[obj] {
				t.Fatalf("%s: no executor type %s", kind, typeName)
			}
			own[obj] = true
		}
		other := func(t gotypes.Type) *gotypes.TypeName {
			if named := walkNamed(t); named != nil && executors[named.Obj()] && !own[named.Obj()] && named.Obj().Pkg() == execPkg {
				return named.Obj()
			}
			return nil
		}
		pos := func(n ast.Node) string {
			p := src.fset.Position(n.Pos())
			return fmt.Sprintf("%s:%d", filepath.Base(p.Filename), p.Line)
		}

		var queue []*gotypes.Func
		seen := map[*gotypes.Func]bool{}
		push := func(fn *gotypes.Func) {
			fn = fn.Origin()
			if _, declared := decls[fn]; declared && !seen[fn] {
				seen[fn] = true
				queue = append(queue, fn)
			}
		}
		// The kind's types: none holds another executor; their methods are the roots.
		for obj := range own {
			if st, ok := obj.Type().Underlying().(*gotypes.Struct); ok {
				for i := 0; i < st.NumFields(); i++ {
					if executor := other(st.Field(i).Type()); executor != nil {
						t.Errorf("%s: the type %s holds the executor %s (a delegation)", kind, obj.Name(), executor.Name())
					}
				}
			}
			named := obj.Type().(*gotypes.Named)
			for i := 0; i < named.NumMethods(); i++ {
				push(named.Method(i))
			}
		}
		// dispatch is every method of the package that can answer a call of method m through an interface.
		dispatch := func(m *gotypes.Func) {
			recv := m.Type().(*gotypes.Signature).Recv()
			if recv == nil {
				return
			}
			in, ok := recv.Type().Underlying().(*gotypes.Interface)
			if !ok {
				return
			}
			for _, candidate := range methodsByName[m.Name()] {
				named := walkNamed(candidate.Type().(*gotypes.Signature).Recv().Type())
				if named != nil && (gotypes.Implements(named, in) || gotypes.Implements(gotypes.NewPointer(named), in)) {
					push(candidate)
				}
			}
		}

		// placed reports whether every value the function variable v can hold is read by the walk: v is a variable of
		// decl assigned there only function literals (read where they stand) or the package's functions (followed).
		placed := func(decl *ast.FuncDecl, v *gotypes.Var) bool {
			if v.Pkg() != execPkg || v.IsField() || v.Parent() == nil || v.Pos() < decl.Pos() || v.Pos() > decl.End() {
				return false
			}
			ok := true
			value := func(rhs ast.Expr) {
				switch r := ast.Unparen(rhs).(type) {
				case *ast.FuncLit:
					return
				case *ast.Ident, *ast.SelectorExpr:
					if id := walkCallee(&ast.CallExpr{Fun: r}); id != nil {
						if fn, isFn := src.info.Uses[id].(*gotypes.Func); isFn && fn.Pkg() == execPkg {
							return
						}
					}
				}
				ok = false
			}
			ast.Inspect(decl, func(n ast.Node) bool {
				switch s := n.(type) {
				case *ast.AssignStmt:
					for i, lhs := range s.Lhs {
						if lid, isID := lhs.(*ast.Ident); isID && (src.info.Defs[lid] == v || src.info.Uses[lid] == v) {
							if len(s.Rhs) != len(s.Lhs) {
								ok = false
								continue
							}
							value(s.Rhs[i])
						}
					}
				case *ast.ValueSpec:
					for i, vid := range s.Names {
						if src.info.Defs[vid] == v && i < len(s.Values) {
							value(s.Values[i])
						}
					}
				case *ast.UnaryExpr:
					if uid, isID := s.X.(*ast.Ident); isID && s.Op == token.AND && src.info.Uses[uid] == v {
						ok = false
					}
				}
				return true
			})
			return ok
		}
		passed := map[string]bool{}
		delegated := map[string]bool{} // one report per function and executor
		calls := 0
		var unplaced []walkUnplaced
		for len(queue) > 0 {
			fn := queue[0]
			queue = queue[1:]
			decl := decls[fn]
			where := walkKey(fn)
			// resolve is the protocol values an argument of a call in decl can hold, nil where the source does not tell.
			resolve := func(arg ast.Expr) []string {
				if tv := src.info.Types[arg]; tv.Value != nil && tv.Value.Kind() == constant.String {
					return []string{constant.StringVal(tv.Value)}
				}
				call, ok := arg.(*ast.CallExpr)
				if !ok || len(call.Args) != 0 {
					return nil
				}
				sel, ok := call.Fun.(*ast.SelectorExpr)
				if !ok {
					return nil
				}
				switch sel.Sel.Name {
				case "Identifier": // the executor's identifier, where its method returns one constant
					method, okMethod := src.info.Uses[sel.Sel].(*gotypes.Func)
					if !okMethod || decls[method.Origin()] == nil {
						return nil
					}
					body := decls[method.Origin()].Body.List
					if len(body) != 1 {
						return nil
					}
					ret, okRet := body[0].(*ast.ReturnStmt)
					if !okRet || len(ret.Results) != 1 {
						return nil
					}
					if tv := src.info.Types[ret.Results[0]]; tv.Value != nil && tv.Value.Kind() == constant.String {
						return []string{constant.StringVal(tv.Value)}
					}
					return nil
				case "String": // a translator format variable, assigned only from constants in this function
					id, okID := sel.X.(*ast.Ident)
					if !okID {
						return nil
					}
					variable, okVar := src.info.Uses[id].(*gotypes.Var)
					if !okVar {
						return nil
					}
					var values []string
					readable := true
					value := func(rhs ast.Expr) {
						if tv := src.info.Types[rhs]; tv.Value != nil && tv.Value.Kind() == constant.String {
							values = append(values, constant.StringVal(tv.Value))
							return
						}
						if rc, okCall := rhs.(*ast.CallExpr); okCall && len(rc.Args) == 1 {
							if from, okFrom := src.info.Uses[walkCallee(rc)].(*gotypes.Func); okFrom && from.Name() == "FromString" {
								if tv := src.info.Types[rc.Args[0]]; tv.Value != nil && tv.Value.Kind() == constant.String {
									values = append(values, constant.StringVal(tv.Value))
									return
								}
							}
						}
						readable = false
					}
					assigned := false
					ast.Inspect(decl, func(n ast.Node) bool {
						switch s := n.(type) {
						case *ast.AssignStmt:
							for i, lhs := range s.Lhs {
								lid, okLID := lhs.(*ast.Ident)
								if !okLID || (src.info.Defs[lid] != variable && src.info.Uses[lid] != variable) {
									continue
								}
								assigned = true
								if len(s.Rhs) != len(s.Lhs) {
									readable = false
									continue
								}
								value(s.Rhs[i])
							}
						case *ast.ValueSpec:
							for i, vid := range s.Names {
								if src.info.Defs[vid] == variable {
									assigned = true
									if i < len(s.Values) {
										value(s.Values[i])
									} else {
										readable = false
									}
								}
							}
						case *ast.UnaryExpr: // its address taken: written elsewhere
							if uid, okUID := s.X.(*ast.Ident); okUID && s.Op == token.AND && src.info.Uses[uid] == variable {
								readable = false
							}
						}
						return true
					})
					if !assigned || !readable {
						return nil
					}
					return values
				}
				return nil
			}
			calledFuns := map[*ast.Ident]bool{}
			ast.Inspect(decl, func(n ast.Node) bool {
				// Any expression of another executor's type, in any position, is a delegation.
				if expr, ok := n.(ast.Expr); ok {
					if tv, okTV := src.info.Types[expr]; okTV {
						if executor := other(tv.Type); executor != nil && !delegated[where+" "+executor.Name()] {
							delegated[where+" "+executor.Name()] = true
							t.Errorf("%s: %s (%s) has a value of the executor %s: %s (a delegation)", kind, pos(n), where, executor.Name(), gotypes.ExprString(expr))
						}
					}
				}
				switch node := n.(type) {
				case *ast.CallExpr:
					id := walkCallee(node)
					if id == nil {
						if tv := src.info.Types[node.Fun]; !tv.IsType() && !tv.IsBuiltin() {
							if _, lit := node.Fun.(*ast.FuncLit); !lit {
								unplaced = append(unplaced, walkUnplaced{pos(node), where + " " + gotypes.ExprString(node.Fun)})
							}
						}
						return true
					}
					calledFuns[id] = true
					callee, isFunc := src.info.Uses[id].(*gotypes.Func)
					if !isFunc {
						if v, isVar := src.info.Uses[id].(*gotypes.Var); isVar && !placed(decl, v) {
							unplaced = append(unplaced, walkUnplaced{pos(node), where + " " + v.Name()})
						}
						return true
					}
					if callee.Pkg() == nil || callee.Pkg().Path() != walkHelpsPkg {
						return true
					}
					index, applies := family[walkKey(callee.Origin())]
					if !applies {
						return true
					}
					calls++
					if index < 0 || index >= len(node.Args) {
						t.Errorf("%s: %s (%s) calls helps.%s without its protocol", kind, pos(node), where, walkKey(callee))
						return true
					}
					values := resolve(node.Args[index])
					if len(values) == 0 {
						t.Errorf("%s: %s (%s) calls helps.%s with a protocol the source does not tell: %s", kind, pos(node), where, walkKey(callee), gotypes.ExprString(node.Args[index]))
					}
					for _, value := range values {
						passed[value] = true
						if !slices.Contains(provimuxPayloadProtocols[kind], value) {
							t.Errorf("%s: %s (%s) calls helps.%s with the protocol %q, not in %v", kind, pos(node), where, walkKey(callee), value, provimuxPayloadProtocols[kind])
						}
					}
				case *ast.Ident:
					if fnObj, ok := src.info.Uses[node].(*gotypes.Func); ok {
						if fnObj.Pkg() == execPkg {
							push(fnObj)
						}
						dispatch(fnObj)
						// Inspect visits a call before the name it calls: a name of the helpers not seen as called is a value.
						if fnObj.Pkg() != nil && fnObj.Pkg().Path() == walkHelpsPkg && !calledFuns[node] {
							if _, applies := family[walkKey(fnObj.Origin())]; applies {
								t.Errorf("%s: %s (%s) uses helps.%s as a value", kind, pos(node), where, walkKey(fnObj))
							}
						}
					}
				}
				return true
			})
		}
		if calls == 0 {
			t.Errorf("%s: no call that applies payload rules found", kind)
		}
		for _, protocol := range provimuxPayloadProtocols[kind] {
			if !passed[protocol] {
				t.Errorf("%s: %q is in its set, and its code passes %v", kind, protocol, passed)
			}
		}
		t.Logf("%s: %d functions and methods reached, %d calls that apply payload rules, protocols %v, %d calls of function values it does not place, each reviewed",
			kind, len(seen), calls, passed, len(unplaced))
		for _, u := range unplaced {
			if _, ok := walkReviewedValues[u.key]; !ok {
				t.Errorf("%s: %s (%s): a call of a function value the walk cannot follow; read what it can hold, and add it to walkReviewedValues only if it cannot apply payload rules or reach another executor",
					kind, u.at, u.key)
			}
		}
	}
}

// walkUnplaced is a call of a function value the walk cannot place: where, and "function value".
type walkUnplaced struct{ at, key string }

// walkReviewedValues are the calls of function values, in the code the listed kinds reach, whose value comes from
// outside what the walk reads, each read and found unable to apply payload rules or to reach another executor. A new
// one fails the walk until it is read.
var walkReviewedValues = map[string]string{
	"ClaudeExecutor.upstreamModel upstreamModelNormalizer":                   "a field func(string) string: maps a model name, holds no request",
	"ClaudeExecutor.fetchClaudeOAuthProfile oauthProfileFetcher":             "a field: fetches the account's profile, holds no request",
	"ClaudeExecutor.fetchClaudeOAuthProfile cancelProfile":                   "context.WithTimeout's cancel",
	"claudeCodeCurrentTime claudeCodeCurrentTimeFunc":                        "a clock (cfg, auth) time.Time, set by tests",
	"alignCodexContentEncoding GetBody":                                      "net/http's own body reader of the request",
	"nowCodexBootstrap fn":                                                   "a clock: time.Now, replaced by tests",
	"CodexWebsocketsExecutor.streamCodexDuplex duplexStateObserver":          "a field func(event string, ready bool): an observer, holds no request",
	"CodexWebsocketsExecutor.streamCodexDuplex cancel":                       "a context's cancel",
	"CodexWebsocketsExecutor.streamCodexDuplex RequestBeforeAuthInterceptor": "the handlers' plugin request interceptor on a follow-up turn: it runs before the executor translates the request and applies the payload rules (it runs plugins, never payload rules)",
	"CodexWebsocketsExecutor.streamCodexDuplex RequestAfterAuthInterceptor":  "the same, after credential selection",
	"codexWebsocketSession.setActiveLocked activeCancel":                     "a context's cancel",
	"codexWebsocketSession.clearActive activeCancel":                         "a context's cancel",
	"codexWebsocketSession.writeMessage testWebsocketWritePayloadHook":       "a test hook (conn), nil outside tests",
	"codexWebsocketSession.writeMessage testWebsocketWriteChunkHook":         "a test hook (index, total), nil outside tests",
	"codexWebsocketSession.configureConn defaultCloseHandler":                "the WebSocket library's own close handler",
}

// walkCallee is the identifier a call names (a function, a method, a qualified function), nil for a call of anything
// else (a function literal, a call's result, an index).
func walkCallee(call *ast.CallExpr) *ast.Ident {
	fun := ast.Unparen(call.Fun)
	if index, ok := fun.(*ast.IndexExpr); ok {
		fun = index.X
	}
	if index, ok := fun.(*ast.IndexListExpr); ok {
		fun = index.X
	}
	switch f := fun.(type) {
	case *ast.Ident:
		return f
	case *ast.SelectorExpr:
		return f.Sel
	}
	return nil
}
