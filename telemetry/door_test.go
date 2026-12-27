package telemetry

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"connectrpc.com/connect"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	"go.opentelemetry.io/otel/trace"
	"google.golang.org/grpc"
	grpccodes "google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/health"
	healthpb "google.golang.org/grpc/health/grpc_health_v1"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
	"google.golang.org/grpc/test/bufconn"
	"google.golang.org/protobuf/types/known/emptypb"
)

// whole is every string of an exported span, any key and any value: its name, scope, resource, attributes, events with
// theirs, links with their trace state, and its status.
func whole(s tracetest.SpanStub) string {
	var b strings.Builder
	fmt.Fprintf(&b, "%s|%s|%v|%v|%v|%v", s.Name, s.InstrumentationScope.Name, s.Resource, s.Attributes, s.Status, s.SpanKind)
	for _, e := range s.Events {
		fmt.Fprintf(&b, "|event %s %v", e.Name, e.Attributes)
	}
	for _, l := range s.Links {
		fmt.Fprintf(&b, "|link %v %v tracestate=%q", l.SpanContext, l.Attributes, l.SpanContext.TraceState().String())
	}
	return b.String()
}

// leaks are what a caller sends or an error says that no exported span may hold: found by value, in any key.
var leaks = []string{"s3cr3t-query", "s3cr3t-segment", "s3cr3t-header", "s3cr3t-message", "UA-SECRET", "203.0.113.9", "198.51.100.1", "s3cr3t-state", "127.0.0.1", "bufconn"}

func noLeaks(t *testing.T, who string, spans tracetest.SpanStubs) {
	t.Helper()
	if len(spans) == 0 {
		t.Fatalf("%s: no span", who)
	}
	for _, s := range spans {
		w := whole(s)
		for _, bad := range leaks {
			if strings.Contains(w, bad) {
				t.Errorf("%s: span %q holds %q: %s", who, s.Name, bad, w)
			}
		}
	}
}

// TestDoorHandler: a server span holds neither the path nor the query, the user agent, a header, nor an address, whether
// the caller came through a proxy (X-Forwarded-For) or straight to the socket.
func TestDoorHandler(t *testing.T) {
	for name, forwarded := range map[string]string{"through a proxy": "198.51.100.1", "direct": ""} {
		exp := tracetest.NewInMemoryExporter()
		tr := WithExporter(exp, "game")
		h := tr.Handler("GET /x/{id}", http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("hi")) }))
		req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "http://game.example/x/s3cr3t-segment?code=s3cr3t-query", http.NoBody)
		req.RemoteAddr = "203.0.113.9:5555"
		req.Header.Set("User-Agent", "UA-SECRET")
		req.Header.Set("Authorization", "Bearer s3cr3t-header")
		if forwarded != "" {
			req.Header.Set("X-Forwarded-For", forwarded)
		}
		h.ServeHTTP(httptest.NewRecorder(), req)
		_ = tr.Flush()
		spans := exp.GetSpans()
		noLeaks(t, name, spans)
		got := map[string]string{}
		for _, a := range spans[0].Attributes {
			got[string(a.Key)] = a.Value.String()
		}
		if got["http.request.method"] != "GET" || got["http.response.status_code"] != "200" || got["http.response.body.size"] != "2" {
			t.Errorf("%s: what is wanted is gone: %v", name, got)
		}
	}
}

