// Package gate is the Go quality gate of every ukubi repo, run as `ukubicheck gate`: the shared golangci-lint list
// (golangci.yml), the complexity ratchet (ratchet.go) and ukubicheck's own analyzers, on what a change touches. It owns
// what is checked and against which base; a repo's .gate.yml owns only that repo's facts.
package gate

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// defaultLinters are golangci-lint's own default set, the floor of a tree that still has a backlog.
const defaultLinters = "errcheck,govet,ineffassign,staticcheck,unused"

// check is one command of a run: it passes when the command exits 0.
type check struct {
	name string
	env  []string // go env settings added to the process's
	argv []string
}

// tools are the programs a run calls and the directory it leaves nothing in.
type tools struct {
	tmp  string // the lint configuration and vet's cache
	self string // this binary: the ratchet and the vet tool
	lint string // golangci-lint
}

func (t tools) config() string { return filepath.Join(t.tmp, "golangci.yml") }

// plan is the checks a scope asks of a repo, in order.
func plan(f facts, s scope, t tools) []check {
	var all []check
	for _, p := range append([]platform{{}}, f.Builds...) { // the zero platform is the host's
		var env []string
		if p != (platform{}) {
			env = []string{"GOOS=" + p.OS, "GOARCH=" + p.Arch}
		}
		build := strings.Join(env, " ")
		lint := func(name string, args ...string) {
			argv := append([]string{t.lint, "run", "--config=" + t.config(), "--allow-parallel-runners"}, args...)
			all = append(all, check{name: strings.TrimSpace(name + " " + build), env: env, argv: append(argv, "./...")})
		}
		if !f.Backlog {
			lint("the shared list, whole tree")
		}
		if f.Backlog && s.base != "" {
			lint("the shared list, new findings", "--new-from-rev="+s.base)
		}
		if f.Backlog && (s.base == "" || s.deps) {
			lint("the default linters, whole tree", "--enable-only="+defaultLinters)
		}
		if f.Ukubicheck != nil {
			argv := append([]string{"go", "vet", "-vettool=" + t.self}, f.Ukubicheck...)
			all = append(all, check{name: strings.TrimSpace("ukubicheck " + build), env: env, argv: append(argv, "./...")})
		}
	}
	if s.base != "" {
		all = append(all, check{name: "the ratchet", argv: []string{t.self, "ratchet", s.base}})
	}
	return all
}

// errFindings is a gate that ran and said no; every other error is a gate that could not run.
var errFindings = errors.New("the gate found something")

// Run gates the Go module in the working directory. args is the base to compare with, a ref or a sha ("": where HEAD left
// main, as for a nightly or a dispatch); without one it is the forge event's, or origin/main outside CI.
func Run(ctx context.Context, args []string) (err error) {
	bases, err := basesFrom(args)
	if err != nil {
		return err
	}
	if _, err := os.Stat("go.mod"); err != nil {
		return fmt.Errorf("run it where the go.mod is: %w", err)
	}
	f, err := readFacts(".")
	if err != nil {
		return err
	}
	s, err := scopeFrom(ctx, ".", bases)
	if err != nil {
		return err
	}
	fmt.Println("gate:", s)
	t, err := prepare(ctx, f)
	defer func() { err = errors.Join(err, os.RemoveAll(t.tmp)) }()
	if err != nil {
		return err
	}
	for _, c := range plan(f, s, t) {
		fmt.Println("==", c.name)
		if failed := execute(ctx, c, t.tmp); failed != nil {
			fmt.Printf("FAIL %s: %v\n", c.name, failed)
			err = errFindings
		}
	}
	return err
}
