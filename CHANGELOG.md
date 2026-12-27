# Changelog

## 0.6.0 - 2026-12-27

Apps that use `Handler` and go from v0.4.0 or older straight to this release: v0.4.1 brought otelhttp v0.73.0, whose server span records the request's `url.query` (a sign-in `code`, a token: the library masks only five cloud signature keys) and `url.path`. Read the fix below as the reason to go to this release, not v0.4.1.

### Fixes

- **telemetry:** one door out for every span: a library's span (told by a dot in the first element of its scope: otelhttp, otelconnect, otelgrpc) keeps an allow-list of attributes (no `url.query`, `url.path`, user agent, client or peer address and port, header or message text; the RPC status code stays, under the pinned libraries' names), an app's keeps its own attributes but its failure text becomes the `error.type` (a short identifier, else "error"), an exception event keeps its type alone, and the tracestate is cleared on a span, its parent and its links. An app that sets an attribute on a library's span (for example on `trace.SpanFromContext` inside a handler) loses it

### Features

- **telemetry:** Root, a span with no parent for background work, and QuietRoot, the same for a round that repeats: its trace is held until the root ends and passed on if it is the first or one in N of its name (a failing outage too), was slow, or failed in a way the last rounds of that name had not (the root's class and the name and class of each failed child, never a text; a child that failed makes the round failed). A round that never ends is passed on when it is let go (slow by definition). The hold is bounded (64 traces, 256 spans each, 64 names); what a bound drops is counted (`Dropped`) and said in one WARN line an hour. A round's name must be fixed
- **telemetry:** Transport, one client span per outbound HTTP call under the request context's span: no URL, header or error text on it, no traceparent added or changed, a body cut midway ends failed, an upgraded connection keeps its Write, CloseIdleConnections reaches the base

## 0.4.1 - 2026-12-20

### Fixes

- **connectkeys/wiring:** generated Connect handlers are found in any layout (a `…connect` package), not only under `/proto/gen/`; an app generating into `gen/` no longer passes with zero handlers seen

### Other

- **ci:** quality gate, golangci-lint on the whole module (0 issues) and the complexity ratchet

## 0.4.0 - 2026-10-31

### Features

- **telemetry:** ServerOption, otelgrpc's RPC spans for a gRPC server, a caller's traceparent linked, never the parent
- **telemetry:** WithExporter(nil) is ids only: spans and trace ids, nothing exported
- **telemetry:** NewLoggerAt, NewLogger with a minimum level

## 0.3.0 - 2026-10-29

### Features

- **telemetry:** Interceptors, otelconnect's RPC spans for a Connect handler, moved from ukubi-bridge

## 0.2.0 - 2026-10-29

### Features

- **proto:** ukubi.errors.v1 key and keys options for proto-declared error keys (#6)
- **errs:** connectkeys.CheckDeclared holds proto-declared keys to the Go registry (#6)

## 0.1.0 - 2026-10-28

### Features

- **pkg:** The error model as a nested module, mountain/pkg
- **pkg:** pkg/telemetry, the game's traces moved unchanged
- **pkg:** NewLogger, JSON lines with trace ids; errs.Write logs at ERROR
- Carry errs and telemetry from mountain pkg/ at a53488e576e5c8845183197d9ce4331ce5db4a38
- **telemetry:** Export failures log at WARN
- **errs:** connectkeys, Connect/gRPC error keys with an outermost fallback interceptor (#2)
- **proto:** ukubi.errors.v1.ErrorKey with buf lint, breaking and drift checks (#3)
- **ukubicheck:** go/analysis analyzer for env reads, error keys, package state and log levels (#4)

### Fixes

- **errs:** Nil causes, typed-nil errors, shared Wrap and big bodies
- **telemetry:** Reject an endpoint that is not an http(s) URL

### Other

- Bootstrap ukubi-go with README, MIT license and .gitignore
- golangci-lint, go test -race and a trailer check
- Module path github.com/MohammadBnei/ukubi-go
- go vet, go test -race and gofmt on GitHub-hosted runners
- List the errs and telemetry packages with their import paths
- **telemetry:** Say what a second SetErrorHandler does
- **telemetry:** Drop the private standard reference from the error handler doc