// TestDoorConnect: a Connect handler's span holds neither the error's message nor the caller's tracestate on its link.
func TestDoorConnect(t *testing.T) {
	const procedure = "/test.v1.TestService/Call"
	exp := tracetest.NewInMemoryExporter()
	tr := WithExporter(exp, "bridge")
	defer func() { _ = tr.Shutdown() }()
	h := connect.NewUnaryHandler(procedure, func(context.Context, *connect.Request[emptypb.Empty]) (*connect.Response[emptypb.Empty], error) {
		return nil, connect.NewError(connect.CodeUnimplemented, errors.New("s3cr3t-message at 127.0.0.1"))
	}, connect.WithInterceptors(tr.Interceptors()...))
	srv := httptest.NewServer(h)
	defer srv.Close()
	req := connect.NewRequest(&emptypb.Empty{})
	req.Header().Set("Traceparent", "00-0af7651916cd43dd8448eb211c80319c-b7ad6b7169203331-01")
	req.Header().Set("Tracestate", "vendor=s3cr3t-state")
	req.Header().Set("Authorization", "s3cr3t-header")
	req.Header().Set("User-Agent", "UA-SECRET")
	_, _ = connect.NewClient[emptypb.Empty, emptypb.Empty](srv.Client(), srv.URL+procedure).CallUnary(t.Context(), req)
	_ = tr.Flush()
	spans := exp.GetSpans()
	noLeaks(t, "connect", spans)
	if got := whole(spans[0]); !strings.Contains(got, "UNIMPLEMENTED") {
		t.Errorf("the RPC status code is not on the span (the allow-list follows otelconnect's names): %s", got)
	}
	if len(spans[0].Links) != 1 || spans[0].Links[0].SpanContext.TraceState().Len() != 0 {
		t.Errorf("the link: %+v", spans[0].Links)
	}
	if spans[0].Status.Code != codes.Error || spans[0].Status.Description != "UNIMPLEMENTED" {
		t.Errorf("status: %+v", spans[0].Status)
	}
}

