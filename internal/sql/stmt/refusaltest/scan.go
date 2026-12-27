// Package refusaltest finds every message with which the code of s4ql refuses a statement, by reading the
// code. It is for tests only.
package refusaltest

import (
	"bytes"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"go/ast"
	"go/constant"
	"go/importer"
	"go/parser"
	"go/token"
	"go/types"
	"io"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
)

// Hole stands in a message of [Scan] for a part that the code computes, such as the name of a column.
const Hole = "…"

// Message of a refusal.
type Message struct {
	// Text without "s4ql: not supported: " and the offset, with a [Hole] for each part that is computed.
	Text string
	// At is where the code makes the error, as file:line.
	At string
}

// Scan gives the messages of the refusals that the packages with the import paths can give, sorted by their
// text, each once. It follows the text of each error back through constants, variables, fields, concatenations,
// calls of fmt.Sprintf, and calls of functions of these packages, to every text that it can be. A text can be one that
// no statement leads to, but none that a statement leads to is left out. dir is a directory of the module.
func Scan(dir string, paths ...string) ([]Message, error) {
	s := &scanner{
		fset: token.NewFileSet(), info: &types.Info{
			Types: map[ast.Expr]types.TypeAndValue{}, Defs: map[*ast.Ident]types.Object{}, Uses: map[*ast.Ident]types.Object{},
			Selections: map[*ast.SelectorExpr]*types.Selection{},
		},
		values: map[types.Object][]ast.Expr{}, results: map[types.Object][]result{}, literals: map[*ast.FuncLit]types.Object{}, made: map[types.Object][]string{}, busy: map[types.Object]bool{},
	}
	if err := s.load(dir, paths); err != nil {
		return nil, err
	}
	for _, f := range s.files {
		s.collect(f)
	}
	for _, c := range s.calls {
		for _, params := range s.functions(c.of, nil) {
			s.arguments(params, c.args)
		}
	}
	seen := map[string]string{}
	for _, f := range s.files {
		ast.Inspect(f, func(n ast.Node) bool {
			for _, text := range s.sink(n) {
				at := s.fset.Position(n.Pos())
				if _, ok := seen[text]; !ok {
					seen[text] = fmt.Sprintf("%v:%v", filepath.Base(at.Filename), at.Line)
				}
			}
			return s.err == nil
		})
	}
	if s.err != nil {
		return nil, s.err
	}
	var messages []Message
	for _, text := range slices.Sorted(maps.Keys(seen)) {
		messages = append(messages, Message{Text: text, At: seen[text]})
	}
	return messages, nil
}

// most messages that one place in the code can give: far more than any does.
const most = 10_000

type scanner struct {
	fset  *token.FileSet
	info  *types.Info
	files []*ast.File
	// values are the expressions that the code gives to a variable, a parameter, or a field.
	values map[types.Object][]ast.Expr
	// calls of the functions that variables and parameters hold.
	calls []call
	// results of the return statements of a function, by the place of the result.
	results map[types.Object][]result
	// literals are the objects that stand for function literals.
	literals map[*ast.FuncLit]types.Object
	// made holds the texts of an object that are known, and busy the objects that are being followed.
	made map[types.Object][]string
	busy map[types.Object]bool
	// declared are the variables without a value where they are declared.
	declared map[types.Object]bool
	err      error
}

// call of the function that the variable or the parameter of holds.
type call struct {
	of   types.Object
	args []ast.Expr
}

type result struct {
	place int
	x     ast.Expr
}

