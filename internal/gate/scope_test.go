package gate

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// repo is a throwaway git repository. main holds a Go module; change is a branch from it with one commit.
type repo struct {
	*testing.T
	dir string
}

func newRepo(t *testing.T) repo {
	t.Helper()
	for k, v := range map[string]string{
		"GIT_CONFIG_GLOBAL": os.DevNull, "GIT_CONFIG_SYSTEM": os.DevNull,
		"GIT_AUTHOR_NAME": "t", "GIT_AUTHOR_EMAIL": "t@t", "GIT_COMMITTER_NAME": "t", "GIT_COMMITTER_EMAIL": "t@t",
	} {
		t.Setenv(k, v)
	}
	r := repo{T: t, dir: t.TempDir()}
	r.git("init", "-q", "-b", "main")
	r.commit("go.mod", "module x\n")
	r.publish()
	r.git("checkout", "-q", "-b", "change")
	r.commit("a.go", "package x\n")
	return r
}

// publish makes main the forge's.
func (r repo) publish() { r.Helper(); r.git("update-ref", "refs/remotes/"+mainBranch, "main") }

func (r repo) git(args ...string) string {
	r.Helper()
	out, err := git(r.Context(), r.dir, args...)
	if err != nil {
		r.Fatal(err)
	}
	return strings.TrimSpace(out)
}

func (r repo) write(name, body string) {
	r.Helper()
	path := filepath.Join(r.dir, name)
	if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
		r.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		r.Fatal(err)
	}
}

func (r repo) commit(name, body string) string {
	r.Helper()
	r.write(name, body)
	r.git("add", "-A")
	r.git("commit", "-q", "-m", name)
	return r.git("rev-parse", "HEAD")
}

func TestScope(t *testing.T) {
	zeros, gone := strings.Repeat("0", 40), strings.Repeat("ab", 20)
	pushed := func(before string) func(repo) []string { return func(repo) []string { return []string{before, ""} } }
	onMain := func(bases ...string) func(repo) []string {
		return func(r repo) []string { r.git("checkout", "-q", "main"); return bases }
	}
	mainMovesOn := func(file, body string) func(repo) []string {
		return func(r repo) []string {
			r.git("checkout", "-q", "main")
			tip := r.commit(file, body)
			r.publish()
			r.git("checkout", "-q", "change")
			return []string{tip}
		}
	}
	const bumped = "module x\n\ngo 1.27\n"
	for _, c := range []struct {
		name    string
		arrange func(repo) []string // prepares the repo, returns the bases the gate is given
		based   bool                // the scope starts at the fork point, main's first commit; else it is the zero scope
		deps    bool
	}{
		{"a pull request", func(r repo) []string { return []string{r.git("rev-parse", "main")} }, true, false},
		{"the base moved on", mainMovesOn("b.go", "package x\n"), true, false},
		{"main bumped go.mod", mainMovesOn("go.mod", bumped), true, false},
		{"the change bumped go.mod", func(r repo) []string { r.commit("go.mod", bumped); return []string{"main"} }, true, true},
		{"go.mod edited, not committed", func(r repo) []string { r.write("go.mod", bumped); return []string{"main"} }, true, true},
		{"another module's go.mod", func(r repo) []string { r.commit("tools/go.mod", "module y\n"); return []string{"main"} }, true, false},
		{"a new branch pushes from zeros", pushed(zeros), true, false},
		{"a branch force-pushed from a commit nobody has", pushed(gone), true, false},
		{"a branch dispatched by hand", func(repo) []string { return []string{""} }, true, false},
		{"main force-pushed from a commit nobody has", onMain(gone, ""), false, false},
		{"the nightly on main", onMain(""), false, false},
		{"a laptop on main", onMain(mainBranch), true, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := newRepo(t)
			fork := r.git("rev-parse", "main")
			got, err := scopeFrom(t.Context(), r.dir, c.arrange(r))
			want := scope{deps: c.deps}
			if c.based {
				want.base = fork
			}
			if err != nil || got != want {
				t.Errorf("got %+v, %v, want %+v", got, err, want)
			}
		})
	}
}

// What must stop the gate: taken for "nothing to compare with", it would check less and still be green.
func TestScopeRefuses(t *testing.T) {
	r := newRepo(t)
	shallow := t.TempDir()
	r.git("clone", "-q", "--depth=1", "file://"+r.dir, shallow)
	mainless := newRepo(t)
	mainless.git("update-ref", "-d", "refs/remotes/"+mainBranch)
	for _, c := range []struct{ name, dir, base, says string }{
		{"a mistyped ref", r.dir, "no-such-branch", "no-such-branch"},
		{"a pull request whose base is gone", r.dir, strings.Repeat("ab", 20), "abab"},
		{"a depth-1 clone", shallow, r.git("rev-parse", "main"), "fetch-depth: 0"},
		{"a depth-1 clone's nightly", shallow, "", "fetch-depth: 0"},
		{"no main to fall back to", mainless.dir, "", mainBranch},
	} {
		if s, err := scopeFrom(t.Context(), c.dir, []string{c.base}); err == nil || !strings.Contains(err.Error(), c.says) {
			t.Errorf("%s: got %+v, %v, want an error that says %q", c.name, s, err, c.says)
		}
	}
}

func TestEventBases(t *testing.T) {
	for _, c := range []struct {
		name, payload string
		want          []string
	}{
		{"a pull request", `{"pull_request":{"base":{"ref":"main","sha":"aaa"},"head":{"sha":"bbb"}}}`, []string{"aaa"}},
		{"a push to a pull request, GitHub", `{"before":"ccc","pull_request":{"base":{"sha":"aaa"}}}`, []string{"aaa"}},
		{"a push", `{"before":"ccc","after":"ddd"}`, []string{"ccc", ""}},
		{"a schedule", `{"action":"schedule"}`, []string{""}},
		{"a dispatch", `{"inputs":null}`, []string{""}},
	} {
		if got, err := eventBases([]byte(c.payload)); err != nil || !slices.Equal(got, c.want) {
			t.Errorf("%s: got %q, %v, want %q", c.name, got, err, c.want)
		}
	}
	if _, err := eventBases(nil); err == nil {
		t.Error("an empty payload file is no event: want an error")
	}
}
