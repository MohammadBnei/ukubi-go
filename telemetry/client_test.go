package telemetry

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	"go.opentelemetry.io/otel/trace"
)

var testAttr = attribute.String("round", "x")

const (
	secretQuery = "token=s3cr3t-query-value"
	secretBear  = "Bearer s3cr3t-bearer-token"
)

// dump is every string an exported span holds: names, attributes, status, events, links, scope.
func dump(spans tracetest.SpanStubs) string {
	var b strings.Builder
	for _, s := range spans {
		fmt.Fprintf(&b, "%v\n", s)
	}
	return b.String()
}

// TestTransport: one client span per call, named by peer and op, with the method, status and sizes; a secret in the
// query or the Authorization header, an error that holds the URL: none of it reaches an exported span, and no
// traceparent leaves.
func TestTransport(t *testing.T) {
	exp := tracetest.NewInMemoryExporter()
	tr := WithExporter(exp, "game")
	defer func() { _ = tr.Shutdown() }()
	var sent http.Header
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		sent = r.Header.Clone()
		if r.URL.Path == "/bad" {
			http.Error(w, "no", http.StatusBadGateway)
			return
		}
		_, _ = w.Write([]byte("hello"))
	}))
	defer srv.Close()
	hc := &http.Client{Transport: Transport(nil, "forgejo", WithOp(func(r *http.Request) string {
		if r.URL.Path == "/bad" {
			return "bad"
		}
		return "list pulls"
	}))}
	// a parent in ctx: each call is its child
	ctx, parent := tr.tp.Tracer("t").Start(context.Background(), "parent")
	get := func(path string) {
		req, _ := http.NewRequestWithContext(ctx, http.MethodGet, srv.URL+path+"?"+secretQuery, http.NoBody)
		req.Header.Set("Authorization", secretBear)
		resp, err := hc.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		_, _ = io.Copy(io.Discard, resp.Body)
		_ = resp.Body.Close()
	}
	get("/ok")
	if sent.Get("Traceparent") != "" || sent.Get("Tracestate") != "" || sent.Get("Baggage") != "" {
		t.Errorf("a trace header left: %v", sent)
	}
	get("/bad")
	if sent.Get("Traceparent") != "" || sent.Get("Tracestate") != "" || sent.Get("Baggage") != "" {
		t.Errorf("a trace header left: %v", sent)
	}
	// a refused connection: the error text holds the URL with its query
	srv2 := httptest.NewServer(nil)
	dead := srv2.URL
	srv2.Close()
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, dead+"/x?"+secretQuery, http.NoBody)
	if resp, err := hc.Do(req); err == nil || !strings.Contains(err.Error(), "s3cr3t-query-value") {
		t.Fatalf("the control: the error should hold the query, got %v", err)
	} else if resp != nil {
		_ = resp.Body.Close()
	}
	parent.End()
	_ = tr.Flush()
	spans := exp.GetSpans()
	if len(spans) != 4 {
		t.Fatalf("%d spans, want 4: %s", len(spans), dump(spans))
	}
	for _, s := range spans {
		for _, bad := range []string{"s3cr3t", "127.0.0.1", "token="} {
			if strings.Contains(fmt.Sprint(s), bad) {
				t.Errorf("span %q holds %q: %v", s.Name, bad, s)
			}
		}
	}
	ok, bad, down := spans[0], spans[1], spans[2]
	if ok.Name != "forgejo list pulls" || ok.SpanKind != trace.SpanKindClient || ok.Parent.SpanID() != parent.SpanContext().SpanID() {
		t.Errorf("ok span: %q kind %v parent %v", ok.Name, ok.SpanKind, ok.Parent)
	}
	attrs := map[string]string{}
	for _, a := range ok.Attributes {
		attrs[string(a.Key)] = a.Value.String()
	}
	if attrs["http.response.status_code"] != "200" || attrs["http.response.body.size"] != "5" || attrs["peer.service"] != "forgejo" {
		t.Errorf("ok attributes: %v", attrs)
	}
	if bad.Name != "forgejo bad" || bad.Status.Code != 1 || bad.Status.Description != "http_502" {
		t.Errorf("bad span: %q %v", bad.Name, bad.Status)
	}
	if down.Name != "forgejo list pulls" || down.Status.Code != 1 || down.Status.Description != "transport" {
		t.Errorf("down span: %q %v", down.Name, down.Status)
	}
}

// TestTransportOff: with no recording span in the request's context the call goes through and makes no span; Root
// without tracing holds none either.
func TestTransportOff(t *testing.T) {
	exp := tracetest.NewInMemoryExporter()
	tr := WithExporter(exp, "game")
	srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	defer srv.Close()
	hc := &http.Client{Transport: Transport(nil, "x")}
	resp, err := hc.Get(srv.URL) //nolint:noctx // no span in ctx is the case
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	_ = tr.Flush()
	if n := len(exp.GetSpans()); n != 0 {
		t.Errorf("%d spans without a parent", n)
	}
	for _, off := range []*Tracing{nil, {}} {
		ctx, sp := off.Root(context.Background(), "round")
		if sp.IsRecording() || trace.SpanContextFromContext(ctx).IsValid() {
			t.Error("a span with tracing off")
		}
		sp.End()
	}
}

// TestRoot: a root starts a new trace even under a request's span, and its children hang under it.
func TestRoot(t *testing.T) {
	exp := tracetest.NewInMemoryExporter()
	tr := WithExporter(exp, "game")
	defer func() { _ = tr.Shutdown() }()
	reqCtx, req := tr.tp.Tracer("t").Start(context.Background(), "GET /x")
	ctx, root := tr.Root(reqCtx, "round", testAttr)
	_, child := tr.tp.Tracer("t").Start(ctx, "child")
	child.End()
	root.End()
	req.End()
	_ = tr.Flush()
	by := map[string]tracetest.SpanStub{}
	for _, s := range exp.GetSpans() {
		by[s.Name] = s
	}
	if by["round"].Parent.IsValid() || by["round"].SpanContext.TraceID() == by["GET /x"].SpanContext.TraceID() {
		t.Error("the root has a parent or shares the request's trace")
	}
	if by["child"].Parent.SpanID() != by["round"].SpanContext.SpanID() || len(by["round"].Attributes) != 1 {
		t.Errorf("child %v, root attributes %v", by["child"].Parent, by["round"].Attributes)
	}
}
