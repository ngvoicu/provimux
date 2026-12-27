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
// It fails closed on function values. A call of a function value is followed only on positive evidence of where the
// value comes from: a variable declared in the same function by an assignment, every binding of it there a plain
// assignment of a function literal (read where it stands) or of a function or method of the package (followed). Any
// other call of a function value is unresolved, whatever it is (a range variable, a map or slice element, a struct
// field, a call's result, a parameter, a channel receive, a package variable, an interface method value), and an
// unresolved call fails the walk unless its site is on walkReviewedValues, each read. Other packages' code is not
// walked: no package the executors depend on applies payload rules but the helpers (the test reads every one that
// imports them and checks it), so the helpers' entry points are all there is to find. TestProvimuxDriftWalkCatchesEachPattern runs the same walk over
// testdata/walkcases, one function per pattern, and expects a failure at each.

const (
	walkExecutorPkg = "github.com/router-for-me/CLIProxyAPI/v8/internal/runtime/executor"
	walkHelpsPkg    = walkExecutorPkg + "/helps"
	walkAuthPkg     = "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/auth"
	walkRuleCore    = "applyPayloadConfigWithTrackedPathsForExecutorAndAuthDocWithHooksAndTools"
)

// walkListed is one package as go list tells it.
type walkListed struct {
	ImportPath, Dir, Export string
	GoFiles                 []string
	Imports                 []string
}

// walkSource is a package, the helpers and its dependencies that import the helpers, type-checked from their source.
type walkSource struct {
	target string // the walked package's import path
	fset   *token.FileSet
	info   *gotypes.Info
	pkgs   map[string]*gotypes.Package
	files  map[string][]*ast.File
	deps   map[string]walkListed
}