// TestDoorGRPC: a gRPC server's span holds no metadata, address or message.
func TestDoorGRPC(t *testing.T) {
	exp := tracetest.NewInMemoryExporter()
	tr := WithExporter(exp, "core")
	defer func() { _ = tr.Shutdown() }()
	lis := bufconn.Listen(1 << 20)
	srv := grpc.NewServer(tr.ServerOption())
	healthpb.RegisterHealthServer(srv, health.NewServer())
	go func() { _ = srv.Serve(lis) }()
	defer srv.Stop()
	conn, err := grpc.NewClient("passthrough:///bufnet", grpc.WithTransportCredentials(insecure.NewCredentials()),
		grpc.WithContextDialer(func(context.Context, string) (net.Conn, error) { return lis.Dial() }), grpc.WithUserAgent("UA-SECRET"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close() }()
	ctx := metadata.AppendToOutgoingContext(t.Context(), "authorization", "s3cr3t-header", "traceparent", "00-0af7651916cd43dd8448eb211c80319c-b7ad6b7169203331-01", "tracestate", "v=s3cr3t-state")
	_, _ = healthpb.NewHealthClient(conn).Check(ctx, &healthpb.HealthCheckRequest{Service: "s3cr3t-message"})
	_ = tr.Flush()
	noLeaks(t, "grpc", exp.GetSpans())
	for _, s := range exp.GetSpans() {
		for _, l := range s.Links {
			if l.SpanContext.TraceState().Len() != 0 {
				t.Errorf("link trace state: %v", l.SpanContext.TraceState())
			}
		}
	}
}

// TestDoorApp: a span an app makes keeps the attributes it set, and loses the text of a failure: the status description
// becomes its error.type, and an exception event keeps its type alone.
func TestDoorApp(t *testing.T) {
	exp := tracetest.NewInMemoryExporter()
	tr := WithExporter(exp, "app")
	defer func() { _ = tr.Shutdown() }()
	ctx, root := tr.Root(t.Context(), "round")
	_, sp := trace.SpanFromContext(ctx).TracerProvider().Tracer("the-app").Start(ctx, "step", trace.WithAttributes(attribute.String("mine", "kept")))
	sp.RecordError(errors.New("Get https://127.0.0.1/o/r?token=s3cr3t-message"))
	sp.SetStatus(codes.Error, "s3cr3t-message")
	sp.End()
	root.End()
	_ = tr.Flush()
	spans := exp.GetSpans()
	noLeaks(t, "app", spans)
	if spans[0].Status.Description != "error" || spans[0].Events[0].Name != "exception" || len(spans[0].Events[0].Attributes) != 1 {
		t.Errorf("status %+v events %+v", spans[0].Status, spans[0].Events)
	}
	if !strings.Contains(whole(spans[0]), "kept") {
		t.Error("the app's own attribute was removed")
	}
}

// round is one quiet round: its root, and what happens in it, which ends before the root.
type round2 func(ctx context.Context, tr *Tracing, root trace.Span)

func ok(context.Context, *Tracing, trace.Span) {}
func fail(class string) round2 {
	return func(_ context.Context, _ *Tracing, root trace.Span) {
		if class != "" {
			root.SetAttributes(attribute.String("error.type", class))
		}
		root.SetStatus(codes.Error, "")
	}
}

// childFails is a round whose child failed with class, and whose root the app did not mark.
func childFails(name, class string) round2 {
	return func(ctx context.Context, _ *Tracing, _ trace.Span) {
		_, c := trace.SpanFromContext(ctx).TracerProvider().Tracer("the-app").Start(ctx, name)
		c.SetAttributes(attribute.String("error.type", class))
		c.SetStatus(codes.Error, "")
		c.End()
	}
}

// keepOf runs rounds named "round" and says which were passed on: "k" kept, "-" dropped. A root with its one ok child is
// two spans.
func keepOf(t *testing.T, keep Keep, rounds ...round2) string {
	t.Helper()
	exp := tracetest.NewInMemoryExporter()
	tr := WithExporter(exp, "app")
	defer func() { _ = tr.Shutdown() }()
	var out strings.Builder
	for _, r := range rounds {
		ctx, root := tr.QuietRoot(t.Context(), "round", keep)
		_, child := trace.SpanFromContext(ctx).TracerProvider().Tracer("the-app").Start(ctx, "child")
		child.End()
		r(ctx, tr, root)
		root.End()
		_ = tr.Flush()
		if len(exp.GetSpans()) == 0 {
			out.WriteString("-")
		} else {
			out.WriteString("k")
		}
		exp.Reset()
	}
	return out.String()
}

// TestQuiet: one in Every is kept (also in an outage), a failure is kept when it is new and not while it repeats, a new one
// comes on top, and a success starts over. A child's failure makes the round failed, though the root is not marked.
func TestQuiet(t *testing.T) {
	for _, c := range []struct {
		name   string
		keep   Keep
		rounds []round2
		want   string
	}{
		{"one in three", Keep{Every: 3}, []round2{ok, ok, ok, ok, ok, ok, ok}, "k--k--k"},
		{"a failure kept once", Keep{}, []round2{ok, fail("timeout"), fail("timeout"), fail("http_500"), fail("http_500"), ok, fail("http_500")}, "-k-k--k"},
		{"a failure with no class and no text is a failure", Keep{}, []round2{fail(""), fail(""), fail(""), ok, fail("")}, "k--" + "-k"},
		{"an outage keeps one in Every too", Keep{Every: 3}, []round2{fail("timeout"), fail("timeout"), fail("timeout"), fail("timeout"), fail("timeout"), fail("timeout"), fail("timeout")}, "k--k--k"},
		{"failures that take turns are each new once", Keep{}, []round2{childFails("forgejo GET", "http_500"), childFails("loki GET", "http_500"), childFails("forgejo GET", "http_500"), childFails("loki GET", "http_500")}, "kk--"},
		{"a child that failed is a failed round", Keep{}, []round2{ok, childFails("forgejo GET", "timeout"), childFails("forgejo GET", "timeout"), ok, childFails("forgejo GET", "timeout")}, "-k--k"},
		{"slow", Keep{Slow: time.Millisecond}, []round2{ok, func(context.Context, *Tracing, trace.Span) { time.Sleep(3 * time.Millisecond) }, ok}, "-k-"},
	} {
		if got := keepOf(t, c.keep, c.rounds...); got != c.want {
			t.Errorf("%s: %s, want %s", c.name, got, c.want)
		}
	}
}

// TestQuietOnlyItsOwnTrace: a Root, and a Handler's span, started in a quiet round that is dropped are traces of their own:
// they are exported (the round's mark does not travel in the context).
func TestQuietOnlyItsOwnTrace(t *testing.T) {
	exp := tracetest.NewInMemoryExporter()
	tr := WithExporter(exp, "app")
	defer func() { _ = tr.Shutdown() }()
	ctx, root := tr.QuietRoot(t.Context(), "round", Keep{})
	_, inner := tr.Root(ctx, "inner")
	inner.End()
	h := tr.Handler("GET /x", http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequestWithContext(ctx, http.MethodGet, "/x", http.NoBody))
	root.End()
	_ = tr.Flush()
	names := []string{}
	for _, s := range exp.GetSpans() {
		names = append(names, s.Name)
	}
	if strings.Join(names, ",") != "inner,GET /x" {
		t.Errorf("exported %v, want the round's own trace dropped and these two kept", names)
	}
	if tr.Dropped() != 0 {
		t.Errorf("Dropped %d: a quiet round is not a loss", tr.Dropped())
	}
}

// TestQuietLateChild: a child that ends after its root was dropped is dropped too, and is not counted as lost. After a round
// that was passed on, a late child is passed on with it.
func TestQuietLateChild(t *testing.T) {
	exp := tracetest.NewInMemoryExporter()
	tr := WithExporter(exp, "app")
	defer func() { _ = tr.Shutdown() }()
	ctx, root := tr.QuietRoot(t.Context(), "round", Keep{})
	_, late := trace.SpanFromContext(ctx).TracerProvider().Tracer("the-app").Start(ctx, "late")
	root.End()
	late.End()
	ctx2, root2 := tr.QuietRoot(t.Context(), "round", Keep{Every: 1})
	_, late2 := trace.SpanFromContext(ctx2).TracerProvider().Tracer("the-app").Start(ctx2, "late2")
	root2.End()
	late2.End()
	_ = tr.Flush()
	names := []string{}
	for _, s := range exp.GetSpans() {
		names = append(names, s.Name)
	}
	if strings.Join(names, ",") != "round,late2" || tr.Dropped() != 0 {
		t.Errorf("exported %v, dropped %d", names, tr.Dropped())
	}
}

// TestQuietBounds: more quiet roots open at once than the hold takes are dropped and counted, with a WARN line, their spans
// with them; a trace's spans past the bound are dropped; none of it grows without end, and the process goes on.
func TestQuietBounds(t *testing.T) {
	var logged strings.Builder
	old := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logged, nil)))
	defer slog.SetDefault(old)
	exp := tracetest.NewInMemoryExporter()
	tr := WithExporter(exp, "app")
	defer func() { _ = tr.Shutdown() }()
	var roots []trace.Span
	var ctxs []context.Context
	for range maxHeld + 5 {
		ctx, r := tr.QuietRoot(t.Context(), "round", Keep{Every: 1})
		roots, ctxs = append(roots, r), append(ctxs, ctx)
	}
	for i := range roots {
		_, c := trace.SpanFromContext(ctxs[i]).TracerProvider().Tracer("the-app").Start(ctxs[i], "child")
		c.End()
		roots[i].End()
	}
	_ = tr.Flush()
	if n := len(exp.GetSpans()); n != 2*maxHeld {
		t.Errorf("%d spans passed, want %d", n, 2*maxHeld)
	}
	if tr.Dropped() != 5 {
		t.Errorf("dropped %d, want 5", tr.Dropped())
	}
	if !strings.Contains(logged.String(), "traces=5") {
		t.Errorf("no WARN line for the loss: %q", logged.String())
	}
	exp.Reset()
	ctx, r := tr.QuietRoot(t.Context(), "big", Keep{Every: 1})
	for range maxSpans + 10 {
		_, c := trace.SpanFromContext(ctx).TracerProvider().Tracer("the-app").Start(ctx, "child")
		c.End()
	}
	r.End()
	_ = tr.Flush()
	if n := len(exp.GetSpans()); n != maxSpans+1 {
		t.Errorf("%d spans passed, want %d", n, maxSpans+1)
	}
}

