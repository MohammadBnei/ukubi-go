# ukubi-go

Shared Go packages for ukubi apps: the error model, telemetry (traces and JSON logs), and the checks that keep apps on the ukubi Code Standard.

Module: `github.com/MohammadBnei/ukubi-go`

Packages are added by pull request; each one is listed here with its import path when it lands.

## Packages

| Package | Import path | What it is |
| --- | --- | --- |
| errs | `github.com/MohammadBnei/ukubi-go/errs` | The error model: a Connect code, a stable key, and the JSON error body with its HTTP status. |
| connectkeys | `github.com/MohammadBnei/ukubi-go/errs/connectkeys` | The key as a Connect or gRPC error detail (the app's own `ErrorKey {key = 1, source = 2}` message, given to `New`), and the fallback interceptors that key anything left unkeyed as `server.internal`, installed outermost. `CheckDeclared`, called from a test, holds a service's proto-declared keys (below) and the app's Go registry to each other. |
| connectkeys/wiring | `github.com/MohammadBnei/ukubi-go/errs/connectkeys/wiring` | A syntactic check an app calls from a test: every Connect handler and gRPC server takes the fallback through the app's wrapper. It bans `connect.WithRequestGate`, whose errors skip the fallback. It finds generated handlers in any `…connect` package, whatever the layout (`proto/gen/go/…`, `gen/…`), and hand-built `connect.New…Handler` calls too; the check is syntactic, so the caller asserts the handler and server counts are above zero. |
| proto/gen/go/ukubi/errors/v1 | `github.com/MohammadBnei/ukubi-go/proto/gen/go/ukubi/errors/v1` | `ukubi.errors.v1.ErrorKey {string key = 1; string source = 2;}`, the shared error detail, generated from `proto/ukubi/errors/v1/errors.proto`. Its fields are `agentfleet.v1.ErrorKey`'s and `bridge.v1.ErrorKey`'s, number for number. |
| proto/gen/go/ukubi/errors/v1 (options) | same | `(ukubi.errors.v1.key)` on an enum value, the wire string of the key it declares, and `(ukubi.errors.v1.keys)` on an RPC, the keys it may return, from `proto/ukubi/errors/v1/options.proto`. A service declares its keys as one enum in its own proto file; buf breaking then refuses a key renamed or removed. |
| telemetry | `github.com/MohammadBnei/ukubi-go/telemetry` | Traces over OTLP/HTTP when an endpoint is set, and the JSON logger with trace ids. `Interceptors()` is otelconnect's, for a Connect handler's RPC spans, and `ServerOption()` otelgrpc's, for a gRPC server's (none without an endpoint); every importer links connect-go, otelconnect and otelgrpc. `WithExporter(nil, service)` keeps spans and trace ids with nothing exported. `NewLoggerAt` is the logger with a minimum level. `Root` starts a span with no parent, for background work (free with tracing off); `QuietRoot` is one for a round that repeats, whose trace is passed on only if it failed differently from the last, was slow, or is one in N (decided when the round ends, held within a bound). `Transport` is an `http.RoundTripper` with one client span per outbound call, a child of the span in the request's context (none without one, so it needs no `Tracing`): it holds no URL, query, header or error text, and sends no traceparent. Every span passes one door on its way out: a library's span keeps an allow-list of attributes (route, method, status, sizes, RPC, error type), an app's loses the text of a failure. |
| ukubicheck | `github.com/MohammadBnei/ukubi-go/cmd/ukubicheck` | A `go vet -vettool` binary: only the config file reads the environment, keys are the registry's constants, no mutable package-level state, no `log` package outside the wrappers, no `%w` of an error that can be nil. See [ukubicheck](#ukubicheck). `ukubicheck gate` is the whole Go quality gate of a repo: see [The gate](#the-gate). |

With an endpoint, `telemetry.New` sets OTel's error handler, so errors reported through `otel.Handle` (export failures included) log as slog lines at WARN. OTel's own config and limit warnings still print as plain text on stderr.

They came from `mountain/pkg`, with their history.

## ukubi.errors.v1.ErrorKey

Adoption is additive. An app that sends its own detail today (`agentfleet.v1.ErrorKey`, `bridge.v1.ErrorKey`) passes both templates to `connectkeys.New`, the old one first by convention, so every error carries both details with the same bytes. The old detail goes only once every client reads the new name, because today's readers match one name each and skip a detail they do not know:

- agent-fleet `islands/src/errors.ts` reads the detail whose type name is `agentfleet.v1.ErrorKey`, by hand.
- agent-fleet `core/internal/errkeys` `Of` reads only `*agentfleetv1.ErrorKey`, by Go type.
- No client reads `bridge.v1.ErrorKey` today. The bridge's own fallback (`internal/bus/errkeys.go` `hasKey`) checks only `bridge.v1.ErrorKey`; its switch moves the fallback to connectkeys with both templates.

Neither reader depends on the order of the details.

Go apps import the generated package and never generate their own Go copy of `errors.proto`: protobuf-go panics at start-up when two packages register the same file. A TypeScript client generates TS only from a copy, or reads the detail by hand as islands does.

Contributors: `proto/` is one buf module (`buf.yaml`: STANDARD lint, PACKAGE breaking). After editing a `.proto`, run `(cd proto && buf lint && buf generate --clean)` and commit `proto/gen`; `buf generate` runs protoc-gen-go through `go run`, so the generator is the protobuf version `go.mod` pins. CI fails on lint, on a break against the base (the PR's base branch, or main's previous commit on a push), unless a commit touching `proto/` says `BREAKING CHANGE:`, and on generated code that differs from what is committed.

## ukubicheck

Five `go/analysis` analyzers in one vet tool. Each type-checks the code (an import alias, a dot import, a method value and a call all name the same object). The first four skip `_test.go` files and test support (a file that exports a function taking a `testing.TB`, `*T`, `*B` or `*M`), and with their flags empty ban everywhere.

| Analyzer | Refuses | Flags |
| --- | --- | --- |
| envban | Standard §5's readers in any file but the allowed ones: `os` `Getenv`, `LookupEnv`, `Environ`, `ExpandEnv`, `Setenv`, `Unsetenv`, `Clearenv`, `UserHomeDir`, `UserCacheDir`, `UserConfigDir`, `TempDir`, `MkdirTemp`, `CreateTemp`, `Getwd`, `StartProcess`; `io/ioutil` `TempDir`, `TempFile`; `syscall` `Getenv`, `Environ`, `Setenv`, `Unsetenv`, `Clearenv`, `ForkExec`, `Exec`, `StartProcess`, `Getwd`; `golang.org/x/sys/unix` `Getenv`, `Environ`, `Setenv`, `Unsetenv`, `Clearenv`, `Exec`, `Getwd`; `net/http.ProxyFromEnvironment`; `path/filepath.Abs` (it reads the working directory). Also `os/exec`, `os/user` and `golang.org/x/sys/execabs` whole, a dot import of a reader's package, cgo and `//go:linkname`. An allowed file that reads nothing, or is missing from its package, fails (the positive control). | `-envban.allow=cmd/app/config.go[,…]`: module-relative files, one config file per binary. |
| errkeys | Making a key outside the registry file: a literal, an untyped constant, a conversion (constant or run time) or an operator (`A+B`) of the key type. A key constant, a variable, a parameter, a field or a call's result passes. A registry with no key constant, or missing, fails. | `-errkeys.type` (default `github.com/MohammadBnei/ukubi-go/errs.Key`), `-errkeys.registry=internal/errs/keys.go`. |
| pkgstate | A package-level `var` that is not the blank `_` (whose value calls no function but a conversion or a builtin, so `var _ = f()` is refused like `init`), an embed into a `string` or `embed.FS`, a value of `regexp.MustCompile`, `errors.New` or `connectkeys.New`, or a table; `func init()`; any write into a package-level variable of the module (assignment, range, `++`/`--`, `&`, `delete`, `clear`, `copy`, through fields, indexes, slices and pointers); a table used other than read (indexed, ranged over, compared, `len`, `cap`, `slices.Contains`, `slices.Index`, `slices.Clone`, `maps.Clone`, the clones only when the elements and keys hold no slice, map or pointer), also when what indexing it yields (`v := t[k]` or `v, ok := t[k]`) is a slice, map or pointer. Generated files are skipped. A table is marked `//ukubicheck:table <reason>` on the `var` (or its group), and the mark crosses packages as a fact. | none |
| loglevel | Any use of the `log` package but its `Logger` type outside the wrapper packages. A wrapper that uses no `log` fails. | `-loglevel.wrappers=internal/logs[,…]`: module-relative package directories. |
| nilwrap | `fmt.Errorf("…%w", err)` directly under `if err != nil \|\| other`: with only `other` true it prints `%!w(<nil>)` and wraps nothing. It reports only what is certain, so it stops reading at a nested condition or loop, and it misses a switch's cases, an operand such as `(err != nil && b)` and a bare `return err`. | none |

Run it beside plain `go vet`, since `-vettool` replaces vet's own analyzers, and with a fresh `GOCACHE`: vet's cache key leaves out the files the build excludes, which envban reads, so a warm cache replays a stale result for them.

```sh
go build -o "$RUNNER_TEMP/ukubicheck" github.com/MohammadBnei/ukubi-go/cmd/ukubicheck
GOCACHE="$RUNNER_TEMP/vetcache" go vet -vettool="$RUNNER_TEMP/ukubicheck" \
  -envban.allow=cmd/app/config.go -errkeys.registry=internal/errs/keys.go -loglevel.wrappers=internal/logs ./...
```

An analyzer is turned off with `-<name>=false`, and `-<name>` alone runs only that one. An app does not write this command: it lists the flags in its `.gate.yml` ([The gate](#the-gate)).

Ceilings, each a reason to keep an app's own guard until it is covered:

- A package the build excludes whole (`//go:build integration`, another GOOS, cgo with `CGO_ENABLED=0`) is never analyzed: run the tool once per tag set the app ships (`-tags=integration`), and keep a syntactic "package was not walked" test until then. The known case is the fleet's `internal/dbtest`.
- Files the build excludes in an analyzed package get envban's syntactic check (by import name) only, not keys, state or logs.
- An allowed env file is allowed whole: no per-name exception (the game's `forge.go` `os.Environ`).
- errkeys passes zero values, keys from reflection or unmarshalling, generic type-parameter conversions, and keys a dependency makes at run time (`errs.From`'s `source.code`, connectkeys' `Of`). It does not check the registry for duplicate values. A wrong `-errkeys.type` flags nothing, and its control fires only through the registry's package.
- pkgstate does not follow a write through a range's value variable (`for _, v := range tbl` with `v` a slice), through a copied struct element that holds a slice, map or pointer, or through a mutating method on a made value (`regexp.Longest`). It does not check writes from `_test.go` files, so a test that swaps a global passes. It checks writes into the module's own variables only: a write into a dependency's or the standard library's (`http.DefaultClient.Timeout = …`, `flag.Usage = …`) passes.
- A positive control fires only while its package is analyzed: a mistyped wrapper directory or allowed file in a package vet never visits passes.
- The tests' `testdata` modules use `replace` directives to local stubs (an exception to standard §4's no-`replace` rule, for testdata only). Directories with a `go.mod` are left out of the module zip, so `cmd/ukubicheck`'s tests run only from a checkout, not from the module cache.

## The gate

One Go quality gate for every repo, the same in CI and on a laptop. Beside its `go.mod`, a repo holds the version it runs, in a module of its own (`dev/gate/go.mod` and `go.sum`: Renovate sees it, a warm cache runs it offline, and the app's own requirements do not move with it):

```sh
mkdir -p dev/gate && cd dev/gate && go mod init gate && go get -tool github.com/MohammadBnei/ukubi-go/cmd/ukubicheck@v0.5.0
```

```sh
#!/bin/sh
# dev/gate.sh: the Go quality gate (ukubi-go README). [base]: a ref or a sha; default the CI event's, or origin/main.
exec go tool -modfile=dev/gate/go.mod ukubicheck gate "$@"
```

```yaml
# .gate.yml: only what is true of this repo. Every key is optional, and so is the file; a key it does not know, or one with
# no value, stops the gate.
backlog: true                             # findings of the shared list are still in the tree
builds: [{goos: js, goarch: wasm}]        # platforms to check beside the host's
build-tags: [integration]                 # the tags golangci-lint reads the code with
words: [participe]                        # not misspellings here
exclusions:                               # golangci-lint's own rules, each with its reason
  - {path: cmd/wasm/main.go, linters: [unused]}   # the page calls its exports
ukubicheck: [-envban.allow=cmd/app/config.go]     # the analyzers' flags; without the key they do not run
```

CI runs it with ukubi-ci's `go-gate` action, on a full clone (`fetch-depth: 0`).

| What runs | On |
| --- | --- |
| The shared linters ([golangci.yml](internal/gate/golangci.yml)) | the whole tree; with a `backlog`, what is new since the merge base |
| golangci-lint's default linters | only with a `backlog`: the whole tree, when `go.mod` or `go.sum` changed or there is no base |
| ukubicheck | the whole tree |
| The ratchet: cognitive complexity 20, cyclomatic 15, 50 statements, package average 8 | what grew over a limit since the merge base; nothing without a base |

The base is the event's: a pull request's base, a push's previous commit. When a push has none (a new branch, a force-push), and for a dispatch, it is where the branch left main. Only main itself can have no base: its nightly, its dispatch, a force-push to it. There a repo with a `backlog` is held to the default linters alone. A shallow clone, a mistyped base or a pull request's missing one stops the gate, since it would otherwise pass while checking less.

Owners: the linters, their settings and golangci-lint's version are `internal/gate`'s, so changing one is a release here and a version bump in each `dev/gate/go.mod`. golangci-lint comes from `PATH` at that version, else it is built once into Go's build cache (some minutes).

## License

MIT, see [LICENSE](LICENSE).