// walkTypeCheck lists the package named by listArg (an import path, or a directory from the module's root) and its
// dependencies with their compiled export data, and type-checks from their source the helpers and every listed package
// that imports them, the named one included.
func walkTypeCheck(t *testing.T, listArg string) *walkSource {
	t.Helper()
	cmd := exec.Command("go", "list", "-export", "-deps", "-json=ImportPath,Dir,Export,GoFiles,Imports", listArg)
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
		src.target = p.ImportPath // go list gives the package named last, after its dependencies
	}
	imp := importer.ForCompiler(src.fset, "gc", func(path string) (io.ReadCloser, error) {
		p, ok := src.deps[path]
		if !ok || p.Export == "" {
			return nil, fmt.Errorf("no export data for %s", path)
		}
		return os.Open(p.Export)
	})
	paths := []string{walkHelpsPkg, src.target}
	for path, p := range src.deps {
		if path != src.target && slices.Contains(p.Imports, walkHelpsPkg) {
			paths = append(paths, path)
		}
	}
	for _, path := range paths {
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

// walkFinding is one thing the walk found wrong: the kind, where, in what function, and what.
type walkFinding struct{ kind, at, where, what string }

func (f walkFinding) String() string {
	return fmt.Sprintf("%s: %s (%s) %s", f.kind, f.at, f.where, f.what)
}

// walkReport is what the walk found for each kind.
type walkReport struct {
	findings []walkFinding
	passed   map[string]map[string]bool // kind -> the protocols its code passes
	calls    map[string]int             // kind -> calls that apply payload rules
	reached  map[string]int             // kind -> functions and methods reached
	reviewed map[string]int             // kind -> unresolved calls of function values on the reviewed list
}

// walkRun walks src's package from the methods of each kind's types (kinds: kind -> type names) and reports every
// call that applies payload rules with a protocol outside protocols[kind] or one the source does not tell, every
// expression of another executor's type, every type of the kind that holds one, and every unresolved call of a
// function value not on reviewed.
func walkRun(t *testing.T, src *walkSource, kinds, protocols map[string][]string, reviewed map[string]string) walkReport {
	t.Helper()
	pkg := src.pkgs[src.target]
	family := walkFamily(t, src)
	decls := walkDecls(src.info, src.files[src.target])
	report := walkReport{passed: map[string]map[string]bool{}, calls: map[string]int{}, reached: map[string]int{}, reviewed: map[string]int{}}

	// The package's executor types: every named type named as one, or that is a provider executor.
	var providerExecutor *gotypes.Interface
	for _, imported := range pkg.Imports() {
		if imported.Path() == walkAuthPkg {
			providerExecutor, _ = imported.Scope().Lookup("ProviderExecutor").Type().Underlying().(*gotypes.Interface)
		}
	}
	executors := map[*gotypes.TypeName]bool{}
	scope := pkg.Scope()
	for _, name := range scope.Names() {
		typeName, ok := scope.Lookup(name).(*gotypes.TypeName)
		if !ok {
			continue
		}
		implements := providerExecutor != nil && (gotypes.Implements(gotypes.NewPointer(typeName.Type()), providerExecutor) || gotypes.Implements(typeName.Type(), providerExecutor))
		if strings.HasSuffix(name, "Executor") || implements {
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
	pos := func(n interface{ Pos() token.Pos }) string {
		p := src.fset.Position(n.Pos())
		return fmt.Sprintf("%s:%d", filepath.Base(p.Filename), p.Line)
	}
	isHelps := func(fn *gotypes.Func) bool { return fn.Pkg() != nil && fn.Pkg().Path() == walkHelpsPkg }

	names := make([]string, 0, len(kinds))
	for kind := range kinds {
		names = append(names, kind)
	}
	sort.Strings(names)
	for _, kind := range names {
		found := func(at, where, format string, args ...any) {
			report.findings = append(report.findings, walkFinding{kind, at, where, fmt.Sprintf(format, args...)})
		}
		own := map[*gotypes.TypeName]bool{}
		for _, typeName := range kinds[kind] {
			obj, ok := scope.Lookup(typeName).(*gotypes.TypeName)
			if !ok || !executors[obj] {
				t.Fatalf("%s: no executor type %s in %s", kind, typeName, src.target)
			}
			own[obj] = true
		}
		other := func(t gotypes.Type) *gotypes.TypeName {
			if named := walkNamed(t); named != nil && executors[named.Obj()] && !own[named.Obj()] && named.Obj().Pkg() == pkg {
				return named.Obj()
			}
			return nil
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
						found(pos(st.Field(i)), obj.Name(), "holds the executor %s (a delegation)", executor.Name())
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

		// resolved reports, on positive evidence only, whether every value the function variable v can hold when called
		// in decl is read by the walk: v is declared in decl by an assignment or a var declaration, and every binding of
		// it there is a plain assignment of a function literal or of a declared function or method of the package, at
		// least one of them. A range variable, a parameter, a result, a type switch's binding, a tuple from a call, a
		// receive, an element, a field, a package variable, a variable whose address is taken, or any binding the walk
		// does not recognise leaves it unresolved.
		resolved := func(decl *ast.FuncDecl, v *gotypes.Var) bool {
			if v.Pkg() != pkg || v.IsField() || v.Pos() < decl.Pos() || v.Pos() > decl.End() {
				return false
			}
			defined, evidence, ok := false, 0, true
			value := func(rhs ast.Expr) {
				switch r := ast.Unparen(rhs).(type) {
				case *ast.FuncLit:
					evidence++
					return
				case *ast.Ident, *ast.SelectorExpr:
					if id := walkCallee(src.info, &ast.CallExpr{Fun: r}); id != nil {
						if fn, isFn := src.info.Uses[id].(*gotypes.Func); isFn && decls[fn.Origin()] != nil {
							evidence++
							return
						}
					}
				}
				ok = false
			}
			binds := func(id ast.Expr) bool {
				ident, isIdent := ast.Unparen(id).(*ast.Ident)
				return isIdent && (src.info.Defs[ident] == v || src.info.Uses[ident] == v)
			}
			ast.Inspect(decl, func(n ast.Node) bool {
				switch s := n.(type) {
				case *ast.AssignStmt:
					for i, lhs := range s.Lhs {
						if !binds(lhs) {
							continue
						}
						if src.info.Defs[lhs.(*ast.Ident)] == v {
							defined = true
						}
						if (s.Tok != token.DEFINE && s.Tok != token.ASSIGN) || len(s.Rhs) != len(s.Lhs) {
							ok = false
							continue
						}
						value(s.Rhs[i])
					}
				case *ast.ValueSpec:
					for i, name := range s.Names {
						if src.info.Defs[name] != v {
							continue
						}
						defined = true
						switch {
						case i < len(s.Values) && len(s.Values) == len(s.Names):
							value(s.Values[i])
						case len(s.Values) != 0:
							ok = false // a tuple from a call
						} // no value: nil until assigned
					}
				case *ast.RangeStmt:
					if (s.Key != nil && binds(s.Key)) || (s.Value != nil && binds(s.Value)) {
						ok = false
					}
				case *ast.UnaryExpr:
					if s.Op == token.AND && binds(s.X) {
						ok = false // its address taken: written through a pointer
					}
				}
				return true
			})
			return defined && ok && evidence > 0
		}

		passed := map[string]bool{}
		delegated := map[string]bool{} // one finding per function and executor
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
							if callee := walkCallee(src.info, rc); callee != nil {
								if from, okFrom := src.info.Uses[callee].(*gotypes.Func); okFrom && from.Name() == "FromString" {
									if tv := src.info.Types[rc.Args[0]]; tv.Value != nil && tv.Value.Kind() == constant.String {
										values = append(values, constant.StringVal(tv.Value))
										return
									}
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
						case *ast.RangeStmt:
							for _, bound := range []ast.Expr{s.Key, s.Value} {
								if rid, okRID := bound.(*ast.Ident); okRID && (src.info.Defs[rid] == variable || src.info.Uses[rid] == variable) {
									readable = false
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
			unresolved := func(at, key string) {
				if _, ok := reviewed[key]; ok {
					report.reviewed[kind]++
					return
				}
				found(at, where, "calls a function value the walk cannot trace (%s); read what it can hold, and add %q to walkReviewedValues only if it cannot apply payload rules or reach another executor", key, key)
			}
			calledFuns := map[*ast.Ident]bool{}
			ast.Inspect(decl, func(n ast.Node) bool {
				// Any expression of another executor's type, in any position, is a delegation.
				if expr, ok := n.(ast.Expr); ok {
					if tv, okTV := src.info.Types[expr]; okTV {
						if executor := other(tv.Type); executor != nil && !delegated[where+" "+executor.Name()] {
							delegated[where+" "+executor.Name()] = true
							found(pos(n), where, "has a value of the executor %s: %s (a delegation)", executor.Name(), gotypes.ExprString(expr))
						}
					}
				}
				switch node := n.(type) {
				case *ast.CallExpr:
					if tv := src.info.Types[node.Fun]; tv.IsType() || tv.IsBuiltin() {
						return true // a conversion or a builtin
					}
					if _, lit := ast.Unparen(node.Fun).(*ast.FuncLit); lit {
						return true // a literal called where it stands: read here
					}
					id := walkCallee(src.info, node)
					if id == nil {
						unresolved(pos(node), where+" "+gotypes.ExprString(node.Fun))
						return true
					}
					calledFuns[id] = true
					switch callee := src.info.Uses[id].(type) {
					case *gotypes.Func:
						if !isHelps(callee) {
							return true // the package's own (followed below) or another package's
						}
						index, applies := family[walkKey(callee.Origin())]
						if !applies {
							return true
						}
						report.calls[kind]++
						if index < 0 || index >= len(node.Args) {
							found(pos(node), where, "calls helps.%s without its protocol", walkKey(callee))
							return true
						}
						values := resolve(node.Args[index])
						if len(values) == 0 {
							found(pos(node), where, "calls helps.%s with a protocol the source does not tell: %s", walkKey(callee), gotypes.ExprString(node.Args[index]))
						}
						for _, value := range values {
							passed[value] = true
							if !slices.Contains(protocols[kind], value) {
								found(pos(node), where, "calls helps.%s with the protocol %q, not in %v", walkKey(callee), value, protocols[kind])
							}
						}
					case *gotypes.Var:
						if !resolved(decl, callee) {
							unresolved(pos(node), where+" "+callee.Name())
						}
					default:
						unresolved(pos(node), where+" "+gotypes.ExprString(node.Fun))
					}
				case *ast.Ident:
					if fnObj, ok := src.info.Uses[node].(*gotypes.Func); ok {
						if fnObj.Pkg() == pkg {
							push(fnObj)
						}
						dispatch(fnObj)
						// Inspect visits a call before the name it calls: a name of the helpers not seen as called is a value.
						if isHelps(fnObj) && !calledFuns[node] {
							if _, applies := family[walkKey(fnObj.Origin())]; applies {
								found(pos(node), where, "uses helps.%s as a value", walkKey(fnObj))
							}
						}
					}
				}
				return true
			})
		}
		report.passed[kind] = passed
		report.reached[kind] = len(seen)
	}
	return report
}

// The walk over the executors: every listed kind, with its protocol set.
func TestProvimuxListedKindsApplyPayloadRulesOnlyWithTheirProtocols(t *testing.T) {
	src := walkTypeCheck(t, walkExecutorPkg)
	if src.target != walkExecutorPkg {
		t.Fatalf("fixture: go list named %s last", src.target)
	}
	family := walkFamily(t, src)
	// No package the executors depend on applies payload rules but the helpers: none of them uses an entry point.
	for path, files := range src.files {
		if path == walkExecutorPkg || path == walkHelpsPkg {
			continue
		}
		for _, file := range files {
			ast.Inspect(file, func(n ast.Node) bool {
				if id, ok := n.(*ast.Ident); ok {
					if fn, okFn := src.info.Uses[id].(*gotypes.Func); okFn && fn.Pkg() != nil && fn.Pkg().Path() == walkHelpsPkg {
						if _, applies := family[walkKey(fn)]; applies {
							t.Errorf("%s: %s, a dependency of the executors, uses helps.%s, which applies payload rules: the walk does not follow it",
								src.fset.Position(id.Pos()), path, walkKey(fn))
						}
					}
				}
				return true
			})
		}
	}
	for key, index := range family {
		if index < 0 {
			t.Errorf("helps.%s applies payload rules and takes no parameter named protocol", key)
		}
	}
	if len(family) < 5 {
		t.Fatalf("fixture: the helpers' entry points %v", family)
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
	report := walkRun(t, src, kinds, provimuxPayloadProtocols, walkReviewedValues)
	for _, finding := range report.findings {
		t.Error(finding)
	}
	for kind := range kinds {
		if report.calls[kind] == 0 {
			t.Errorf("%s: no call that applies payload rules found", kind)
		}
		for _, protocol := range provimuxPayloadProtocols[kind] {
			if !report.passed[kind][protocol] {
				t.Errorf("%s: %q is in its set, and its code passes %v", kind, protocol, report.passed[kind])
			}
		}
		t.Logf("%s: %d functions and methods reached, %d calls that apply payload rules, protocols %v, %d unresolved calls of function values, each on the reviewed list",
			kind, report.reached[kind], report.calls[kind], report.passed[kind], report.reviewed[kind])
	}
}

// The walk catches each pattern, in testdata/walkcases (built only by this test, never part of the gateway): one
// executor type per pattern, each its own kind whose set is {"meta"}, and one that must pass. Each failing pattern must
// give a finding of its own sort at the line that adds it.
func TestProvimuxDriftWalkCatchesEachPattern(t *testing.T) {
	src := walkTypeCheck(t, "./sdk/cliproxy/testdata/walkcases")
	cases := []struct {
		executor, line, what string // the line: a word of the source line the finding must point at
	}{
		{"DirectOutsideExecutor", "walk:direct", `with the protocol "gemini"`},
		{"UnreadableExecutor", "walk:unreadable", "a protocol the source does not tell"},
		{"HelperMethodExecutor", "walk:helper", `with the protocol "gemini"`},
		{"ConditionalHelperExecutor", "walk:helper", `with the protocol "gemini"`},
		{"DelegatingHelperExecutor", "walk:delegate", "a delegation"},
		{"ConstructingExecutor", "walk:construct", "a delegation"},
		{"RangeSliceExecutor", "walk:range", "cannot trace"},
		{"MapExecutor", "walk:map", "cannot trace"},
		{"FieldExecutor", "walk:field", "cannot trace"},
		{"ReturnedExecutor", "walk:returned", "cannot trace"},
		{"ParameterExecutor", "walk:parameter", "cannot trace"},
		{"PlainExecutor", "", ""},
	}
	kinds, protocols := map[string][]string{}, map[string][]string{}
	for _, c := range cases {
		kinds[c.executor] = []string{c.executor}
		protocols[c.executor] = []string{"meta"}
	}
	report := walkRun(t, src, kinds, protocols, nil)
	// The lines that carry each marker, by file:line.
	marked := map[string]string{}
	for _, file := range src.files[src.target] {
		name := src.fset.Position(file.Pos()).Filename
		body, err := os.ReadFile(name)
		if err != nil {
			t.Fatal(err)
		}
		for i, line := range strings.Split(string(body), "\n") {
			if _, marker, ok := strings.Cut(line, "// walk:"); ok {
				marked[fmt.Sprintf("%s:%d", filepath.Base(name), i+1)] = "walk:" + strings.Fields(marker)[0]
			}
		}
	}
	for _, c := range cases {
		var got []walkFinding
		for _, finding := range report.findings {
			if finding.kind == c.executor {
				got = append(got, finding)
			}
		}
		if c.line == "" {
			if len(got) != 0 {
				t.Errorf("%s must pass: %v", c.executor, got)
			}
			if report.calls[c.executor] == 0 || !report.passed[c.executor]["meta"] {
				t.Errorf("%s: the walk did not see its call (calls %d, protocols %v)", c.executor, report.calls[c.executor], report.passed[c.executor])
			}
			continue
		}
		hit := false
		for _, finding := range got {
			if marked[finding.at] == c.line && strings.Contains(finding.what, c.what) {
				hit = true
			}
		}
		if !hit {
			t.Errorf("%s: no finding %q at the line marked %s; found %v", c.executor, c.what, c.line, got)
		} else {
			t.Logf("%s: %v", c.executor, got)
		}
	}
}

// walkUnplaced is a call of a function value the walk cannot place: where, and "function value".
type walkUnplaced struct{ at, key string }

// walkReviewedValues are the calls of function values, in the code the listed kinds reach, that the walk cannot trace
// (a field, a parameter, a value from outside what it reads), each read and found unable to apply payload rules or to
// reach another executor. A new one fails the walk until it is read. Keyed "function value".
var walkReviewedValues = map[string]string{
	// Parameters, each read at its callers (the walk follows those callers, and reads what they pass where it stands).
	"forEachClaudeCacheControlPathDoc visit":           "a parameter; its six callers in claude_executor_cloaking.go each pass a function literal that visits one cache_control",
	"wrapThinkingReplayStream cacheContent":            "a parameter; its callers pass cacheClaudeThinkingReplayContent or cacheKimiThinkingReplayContent, which store a thinking replay",
	"wrapThinkingReplayStream clearContent":            "a parameter; its callers pass clearClaudeThinkingReplayContent or clearKimiThinkingReplayContent, which clear it",
	"recordPassthroughMCPTools recordRename":           "a parameter; both callers (claude_executor_request.go) pass a local function literal recordRename(original, renamed) that records a tool's name",
	"CodexWebsocketsExecutor.streamCodexDuplex ready":  "the parameter of the local waitFor(ready func() bool); both calls pass a function literal that reads the pending state",
	"CodexWebsocketsExecutor.streamCodexDuplex unlock": "a parameter func(); its one caller (codex_websockets_stream.go) passes unlockStreamSession, a local literal that releases the session",
	"CodexExecutor.executeTurn prepareHeaders":         "a local literal that sets Codex headers, routing hints, model headers and content encoding",
	"doCodexRequestWithRetryBuilder prepareHeaders":    "a parameter func(*http.Request); every caller passes a local literal prepareHeaders that sets the request's headers",
	"doCodexRequestWithRetryBuilder buildPlain":        "8.1.36: a parameter; its two callers (doCodexRequest, doCodexRequestWithDoc) each pass a literal that builds the uncompressed retry from the final body",
	"CodexExecutor.executeTurn modelOnlyNonStream":     "8.1.36: a response translator of the registry; it is given no request",
	"CodexExecutor.executeCompact modelOnlyCompact":    "8.1.36: the same",
	"CodexExecutor.ExecuteStream modelOnly":            "8.1.36: the same, for one streamed line",
	"doCodexRequestWithRetryBuilder responseReady":     "a parameter func(*http.Response); its callers pass nil or a local literal responseReady (codex_executor_stream.go) that reads the response",
	"sendTerminalWebsocketRead invalidate":             "a parameter func(); every caller passes a local literal invalidate that drops the WebSocket connection",
	// Fields and values from outside the package.
	"ClaudeExecutor.upstreamModel upstreamModelNormalizer":                   "a field func(string) string: maps a model name, holds no request",
	"ClaudeExecutor.fetchClaudeOAuthProfile oauthProfileFetcher":             "a field: fetches the account's profile, holds no request",
	"ClaudeExecutor.refreshClaudeTokens oauthTokenRefresher":                 "a field (8.1.12) set only by tests, nil outside them: refreshes an OAuth token, holds no request",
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
	"writeCodexWebsocketRequest stop":                                        "the stop of a context.AfterFunc whose callback closes the request-owned socket; it holds no request",
}

// walkCallee is the identifier a call names (a function, a method, a qualified function, a variable), nil for a call
// of anything else (a function literal, a call's result, an element of a map or slice, a receive). An index is looked
// through only where it instantiates a generic function.
func walkCallee(info *gotypes.Info, call *ast.CallExpr) *ast.Ident {
	fun := ast.Unparen(call.Fun)
	var generic ast.Expr
	if index, ok := fun.(*ast.IndexExpr); ok {
		generic = index.X
	}
	if index, ok := fun.(*ast.IndexListExpr); ok {
		generic = index.X
	}
	if generic != nil {
		id, _ := ast.Unparen(generic).(*ast.Ident)
		if sel, ok := ast.Unparen(generic).(*ast.SelectorExpr); ok {
			id = sel.Sel
		}
		if id == nil {
			return nil
		}
		if _, isFunc := info.Uses[id].(*gotypes.Func); !isFunc {
			return nil // an element of a map or slice
		}
		fun = ast.Unparen(generic)
	}
	switch f := fun.(type) {
	case *ast.Ident:
		return f
	case *ast.SelectorExpr:
		return f.Sel
	}
	return nil
}