// TestQuietEvicted: a round that never ends is slow by definition: when it is let go its spans are passed on, and so is the
// root when it ends at last.
func TestQuietEvicted(t *testing.T) {
	exp := tracetest.NewInMemoryExporter()
	tr := WithExporter(exp, "app")
	defer func() { _ = tr.Shutdown() }()
	tr.q.age = time.Millisecond
	ctx, root := tr.QuietRoot(t.Context(), "stuck", Keep{})
	_, c := trace.SpanFromContext(ctx).TracerProvider().Tracer("the-app").Start(ctx, "child")
	c.End()
	time.Sleep(5 * time.Millisecond)
	_, other := tr.QuietRoot(t.Context(), "other", Keep{}) // any later start lets it go
	other.End()
	root.End()
	_ = tr.Flush()
	names := []string{}
	for _, s := range exp.GetSpans() {
		names = append(names, s.Name)
	}
	if strings.Join(names, ",") != "child,stuck" || tr.Dropped() != 0 {
		t.Errorf("exported %v, dropped %d", names, tr.Dropped())
	}
}

// TestDoorRealRPC: the spans of the pinned libraries, read as they are: a Connect and a gRPC call that fail keep their
// status code (the allow-list follows the libraries' names, so a rename is noticed here), and a gRPC NotFound does not read
// as a success.
func TestDoorRealRPC(t *testing.T) {
	exp := tracetest.NewInMemoryExporter()
	tr := WithExporter(exp, "core")
	defer func() { _ = tr.Shutdown() }()
	lis := bufconn.Listen(1 << 20)
	srv := grpc.NewServer(tr.ServerOption())
	healthpb.RegisterHealthServer(srv, health.NewServer())
	go func() { _ = srv.Serve(lis) }()
	defer srv.Stop()
	conn, err := grpc.NewClient("passthrough:///bufnet", grpc.WithTransportCredentials(insecure.NewCredentials()),
		grpc.WithContextDialer(func(context.Context, string) (net.Conn, error) { return lis.Dial() }))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close() }()
	_, err = healthpb.NewHealthClient(conn).Check(t.Context(), &healthpb.HealthCheckRequest{Service: "nobody"}) // NotFound
	if status.Code(err) != grpccodes.NotFound {
		t.Fatalf("the call: %v", err)
	}
	_ = tr.Flush()
	spans := exp.GetSpans()
	if len(spans) != 1 {
		t.Fatalf("%d spans", len(spans))
	}
	got := whole(spans[0])
	if !strings.Contains(got, "NOT_FOUND") {
		t.Errorf("a NotFound has no status code on its span: %s", got)
	}
	t.Logf("the real gRPC span: %s", got)
}

