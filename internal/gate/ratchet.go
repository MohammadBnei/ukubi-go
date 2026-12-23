package gate

import (
	"archive/tar"
	"context"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"go/types"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"

	"github.com/uudashr/gocognit"
)

// The ratchet: under a limit code is free to change; over it, a function or a package average may not grow, and a new function
// may not start there. Old giants are frozen, not failed, and may always shrink.
//
// A function is known by its directory and name (receiver included), so moving it between the files of a package keeps its
// history. Names that repeat in a directory (several init, build-tagged twins) take their highest values. Tests, testdata,
// vendored and generated code are left out.

// limits are a function's, in the order of size.
//
//ukubicheck:table the ratchet's limits, read only
var limits = [...]struct {
	what string
	max  int
}{{"cognitive complexity", 20}, {"cyclomatic complexity", 15}, {"statements", 50}}

// A package's average cognitive complexity is judged from minFuncs functions on (in a small package one edit swings it) and
// only when one change raises it by averageStep: it catches decay, not a branch.
const (
	maxAverage  = 8.0
	averageStep = 0.5
	minFuncs    = 10
)

// size is a function measured against limits.
type size [len(limits)]int

type function struct {
	size size
	at   string // file:line of the largest of its name
}

type pkg struct{ cognitive, funcs int }

func (p pkg) average() float64 { return float64(p.cognitive) / float64(max(p.funcs, 1)) }

// tree is the measured functions of a module. What it does not hold has size zero.
type tree struct {
	funcs map[string]function // by "dir name"
	pkgs  map[string]pkg      // by dir
}

// Ratchet compares the module in the working directory with itself at args[0], a commit.
func Ratchet(ctx context.Context, args []string) error {
	if len(args) != 1 {
		return errors.New("usage: ukubicheck ratchet <commit>")
	}
	before, err := committed(ctx, ".", args[0])
	if err != nil {
		return err
	}
	after, err := working(ctx, ".")
	if err != nil {
		return err
	}
	grown := compare(before, after)
	for _, g := range grown {
		fmt.Println(g)
	}
	if len(grown) > 0 {
		return errFindings
	}
	return nil
}

// compare is one line for each limit after breaks and before did not break as badly, sorted.
func compare(before, after tree) []string {
	var grown []string
	for key, a := range after.funcs {
		was := before.funcs[key].size
		for i, l := range limits {
			if a.size[i] > max(l.max, was[i]) {
				grown = append(grown, fmt.Sprintf("%s: %s: %s %d, was %d, limit %d", a.at, key, l.what, a.size[i], was[i], l.max))
			}
		}
	}
	for dir, a := range after.pkgs {
		is, was := a.average(), before.pkgs[dir].average()
		if a.funcs >= minFuncs && is > maxAverage && is >= was+averageStep {
			grown = append(grown, fmt.Sprintf("%s: average cognitive complexity %.2f, was %.2f, limit %.1f", dir, is, was, maxAverage))
		}
	}
	slices.Sort(grown)
	return grown
}

// committed measures the module in dir as it was at commit, where it may not exist yet.
func committed(ctx context.Context, dir, commit string) (tree, error) {
	t := newTree()
	if held, err := git(ctx, dir, "ls-tree", "--name-only", commit, "."); err != nil || held == "" {
		return t, err
	}
	archive, err := git(ctx, dir, "archive", "--format=tar", commit)
	if err != nil {
		return t, err
	}
	for r := tar.NewReader(strings.NewReader(archive)); ; {
		h, err := r.Next()
		if errors.Is(err, io.EOF) {
			return t, nil
		}
		if err != nil {
			return t, fmt.Errorf("the archive of %s: %w", commit, err)
		}
		if h.Typeflag != tar.TypeReg || !measured(h.Name) {
			continue
		}
		src, err := io.ReadAll(r)
		if err != nil {
			return t, fmt.Errorf("%s at %s: %w", h.Name, commit, err)
		}
		if err := t.add(h.Name, src); err != nil {
			return t, err
		}
	}
}

// working measures the module in dir as it is on disk, new files included and ignored ones not.
func working(ctx context.Context, dir string) (tree, error) {
	t := newTree()
	names, err := git(ctx, dir, "ls-files", "-z", "--cached", "--others", "--exclude-standard")
	if err != nil {
		return t, err
	}
	for name := range strings.SplitSeq(names, "\x00") {
		if !measured(name) {
			continue
		}
		src, err := os.ReadFile(filepath.Join(dir, name)) //nolint:gosec // G304: a file git lists in the module
		if errors.Is(err, fs.ErrNotExist) {
			continue // deleted, not committed yet
		}
		if err != nil {
			return t, err
		}
		if err := t.add(name, src); err != nil {
			return t, err
		}
	}
	return t, nil
}

func measured(name string) bool {
	dirs := strings.Split(path.Dir(name), "/")
	return strings.HasSuffix(name, ".go") && !strings.HasSuffix(name, "_test.go") &&
		!slices.Contains(dirs, "testdata") && !slices.Contains(dirs, "vendor")
}

func newTree() tree { return tree{funcs: map[string]function{}, pkgs: map[string]pkg{}} }

// add measures one file into t.
func (t tree) add(name string, src []byte) error {
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, name, src, parser.ParseComments|parser.SkipObjectResolution)
	if err != nil {
		return err
	}
	if ast.IsGenerated(file) {
		return nil
	}
	dir := path.Dir(name)
	for _, d := range file.Decls {
		f, ok := d.(*ast.FuncDecl)
		if !ok {
			continue
		}
		s := measure(f)
		p := t.pkgs[dir]
		t.pkgs[dir] = pkg{cognitive: p.cognitive + s[0], funcs: p.funcs + 1}
		key := dir + " " + funcName(f)
		old := t.funcs[key]
		at := old.at
		if at == "" || s[0] > old.size[0] {
			at = fmt.Sprintf("%s:%d", name, fset.Position(f.Pos()).Line)
		}
		for i := range s {
			s[i] = max(s[i], old.size[i])
		}
		t.funcs[key] = function{size: s, at: at}
	}
	return nil
}

func funcName(f *ast.FuncDecl) string {
	if f.Recv == nil {
		return f.Name.Name
	}
	return strings.TrimPrefix(types.ExprString(f.Recv.List[0].Type), "*") + "." + f.Name.Name
}

// measure is f's cognitive complexity, its cyclomatic complexity (1 plus each branch point, as gocyclo counts) and its
// statements: every one but a block, nested ones, case clauses and else-ifs included, which is a little above funlen's
// count. A function literal counts toward the function that holds it.
func measure(f *ast.FuncDecl) size {
	cyclomatic, statements := 1, 0
	ast.Inspect(f, func(n ast.Node) bool {
		if branches(n) {
			cyclomatic++
		}
		if _, block := n.(*ast.BlockStmt); !block {
			if _, ok := n.(ast.Stmt); ok {
				statements++
			}
		}
		return true
	})
	return size{gocognit.Complexity(f), cyclomatic, statements}
}

func branches(n ast.Node) bool {
	switch x := n.(type) {
	case *ast.IfStmt, *ast.ForStmt, *ast.RangeStmt:
		return true
	case *ast.CaseClause:
		return x.List != nil
	case *ast.CommClause:
		return x.Comm != nil
	case *ast.BinaryExpr:
		return x.Op == token.LAND || x.Op == token.LOR
	}
	return false
}