// load the packages with the paths, and check their types against the compiled packages that they import.
func (s *scanner) load(dir string, paths []string) error {
	cmd := exec.Command("go", append([]string{"list", "-export", "-deps", "-json=ImportPath,Dir,Export,GoFiles,CgoFiles"}, paths...)...)
	cmd.Dir = dir
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		return fmt.Errorf("go list: %w: %v", err, stderr.String())
	}
	type listed struct {
		ImportPath, Dir, Export string
		GoFiles, CgoFiles       []string
	}
	packages := map[string]listed{}
	d := jsontext.NewDecoder(bytes.NewReader(out))
	for {
		var p listed
		if err := json.UnmarshalDecode(d, &p); errors.Is(err, io.EOF) {
			break
		} else if err != nil {
			return err
		}
		packages[p.ImportPath] = p
	}
	compiled := importer.ForCompiler(s.fset, "gc", func(path string) (io.ReadCloser, error) {
		return os.Open(packages[path].Export)
	})
	// The packages of paths, in the order of their imports, so that an object of one is the same object in another.
	checked := map[string]*types.Package{}
	from := importerFunc(func(path string) (*types.Package, error) {
		if p, ok := checked[path]; ok {
			return p, nil
		}
		return compiled.Import(path)
	})
	for _, path := range paths {
		p := packages[path]
		if len(p.CgoFiles) > 0 {
			return fmt.Errorf("the package %v has files with cgo", path)
		}
		var files []*ast.File
		for _, name := range p.GoFiles {
			f, err := parser.ParseFile(s.fset, filepath.Join(p.Dir, name), nil, parser.SkipObjectResolution)
			if err != nil {
				return err
			}
			files = append(files, f)
		}
		config := types.Config{Importer: from}
		if checked[path], err = config.Check(path, s.fset, files, s.info); err != nil {
			return err
		}
		s.files = append(s.files, files...)
	}
	return nil
}

type importerFunc func(path string) (*types.Package, error)

func (f importerFunc) Import(path string) (*types.Package, error) { return f(path) }

// object that the identifier or the selector x names, or nil.
func (s *scanner) object(x ast.Expr) types.Object {
	switch x := ast.Unparen(x).(type) {
	case *ast.Ident:
		if o := s.info.Defs[x]; o != nil {
			return o
		}
		return s.info.Uses[x]
	case *ast.SelectorExpr:
		return s.info.Uses[x.Sel]
	case *ast.IndexExpr:
		return s.object(x.X)
	case *ast.StarExpr:
		return s.object(x.X)
	}
	return nil
}

// collect what the code of f gives to each object, and what each function returns.
func (s *scanner) collect(f *ast.File) {
	give := func(to types.Object, x ast.Expr) {
		if to != nil && x != nil {
			s.values[to] = append(s.values[to], x)
		}
	}
	assign := func(to []ast.Expr, from []ast.Expr) {
		for i, x := range to {
			if len(from) == len(to) {
				give(s.object(x), from[i])
			} else if len(from) == 1 {
				give(s.object(x), &placed{Expr: from[0], place: i})
			}
		}
	}
	var in []types.Object
	var signatures []*types.Signature
	var walk func(n ast.Node)
	walk = func(n ast.Node) {
		ast.Inspect(n, func(n ast.Node) bool {
			switch n := n.(type) {
			case *ast.FuncDecl:
				if n.Body == nil {
					return false
				}
				o := s.info.Defs[n.Name]
				in, signatures = append(in, o), append(signatures, o.Type().(*types.Signature))
				walk(n.Body)
				in, signatures = in[:len(in)-1], signatures[:len(signatures)-1]
				return false
			case *ast.FuncLit:
				// The results of a function literal are those of its own object, which its type stands for.
				o := types.NewVar(n.Pos(), nil, "func", nil)
				s.results[o] = nil
				s.literals[n] = o
				in, signatures = append(in, o), append(signatures, s.info.TypeOf(n).(*types.Signature))
				walk(n.Body)
				in, signatures = in[:len(in)-1], signatures[:len(signatures)-1]
				return false
			case *ast.ReturnStmt:
				of := in[len(in)-1]
				if len(n.Results) == 0 {
					named := signatures[len(signatures)-1].Results()
					for i := range named.Len() {
						s.results[of] = append(s.results[of], result{i, &named_{Expr: &ast.BadExpr{From: n.Pos()}, of: named.At(i)}})
					}
				}
				for i, x := range n.Results {
					if signatures[len(signatures)-1].Results().Len() > len(n.Results) {
						for j := range signatures[len(signatures)-1].Results().Len() {
							s.results[of] = append(s.results[of], result{j, &placed{Expr: x, place: j}})
						}
						break
					}
					s.results[of] = append(s.results[of], result{i, x})
				}
			case *ast.AssignStmt:
				if n.Tok == token.ADD_ASSIGN {
					// What is added can follow any text that the variable has, and is added once here.
					o := s.object(n.Lhs[0])
					give(o, &added{Expr: n.Rhs[0], to: o})
					return true
				}
				assign(n.Lhs, n.Rhs)
			case *ast.ValueSpec:
				var to []ast.Expr
				for _, name := range n.Names {
					to = append(to, name)
				}
				assign(to, n.Values)
			case *ast.RangeStmt:
				if n.Value != nil {
					give(s.object(n.Value), &element{Expr: n.X})
				}
			case *ast.CompositeLit:
				s.literal(n, give)
			case *ast.CallExpr:
				signature, ok := s.info.TypeOf(n.Fun).(*types.Signature)
				if !ok {
					return true
				}
				callee := s.object(n.Fun)
				if callee == nil || callee.Pkg() == nil {
					return true
				}
				if f, ok := callee.(*types.Func); ok {
					signature = f.Signature()
				} else {
					s.calls = append(s.calls, call{of: callee, args: n.Args})
				}
				s.arguments(signature.Params(), n.Args)
			}
			return true
		})
	}
	walk(f)
}