// TestDoorScopes: a library is told by a dot in the first element of its scope, an app by none; an app's own tracer
// here is "ukubi-go/telemetry" and its attributes stay; an app's error.type is trusted into the status only if it is a short
// identifier; the tracestate is cleared on the span and its parent.
func TestDoorScopes(t *testing.T) {
	for scope, lib := range map[string]bool{"go.opentelemetry.io/contrib/x": true, "connectrpc.com/otelconnect": true, "github.com/x/y": true, "ukubi-game": false, "agent-fleet/worker": false, tracerName: false} {
		if isLibrary(scope) != lib {
			t.Errorf("%q: library %v", scope, !lib)
		}
	}
	exp := tracetest.NewInMemoryExporter()
	tr := WithExporter(exp, "app")
	defer func() { _ = tr.Shutdown() }()
	ts, _ := trace.ParseTraceState("vendor=s3cr3t-state")
	parent := trace.NewSpanContext(trace.SpanContextConfig{TraceID: trace.TraceID{1}, SpanID: trace.SpanID{1}, TraceFlags: trace.FlagsSampled, TraceState: ts, Remote: true})
	ctx := trace.ContextWithSpanContext(t.Context(), parent)
	for _, class := range []string{"timeout", "has spaces and a url https://h/x?token=s3cr3t-query", strings.Repeat("x", 40)} {
		_, sp := tr.tp.Tracer("app").Start(ctx, "step")
		sp.SetAttributes(attribute.String("error.type", class))
		sp.SetStatus(codes.Error, "")
		sp.End()
	}
	_ = tr.Flush()
	spans := exp.GetSpans()
	if len(spans) != 3 || spans[0].Status.Description != "timeout" || spans[1].Status.Description != "error" || spans[2].Status.Description != "error" {
		t.Errorf("status descriptions: %+v", spans)
	}
	noLeaks(t, "scopes", spans)
	for _, s := range spans {
		if s.SpanContext.TraceState().Len() != 0 || s.Parent.TraceState().Len() != 0 {
			t.Errorf("trace state left on %q", s.Name)
		}
	}
}

