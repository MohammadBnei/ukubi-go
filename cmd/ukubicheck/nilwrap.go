package main

import (
	"go/ast"
	"go/constant"
	"go/token"
	"go/types"
	"regexp"
	"slices"
	"strings"

	"golang.org/x/tools/go/analysis"
)

// nilWrap: `if err != nil || h == "" { return fmt.Errorf("…: %w", err) }` prints %!w(<nil>) and wraps nothing when only
// the other half is true (ukubi-game c7486334: a missing branch had no reason). It has no exception to write in the code,
// so it reports only what is certain: it reads the branch's statements up to the first that can change the answer (a nested
// condition or loop, an assignment to the variable) and passes a variable that every operand asks about. It misses the
// cases of a switch, an operand such as (err != nil && b), and a bare `return err`.
func nilWrap() *analysis.Analyzer {
	return &analysis.Analyzer{
		Name: "nilwrap",
		Doc:  "an error that can be nil under its condition is not wrapped with %w",
		Run: func(pass *analysis.Pass) (any, error) {
			for _, f := range pass.Files {
				ast.Inspect(f, func(n ast.Node) bool {
					if branch, ok := n.(*ast.IfStmt); ok {
						for _, v := range maybeNil(pass.TypesInfo, branch.Cond) {
							reportWraps(pass, branch.Body, v)
						}
					}
					return true
				})
			}
			return nil, nil
		},
	}
}

// maybeNil are the variables cond, an ||, compares with nil in one operand and leaves out of another.
func maybeNil(info *types.Info, cond ast.Expr) []types.Object {
	operands := alternatives(cond)
	var vars []types.Object
	for _, o := range operands {
		v := notNil(info, o)
		if v != nil && slices.ContainsFunc(operands, func(other ast.Expr) bool { return !mentions(info, other, v) }) {
			vars = append(vars, v)
		}
	}
	return vars
}

// alternatives are the operands of a chain of ||, or e alone.
func alternatives(e ast.Expr) []ast.Expr {
	e = ast.Unparen(e)
	if b, ok := e.(*ast.BinaryExpr); ok && b.Op == token.LOR {
		return append(alternatives(b.X), alternatives(b.Y)...)
	}
	return []ast.Expr{e}
}

// notNil is v when e is `v != nil`.
func notNil(info *types.Info, e ast.Expr) types.Object {
	b, ok := e.(*ast.BinaryExpr)
	if !ok || b.Op != token.NEQ || !info.Types[b.Y].IsNil() {
		return nil
	}
	return variable(info, b.X)
}

func variable(info *types.Info, e ast.Expr) types.Object {
	if id, ok := ast.Unparen(e).(*ast.Ident); ok {
		return info.Uses[id]
	}
	return nil
}

func mentions(info *types.Info, n ast.Node, v types.Object) bool {
	found := false
	ast.Inspect(n, func(n ast.Node) bool {
		id, ok := n.(*ast.Ident)
		found = found || ok && info.Uses[id] == v
		return !found
	})
	return found
}

// reportWraps reports each fmt.Errorf in body that wraps v while nothing before it can have settled whether v is nil.
func reportWraps(pass *analysis.Pass, body *ast.BlockStmt, v types.Object) {
	for _, s := range body.List {
		switch s.(type) {
		case *ast.ExprStmt, *ast.AssignStmt, *ast.ReturnStmt, *ast.DeclStmt, *ast.SendStmt:
		default:
			return
		}
		ast.Inspect(s, func(n ast.Node) bool {
			if c, ok := n.(*ast.CallExpr); ok && wrapped(pass.TypesInfo, c) == v {
				pass.Reportf(c.Pos(), "%s can be nil here (the condition is an ||), and %%w of nil says nothing: give that case its own error", v.Name())
			}
			_, later := n.(*ast.FuncLit)
			return !later
		})
		if a, ok := s.(*ast.AssignStmt); ok && slices.ContainsFunc(a.Lhs, func(e ast.Expr) bool { return variable(pass.TypesInfo, e) == v }) {
			return
		}
	}
}

// verb is one verb of a format, its flags, width and precision included.
var verb = regexp.MustCompile(`%([^a-zA-Z%]*)([a-zA-Z%])`)

// wrapped is the variable c, a fmt.Errorf, gives to its first %w, or nil. A format that counts its arguments another way
// (%[1]w, %*d) is not read.
func wrapped(info *types.Info, c *ast.CallExpr) types.Object {
	fn := funcOf(info, c)
	if fn == nil || fullName(fn) != "fmt.Errorf" || info.Types[c.Args[0]].Value == nil {
		return nil
	}
	arg := 1
	for _, m := range verb.FindAllStringSubmatch(constant.StringVal(info.Types[c.Args[0]].Value), -1) {
		switch {
		case strings.ContainsAny(m[1], "[*") || arg >= len(c.Args):
			return nil
		case m[2] == "w":
			return variable(info, c.Args[arg])
		case m[2] != "%":
			arg++
		}
	}
	return nil
}