// arguments gives the args of a call to the parameters params.
func (s *scanner) arguments(params *types.Tuple, args []ast.Expr) {
	for i, a := range args {
		if at := min(i, params.Len()-1); at >= 0 && !slices.Contains(s.values[params.At(at)], a) {
			s.values[params.At(at)] = append(s.values[params.At(at)], a)
		}
	}
}

// functions gives the parameters of each function that the variable or the parameter o can hold, but for what the
// objects in seen hold.
func (s *scanner) functions(o types.Object, seen []types.Object) []*types.Tuple {
	if o == nil || slices.Contains(seen, o) {
		return nil
	}
	if f, ok := o.(*types.Func); ok {
		return []*types.Tuple{f.Signature().Params()}
	}
	var all []*types.Tuple
	for _, x := range s.values[o] {
		if l, ok := ast.Unparen(x).(*ast.FuncLit); ok {
			all = append(all, s.info.TypeOf(l).(*types.Signature).Params())
			continue
		}
		all = append(all, s.functions(s.object(x), append(seen, o))...)
	}
	return all
}

func (s *scanner) literal(n *ast.CompositeLit, give func(types.Object, ast.Expr)) {
	t := s.info.TypeOf(n)
	if p, ok := t.Underlying().(*types.Pointer); ok {
		t = p.Elem()
	}
	structure, ok := t.Underlying().(*types.Struct)
	if !ok {
		return
	}
	for i, e := range n.Elts {
		if kv, ok := e.(*ast.KeyValueExpr); ok {
			give(s.info.Uses[kv.Key.(*ast.Ident)], kv.Value)
			continue
		}
		give(structure.Field(i), e)
	}
}

// placed is one result of a call of several, or the text of a type assertion or a map index of two.
type placed struct {
	ast.Expr
	place int
}

// added is a text that is added to those of an object.
type added struct {
	ast.Expr
	to types.Object
}

// element of a slice, an array, or a map that is ranged over.
type element struct{ ast.Expr }

// named_ is a named result.
type named_ struct {
	ast.Expr
	of types.Object
}

// sink gives the messages of the refusal that n makes, if it makes one.
func (s *scanner) sink(n ast.Node) []string {
	switch n := n.(type) {
	case *ast.CompositeLit:
		t := s.info.TypeOf(n)
		if t == nil {
			return nil
		}
		if p, ok := t.Underlying().(*types.Pointer); ok {
			t = p.Elem()
		}
		named, ok := t.(*types.Named)
		if !ok {
			return nil
		}
		field, prefix := "", ""
		switch named.Obj().Name() {
		case "NotSupportedError":
			field = "What"
		case "failure":
			field, prefix = "message", "s4ql: not supported: "
		default:
			return nil
		}
		for _, e := range n.Elts {
			if kv := e.(*ast.KeyValueExpr); kv.Key.(*ast.Ident).Name == field {
				var texts []string
				for _, t := range s.texts(kv.Value) {
					if t, ok := strings.CutPrefix(t, prefix); ok {
						texts = append(texts, t)
					}
				}
				return texts
			}
		}
	case *ast.AssignStmt:
		if s.isWhat(n.Lhs[0]) {
			return s.texts(n.Rhs[0])
		}
	case *ast.CallExpr:
		f, ok := s.object(n.Fun).(*types.Func)
		if !ok || f.FullName() != "fmt.Errorf" || len(n.Args) < 2 {
			return nil
		}
		if o := s.object(n.Args[1]); o == nil || o.Name() != "ErrNotSupported" {
			return nil
		}
		var texts []string
		for _, t := range s.format(n) {
			texts = append(texts, strings.TrimPrefix(t, Hole+": "))
		}
		return texts
	}
	return nil
}

