package gate

import (
	"bytes"
	_ "embed"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"

	"go.yaml.in/yaml/v3"
)

const factsFile = ".gate.yml"

//go:embed golangci.yml
var sharedLint string

// facts is what a repo says about itself, in the .gate.yml beside its go.mod. No file is no facts.
type facts struct {
	// Backlog: the repo still holds findings of the shared list, so the list gates new findings only and golangci-lint's
	// default linters hold the whole tree. Without it the shared list holds the whole tree.
	Backlog bool `yaml:"backlog"`
	// Builds are the platforms to check beside the host's.
	Builds []platform `yaml:"builds"`
	// BuildTags are the tags golangci-lint reads the code with.
	BuildTags []string `yaml:"build-tags"`
	// Words are not misspellings here (another language's, a name).
	Words []string `yaml:"words"`
	// Exclusions are findings of the shared list that mean nothing here.
	Exclusions []exclusion `yaml:"exclusions"`
	// Ukubicheck are the analyzers' flags; absent, the repo has not adopted them.
	Ukubicheck []string `yaml:"ukubicheck"`
}

type platform struct {
	OS   string `yaml:"goos"`
	Arch string `yaml:"goarch"`
}

// exclusion is golangci-lint's own rule: findings that match every field are dropped.
type exclusion struct {
	Path       string   `yaml:"path,omitempty"`
	PathExcept string   `yaml:"path-except,omitempty"`
	Linters    []string `yaml:"linters,omitempty"`
	Text       string   `yaml:"text,omitempty"`
	Source     string   `yaml:"source,omitempty"`
}

func readFacts(dir string) (facts, error) {
	var f facts
	b, err := os.ReadFile(filepath.Join(dir, factsFile)) //nolint:gosec // G304: the repo's own file, in the directory the caller runs in
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return f, err
	}
	if err := decode(b, &f); err != nil {
		return f, fmt.Errorf("%s: %w", factsFile, err)
	}
	return f, nil
}

// decode reads b into v and refuses what would silently say nothing: a key v does not have, a key with no value.
func decode(b []byte, v any) error {
	var n yaml.Node
	if err := yaml.Unmarshal(b, &n); err != nil {
		return err
	}
	if line := null(&n); line > 0 {
		return fmt.Errorf("line %d: a key with no value", line)
	}
	d := yaml.NewDecoder(bytes.NewReader(b))
	d.KnownFields(true)
	if err := d.Decode(v); err != nil && !errors.Is(err, io.EOF) { // EOF: an empty file
		return err
	}
	return nil
}

// null is the line of the first null in n, 0 without one.
func null(n *yaml.Node) int {
	if n.Tag == "!!null" {
		return n.Line
	}
	for _, c := range n.Content {
		if line := null(c); line > 0 {
			return line
		}
	}
	return 0
}

// lintFile is golangci-lint's configuration, as far as a repo adds to it. The rest passes through.
type lintFile struct {
	Run struct {
		BuildTags []string       `yaml:"build-tags,omitempty"`
		Rest      map[string]any `yaml:",inline"`
	} `yaml:"run"`
	Linters struct {
		Settings struct {
			Misspell struct {
				IgnoreRules []string `yaml:"ignore-rules,omitempty"`
			} `yaml:"misspell,omitempty"`
			Rest map[string]any `yaml:",inline"`
		} `yaml:"settings"`
		Exclusions struct {
			Rules []exclusion `yaml:"rules"`
		} `yaml:"exclusions"`
		Rest map[string]any `yaml:",inline"`
	} `yaml:"linters"`
	Rest map[string]any `yaml:",inline"`
}

// lintConfig is the shared golangci-lint configuration with the repo's facts added.
func lintConfig(f facts) ([]byte, error) {
	var l lintFile
	if err := decode([]byte(sharedLint), &l); err != nil {
		return nil, fmt.Errorf("the shared list: %w", err)
	}
	l.Run.BuildTags = f.BuildTags
	l.Linters.Settings.Misspell.IgnoreRules = f.Words
	l.Linters.Exclusions.Rules = append(l.Linters.Exclusions.Rules, f.Exclusions...)
	return yaml.Marshal(l)
}
