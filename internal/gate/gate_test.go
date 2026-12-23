package gate

import (
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"go.yaml.in/yaml/v3"
)

func TestPlan(t *testing.T) {
	pr, bump, nightly := scope{base: "abc"}, scope{base: "abc", deps: true}, scope{}
	const (
		whole   = "the shared list, whole tree"
		fresh   = "the shared list, new findings"
		floor   = "the default linters, whole tree"
		ratchet = "the ratchet"
	)
	const js = "GOOS=js GOARCH=wasm"
	builds := []platform{{"js", "wasm"}}
	for _, c := range []struct {
		name  string
		facts facts
		scope scope
		want  []string
	}{
		{"a clean repo", facts{}, pr, []string{whole, ratchet}},
		{"a clean repo's nightly", facts{}, nightly, []string{whole}},
		{"a backlog", facts{Backlog: true}, pr, []string{fresh, ratchet}},
		{"a backlog and new dependencies", facts{Backlog: true}, bump, []string{fresh, floor, ratchet}},
		{"a backlog's nightly", facts{Backlog: true}, nightly, []string{floor}},
		{"another platform", facts{Builds: builds}, pr, []string{whole, whole + " " + js, ratchet}},
		{"ukubicheck, no flags", facts{Ukubicheck: []string{}}, nightly, []string{whole, "ukubicheck"}},
	} {
		var got []string
		for _, k := range plan(c.facts, c.scope, tools{tmp: "tmp", self: "self", lint: "lint"}) {
			got = append(got, k.name)
		}
		if !slices.Equal(got, c.want) {
			t.Errorf("%s: got %q, want %q", c.name, got, c.want)
		}
	}
	checks := plan(facts{Backlog: true, Builds: builds, Ukubicheck: []string{"-errkeys=false"}}, pr, tools{tmp: "tmp", self: "self", lint: "lint"})
	for i, want := range []string{
		"lint run --config=tmp/golangci.yml --allow-parallel-runners --new-from-rev=abc ./...",
		"go vet -vettool=self -errkeys=false ./...",
	} {
		if got := strings.Join(checks[i].argv, " "); got != want {
			t.Errorf("got %q, want %q", got, want)
		}
	}
	if got := checks[2].env; !slices.Equal(got, []string{"GOOS=js", "GOARCH=wasm"}) {
		t.Errorf("the other platform runs with %q", got)
	}
}

func TestReadFacts(t *testing.T) {
	dir := t.TempDir()
	if f, err := readFacts(dir); err != nil || f.Backlog || f.Ukubicheck != nil {
		t.Errorf("no file: got %+v, %v, want no facts", f, err)
	}
	for _, c := range []struct {
		body string
		ok   bool
	}{
		{"", true},
		{"# nothing to say\n", true},
		{"backlog: true\nukubicheck: []\n", true},
		{"builds: [{goos: js, goarch: wasm}]\nexclusions: [{path: main.go, linters: [unused]}]\n", true},
		// each of these would check less and say nothing
		{"build-tag: [integration]\n", false},
		{"builds: [{gosO: js}]\n", false},
		{"exclusions: [{paths: main.go, linters: [gosec], text: G304}]\n", false},
		{"ukubicheck:\n", false},
		{"backlog: true\nukubicheck: # - -nilwrap\n", false},
		{"build-tags: [integration, ]\nwords: [~]\n", false},
	} {
		if err := os.WriteFile(filepath.Join(dir, factsFile), []byte(c.body), 0o600); err != nil {
			t.Fatal(err)
		}
		if f, err := readFacts(dir); (err == nil) != c.ok {
			t.Errorf("%q: got %+v, %v, want ok %v", c.body, f, err, c.ok)
		}
	}
}

func TestLintConfig(t *testing.T) {
	read := func(f facts) (m map[string]any, text string) {
		b, err := lintConfig(f)
		if err != nil {
			t.Fatal(err)
		}
		if err := yaml.Unmarshal(b, &m); err != nil {
			t.Fatal(err)
		}
		return m, string(b)
	}
	var shared map[string]any
	if err := yaml.Unmarshal([]byte(sharedLint), &shared); err != nil {
		t.Fatal(err)
	}
	// Written back with no facts, the shared list is itself: every key the types do not name passes through.
	got, text := read(facts{})
	dropEmpty(got)
	if !reflect.DeepEqual(got, shared) {
		t.Errorf("with no facts the shared list changed:\n%s", text)
	}
	_, text = read(facts{BuildTags: []string{"integration"}, Words: []string{"xyz"}, Exclusions: []exclusion{{Path: "main.go", Linters: []string{"unused"}}}})
	for _, want := range []string{"- integration", "- xyz", "path: main.go", `path: _test\.go`, "- errcheck"} {
		if !strings.Contains(text, want) {
			t.Errorf("no %q in\n%s", want, text)
		}
	}
}

// dropEmpty removes the maps that hold nothing: to golangci-lint they are absent.
func dropEmpty(m map[string]any) {
	for k, v := range m {
		if sub, ok := v.(map[string]any); ok {
			if dropEmpty(sub); len(sub) == 0 {
				delete(m, k)
			}
		}
	}
}