// isWhat reports whether x is the field What of a refusal.
func (s *scanner) isWhat(x ast.Expr) bool {
	f, ok := x.(*ast.SelectorExpr)
	return ok && f.Sel.Name == "What" && strings.HasSuffix(s.info.TypeOf(f.X).String(), "stmt.NotSupportedError")
}

// all of the texts of lists, each once.
func (s *scanner) all(lists ...[]string) []string {
	var texts []string
	for _, l := range lists {
		texts = append(texts, l...)
	}
	slices.Sort(texts)
	texts = slices.Compact(texts)
	if len(texts) > most && s.err == nil {
		s.err = fmt.Errorf("a text that can be more than %v messages, such as %q", most, texts[len(texts)/2])
	}
	return texts
}

// texts that the expression x can be.
func (s *scanner) texts(x ast.Expr) []string {
	if s.err != nil {
		return nil
	}
	switch x := x.(type) {
	case *placed:
		if call, ok := ast.Unparen(x.Expr).(*ast.CallExpr); ok {
			return s.call(call, x.place)
		}
		if x.place > 0 {
			return []string{Hole}
		}
		return s.texts(x.Expr)
	case *added:
		return s.join(s.of(x.to), s.texts(x.Expr))
	case *element:
		return s.elements(x.Expr)
	case *named_:
		return s.of(x.of)
	}
	if tv, ok := s.info.Types[x]; ok && tv.Value != nil {
		if tv.Value.Kind() == constant.String {
			return []string{constant.StringVal(tv.Value)}
		}
		return []string{tv.Value.ExactString()}
	}
	if t := s.info.TypeOf(x); t != nil {
		if b, ok := t.Underlying().(*types.Basic); ok && b.Info()&types.IsString == 0 {
			return []string{Hole}
		}
	}
	switch x := x.(type) {
	case *ast.ParenExpr:
		return s.texts(x.X)
	case *ast.BinaryExpr:
		return s.join(s.texts(x.X), s.texts(x.Y))
	case *ast.Ident, *ast.SelectorExpr:
		o := s.object(x)
		if o == nil || s.isWhat(x) {
			// What of an error is a message of its own already.
			return []string{Hole}
		}
		return s.of(o)
	case *ast.CallExpr:
		return s.call(x, 0)
	case *ast.IndexExpr:
		return s.elements(x.X)
	}
	return []string{Hole}
}

// elements that the list or the map x can have.
func (s *scanner) elements(x ast.Expr) []string {
	literals := []ast.Expr{x}
	if o := s.object(x); o != nil {
		literals = s.values[o]
	}
	var texts [][]string
	for _, l := range literals {
		c, ok := ast.Unparen(l).(*ast.CompositeLit)
		if !ok {
			return []string{Hole}
		}
		for _, e := range c.Elts {
			if kv, ok := e.(*ast.KeyValueExpr); ok {
				e = kv.Value
			}
			texts = append(texts, s.texts(e))
		}
	}
	return s.all(texts...)
}

// join every text of a with every one of b.
func (s *scanner) join(a, b []string) []string {
	var texts []string
	for _, x := range a {
		for _, y := range b {
			texts = append(texts, x+y)
		}
	}
	return s.all(texts)
}

// of the object o: the texts that the code gives it.
func (s *scanner) of(o types.Object) []string {
	if texts, ok := s.made[o]; ok {
		return texts
	}
	if s.busy[o] {
		return nil
	}
	v, ok := o.(*types.Var)
	if !ok || len(s.values[o]) == 0 {
		return []string{Hole}
	}
	if b, ok := v.Type().Underlying().(*types.Basic); !ok || b.Info()&types.IsString == 0 {
		return []string{Hole}
	}
	s.busy[o] = true
	var texts [][]string
	for _, x := range s.values[o] {
		if _, ok := x.(*added); !ok {
			texts = append(texts, s.texts(x))
		}
	}
	if !v.IsField() {
		texts = append(texts, s.zero(o))
	}
	base := s.all(texts...)
	for _, x := range s.values[o] {
		if a, ok := x.(*added); ok {
			base = s.all(base, s.join(base, s.texts(a.Expr)))
		}
	}
	s.busy[o] = false
	s.made[o] = base
	return base
}

// zero gives the empty text for a variable that is declared without a value.
func (s *scanner) zero(o types.Object) []string {
	if s.declared == nil {
		s.declared = map[types.Object]bool{}
		for _, f := range s.files {
			ast.Inspect(f, func(n ast.Node) bool {
				if v, ok := n.(*ast.ValueSpec); ok && v.Values == nil {
					for _, name := range v.Names {
						s.declared[s.info.Defs[name]] = true
					}
				}
				return true
			})
		}
	}
	if s.declared[o] {
		return []string{""}
	}
	return nil
}

// call gives the texts of the result at the place of the call.
func (s *scanner) call(x *ast.CallExpr, place int) []string {
	if tv := s.info.Types[x.Fun]; tv.IsType() {
		return s.texts(x.Args[0])
	}
	o := s.object(x.Fun)
	if o == nil {
		return []string{Hole}
	}
	if f, ok := o.(*types.Func); ok {
		if f.Name() == "Error" {
			// The message of another error, which is a refusal of its own where it is made.
			return []string{Hole}
		}
		switch f.FullName() {
		case "fmt.Sprintf":
			return s.format(x)
		case "fmt.Sprint":
			texts := []string{""}
			for _, a := range x.Args {
				texts = s.join(texts, s.texts(a))
			}
			return texts
		}
	}
	results, ok := s.results[o]
	// A variable holds any of the functions that the code gives it.
	for _, v := range s.values[o] {
		if l, is := v.(*ast.FuncLit); is {
			results, ok = append(results, s.results[s.literals[l]]...), true
		}
	}
	if !ok || s.busy[o] {
		return []string{Hole}
	}
	s.busy[o] = true
	defer delete(s.busy, o)
	var texts [][]string
	for _, r := range results {
		if r.place == place {
			texts = append(texts, s.texts(r.x))
		}
	}
	return s.all(texts...)
}

// printed gives the texts of x as the package fmt prints it: those of its method String, if it has one.
func (s *scanner) printed(x ast.Expr) []string {
	t := s.info.TypeOf(x)
	if t == nil {
		return []string{Hole}
	}
	o, _, _ := types.LookupFieldOrMethod(t, true, nil, "String")
	results, ok := s.results[o]
	if o == nil || !ok || s.busy[o] {
		return s.texts(x)
	}
	s.busy[o] = true
	defer delete(s.busy, o)
	var texts [][]string
	for _, r := range results {
		texts = append(texts, s.texts(r.x))
	}
	return s.all(texts...)
}

// format gives the texts of a call of fmt.Sprintf or fmt.Errorf with a constant format.
func (s *scanner) format(x *ast.CallExpr) []string {
	var texts []string
	for _, format := range s.texts(x.Args[0]) {
		made := []string{""}
		rest, next := format, 1
		for {
			before, after, ok := strings.Cut(rest, "%")
			made = s.join(made, []string{before})
			if !ok {
				break
			}
			if after[0] == '%' {
				made, rest = s.join(made, []string{"%"}), after[1:]
				continue
			}
			at := next
			if after[0] == '[' {
				n, tail, _ := strings.Cut(after[1:], "]")
				_, _ = fmt.Sscan(n, &at)
				after = tail
			}
			next = at + 1
			i := strings.IndexFunc(after, func(r rune) bool { return r >= 'a' && r <= 'z' })
			if i < 0 {
				made = s.join(made, []string{"%" + after})
				break
			}
			verb := after[i]
			rest = after[i+1:]
			if at >= len(x.Args) || verb == 'q' {
				made = s.join(made, []string{Hole})
				continue
			}
			part := s.printed(x.Args[at])
			if len(made)*len(part) > most {
				part = []string{Hole}
			}
			made = s.join(made, part)
		}
		texts = append(texts, made...)
	}
	return s.all(texts)
}
