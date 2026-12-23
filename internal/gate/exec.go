package gate

import (
	"bytes"
	"context"
	"fmt"
	"go/version"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
)

// golangciVersion is the golangci-lint every repo is gated with. ukubi-ci's runner image bakes the same one so that a job
// does not build it; another version there is slow, never wrong.
const golangciVersion = "2.16.0"

// git is the output of a git command run in dir.
func git(ctx context.Context, dir string, args ...string) (string, error) {
	c := exec.CommandContext(ctx, "git", args...) //nolint:gosec // G204: git, with this package's own arguments
	c.Dir = dir
	var stderr bytes.Buffer
	c.Stderr = &stderr
	out, err := c.Output()
	if err != nil {
		return "", fmt.Errorf("git %s: %w: %s", strings.Join(args, " "), err, bytes.TrimSpace(stderr.Bytes()))
	}
	return string(out), nil
}

// basesFrom are where the change can start: the base the caller names, else what the forge's event says, else main.
func basesFrom(args []string) ([]string, error) {
	if len(args) > 0 {
		return args[:1], nil
	}
	event := os.Getenv("GITHUB_EVENT_PATH") // Forgejo Actions sets it too
	if event == "" {
		return []string{mainBranch}, nil
	}
	payload, err := os.ReadFile(event) //nolint:gosec // G304: the runner's own file
	if err != nil {
		return nil, err
	}
	return eventBases(payload)
}

// prepare finds the tools and writes golangci-lint's configuration. The caller removes tmp, on an error too.
func prepare(ctx context.Context, f facts) (t tools, err error) {
	config, err := lintConfig(f)
	if err != nil {
		return t, err
	}
	if t.tmp, err = os.MkdirTemp("", "gate"); err != nil {
		return t, err
	}
	if err := os.WriteFile(t.config(), config, 0o600); err != nil {
		return t, err
	}
	if t.self, err = os.Executable(); err != nil {
		return t, err
	}
	t.lint, err = golangci(ctx)
	return t, err
}

// execute runs a check in the working directory. go vet gets a build cache of this run's own: its cache key leaves out the
// files a build excludes, which envban reads, so a warm one replays stale results.
func execute(ctx context.Context, c check, tmp string) error {
	cmd := exec.CommandContext(ctx, c.argv[0], c.argv[1:]...) //nolint:gosec // G204: plan's own commands and the repo's own flags
	cmd.Env = append(os.Environ(), c.env...)
	if c.argv[0] == "go" {
		cmd.Env = append(cmd.Env, "GOCACHE="+filepath.Join(tmp, "vetcache"))
	}
	cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
	return cmd.Run()
}

// golangci is the path of golangci-lint at golangciVersion, built with this Go's minor version (it refuses a module of a
// newer one): the one on PATH when it is that, else one built once into Go's build cache, which CI keeps between jobs.
func golangci(ctx context.Context) (string, error) {
	goMinor := version.Lang(runtime.Version())
	want := fmt.Sprintf("version %s built with %s", golangciVersion, goMinor)
	if have, err := exec.CommandContext(ctx, "golangci-lint", "version").Output(); err == nil && strings.Contains(string(have), want) {
		return "golangci-lint", nil
	}
	cache, err := exec.CommandContext(ctx, "go", "env", "GOCACHE").Output()
	if err != nil {
		return "", fmt.Errorf("go env GOCACHE: %w", err)
	}
	bin := filepath.Join(strings.TrimSpace(string(cache)), "ukubicheck", "golangci-lint-"+golangciVersion+"-"+goMinor)
	path := filepath.Join(bin, "golangci-lint")
	if _, err := os.Stat(path); err == nil {
		return path, nil
	}
	fmt.Printf("gate: no golangci-lint %s on PATH, building it once (minutes) into %s\n", want, bin)
	build := exec.CommandContext(ctx, "go", "install", "github.com/golangci/golangci-lint/v2/cmd/golangci-lint@v"+golangciVersion)
	build.Env = append(os.Environ(), "GOBIN="+bin)
	build.Stdout, build.Stderr = os.Stdout, os.Stderr
	if err := build.Run(); err != nil {
		return "", fmt.Errorf("building golangci-lint: %w", err)
	}
	return path, nil
}