type fakeBase struct {
	resp  *http.Response
	err   error
	panic bool
	idle  bool
}

func (f *fakeBase) RoundTrip(*http.Request) (*http.Response, error) {
	if f.panic {
		panic("boom")
	}
	return f.resp, f.err
}
func (f *fakeBase) CloseIdleConnections() { f.idle = true }

type rwc struct {
	io.Reader
	written strings.Builder
}

func (r *rwc) Write(p []byte) (int, error) { return r.written.Write(p) }
func (r *rwc) Close() error                { return nil }

type cut struct{}

func (cut) Read([]byte) (int, error) { return 0, io.ErrUnexpectedEOF }
func (cut) Close() error             { return nil }

func spanOf(t *testing.T, base http.RoundTripper, ctxFn func(context.Context) (context.Context, context.CancelFunc), use func(*http.Response, error)) tracetest.SpanStub {
	t.Helper()
	exp := tracetest.NewInMemoryExporter()
	tr := WithExporter(exp, "app")
	defer func() { _ = tr.Shutdown() }()
	ctx, root := tr.Root(t.Context(), "round")
	ctx, cancel := ctxFn(ctx)
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, "http://peer.example/x", http.NoBody)
	resp, err := Transport(base, "peer").RoundTrip(req) //nolint:bodyclose // a fake body or none
	use(resp, err)
	root.End()
	_ = tr.Flush()
	for _, s := range exp.GetSpans() {
		if s.Name == "peer GET" {
			return s
		}
	}
	t.Fatal("no client span")
	return tracetest.SpanStub{}
}

func plainCtx(ctx context.Context) (context.Context, context.CancelFunc) {
	return context.WithCancel(ctx)
}

