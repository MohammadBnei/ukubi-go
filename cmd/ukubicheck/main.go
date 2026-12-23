// Command ukubicheck holds ukubi apps to the Code Standard's source rules, as a go vet tool:
//
//	go build -o ukubicheck github.com/MohammadBnei/ukubi-go/cmd/ukubicheck
//	go vet -vettool=./ukubicheck -envban.allow=cmd/app/config.go -errkeys.registry=internal/errs/keys.go ./...
//
// Its analyzers are envban (only the config file reads the environment), errkeys (a key is one of the registry's
// constants), pkgstate (no mutable package-level state) and loglevel (no log package outside the wrappers), which skip
// tests and with their flags empty ban everywhere, and nilwrap (no %w of an error that can be nil). Each type-checks the
// code. -vettool replaces go vet's own analyzers, so run plain go vet too. See the README for the flags and the ceilings.
//
// The same binary is the whole Go quality gate of a repo, run where its go.mod is (package gate):
//
//	ukubicheck gate [base]      # golangci-lint on the shared list, the ratchet and these analyzers
//	ukubicheck ratchet <commit> # the ratchet alone
package main

import (
	"context"
	"fmt"
	"os"

	"golang.org/x/tools/go/analysis/unitchecker"

	"github.com/MohammadBnei/ukubi-go/internal/gate"
)

func main() {
	commands := map[string]func(context.Context, []string) error{"gate": gate.Run, "ratchet": gate.Ratchet}
	if len(os.Args) > 1 {
		if run, ok := commands[os.Args[1]]; ok { // go vet passes a flag or a .cfg file, never one of these
			if err := run(context.Background(), os.Args[2:]); err != nil {
				fmt.Fprintln(os.Stderr, "ukubicheck:", err)
				os.Exit(1)
			}
			return
		}
	}
	unitchecker.Main(envBan(), errKeys(), pkgState(), logLevel(), nilWrap())
}