// TestTransportBodies: the corners of a response body.
func TestTransportBodies(t *testing.T) {
	// an upgraded connection keeps its Write
	conn := &rwc{Reader: strings.NewReader("")}
	up := &http.Response{StatusCode: http.StatusSwitchingProtocols, Body: conn}
	s := spanOf(t, &fakeBase{resp: up}, plainCtx, func(r *http.Response, _ error) {
		w, ok := r.Body.(io.Writer)
		if !ok {
			t.Fatal("the body lost its Write")
		}
		_, _ = w.Write([]byte("ping"))
		_ = r.Body.Close()
	})
	if conn.written.String() != "ping" || s.Status.Code == codes.Error {
		t.Errorf("upgrade: %q %v", conn.written.String(), s.Status)
	}
	// a nil body (a fake base) does not panic and the span ends
	if s := spanOf(t, &fakeBase{resp: &http.Response{StatusCode: http.StatusNoContent}}, plainCtx, func(*http.Response, error) {}); s.Status.Code == codes.Error {
		t.Errorf("nil body: %v", s.Status)
	}
	// a body cut midway is a failure
	if s := spanOf(t, &fakeBase{resp: &http.Response{StatusCode: http.StatusOK, Body: cut{}}}, plainCtx, func(r *http.Response, _ error) { _, _ = io.ReadAll(r.Body); _ = r.Body.Close() }); s.Status.Code != codes.Error {
		t.Errorf("a cut body ended as a success")
	}
	// a body closed unread by a cancelled request is a failure; closed unread by a caller that is done is not
	cancelled := func(ctx context.Context) (context.Context, context.CancelFunc) {
		c, cancel := context.WithCancel(ctx)
		cancel()
		return c, func() {}
	}
	resp := func() *http.Response {
		return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader("abc"))}
	}
	if s := spanOf(t, &fakeBase{resp: resp()}, cancelled, func(r *http.Response, _ error) { _ = r.Body.Close() }); s.Status.Code != codes.Error { //nolint:bodyclose // a fake body or none
		t.Error("a cancelled request's body ended as a success")
	}
	if s := spanOf(t, &fakeBase{resp: resp()}, plainCtx, func(r *http.Response, _ error) { _ = r.Body.Close() }); s.Status.Code == codes.Error { //nolint:bodyclose // a fake body or none
		t.Error("a body closed unread by its caller is not a failure")
	}
	// a panic in the base keeps the span, failed, and goes on
	func() {
		defer func() {
			if recover() == nil {
				t.Error("the panic was swallowed")
			}
		}()
		exp := tracetest.NewInMemoryExporter()
		tr := WithExporter(exp, "app")
		ctx, root := tr.Root(t.Context(), "round")
		req, _ := http.NewRequestWithContext(ctx, http.MethodGet, "http://peer.example/x", http.NoBody)
		defer func() {
			root.End()
			_ = tr.Flush()
			if len(exp.GetSpans()) != 2 {
				t.Errorf("%d spans after a panic", len(exp.GetSpans()))
			}
		}()
		_, _ = Transport(&fakeBase{panic: true}, "peer").RoundTrip(req) //nolint:bodyclose // a fake body or none
	}()
	// CloseIdleConnections reaches the base
	base := &fakeBase{}
	hc := &http.Client{Transport: Transport(base, "peer")}
	hc.CloseIdleConnections()
	if !base.idle {
		t.Error("CloseIdleConnections did not reach the base")
	}
}

// TestTransportRace: one goroutine closes the body while another reads it (run with -race), and the span ends once.
func TestTransportRace(t *testing.T) {
	exp := tracetest.NewInMemoryExporter()
	tr := WithExporter(exp, "app")
	defer func() { _ = tr.Shutdown() }()
	ctx, root := tr.Root(t.Context(), "round")
	body := io.NopCloser(strings.NewReader(strings.Repeat("x", 1<<16)))
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, "http://peer.example/x", http.NoBody)
	resp, _ := Transport(&fakeBase{resp: &http.Response{StatusCode: http.StatusOK, Body: body}}, "peer").RoundTrip(req)
	var wg sync.WaitGroup
	wg.Go(func() { _, _ = io.Copy(io.Discard, resp.Body) })
	wg.Go(func() { _ = resp.Body.Close() })
	wg.Wait()
	root.End()
	_ = tr.Flush()
	if n := len(exp.GetSpans()); n != 2 {
		t.Errorf("%d spans", n)
	}
}

// TestTransportLeavesTraceparent: a traceparent already on the request goes through as it came; none is added.
func TestTransportLeavesTraceparent(t *testing.T) {
	var seen string
	rt := roundTripFunc(func(r *http.Request) (*http.Response, error) {
		seen = r.Header.Get("Traceparent")
		return &http.Response{StatusCode: http.StatusOK, Body: http.NoBody}, nil
	})
	tr := WithExporter(tracetest.NewInMemoryExporter(), "app")
	defer func() { _ = tr.Shutdown() }()
	ctx, root := tr.Root(t.Context(), "round")
	defer root.End()
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, "http://peer.example/x", http.NoBody)
	_, _ = Transport(rt, "peer").RoundTrip(req) //nolint:bodyclose // a fake body or none
	if seen != "" {
		t.Errorf("a traceparent was added: %q", seen)
	}
	req.Header.Set("Traceparent", "00-0af7651916cd43dd8448eb211c80319c-b7ad6b7169203331-01")
	_, _ = Transport(rt, "peer").RoundTrip(req) //nolint:bodyclose // a fake body or none
	if seen != "00-0af7651916cd43dd8448eb211c80319c-b7ad6b7169203331-01" {
		t.Errorf("a traceparent was changed: %q", seen)
	}
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }
