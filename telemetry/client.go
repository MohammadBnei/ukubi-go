package telemetry

// Spans an app starts itself: a root for background work, and one client span per outbound HTTP call.
// Neither sends a traceparent to anyone. Propagating a trace to another service needs a trust decision (who may be
// told our ids, and whose ids we may believe), made after the gate; it comes later as an explicit ClientOption, and
// until then a callee starts its own trace.

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"strconv"
	"sync/atomic"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/trace"
)

const tracerName = "ukubi-go/telemetry" // no dot in its first element: the door takes it for an app's, whose own attributes stay

// Root starts a span that has no parent, for work no request started (a refresh loop, a poll, a watcher): a new trace,
// whatever span ctx holds, with ctx's other values kept. The caller ends the span. Spans started under the returned
// ctx are its children. Without tracing it costs nothing: the span records nothing, and ctx holds no span at all, so
// a request's span is never the parent of background work that outlives it.
func (t *Tracing) Root(ctx context.Context, name string, attrs ...attribute.KeyValue) (context.Context, trace.Span) {
	if t == nil || t.tp == nil {
		return trace.ContextWithSpan(ctx, trace.SpanFromContext(context.Background())), trace.SpanFromContext(context.Background())
	}
	return t.tp.Tracer(tracerName).Start(ctx, name, trace.WithNewRoot(), trace.WithAttributes(attrs...)) //nolint:spancheck // the caller ends it
}

// ClientOption shapes Transport; a later one can ask for the trace to be propagated, which is off today.
type ClientOption func(*client)

// WithOp names what kind of question a request is, such as "list pods" or "search issues": a fixed phrase per route,
// never taken from the URL, since a query string, an id or a name in a path is data. The span is named peer + " " +
// op. Without it the op is the method. For a Connect client the procedure path is a fine op (it holds no data).
func WithOp(op func(*http.Request) string) ClientOption { return func(c *client) { c.op = op } }

type client struct {
	next http.RoundTripper
	peer string
	op   func(*http.Request) string
}

// Transport is base with one client span per call, named by whom it asks (peer, a fixed name such as "forgejo") and
// the kind of question (WithOp). The span holds the method, the peer, the status, the body sizes and, on a failure,
// the error's class: never the URL, the query, a header or the error's text, which can hold any of them. A nil base is
// http.DefaultTransport. Use it as an http.Client's Transport, also for a Connect client's.
//
// The span is a child of the span in the request's context, from that span's provider, so the transport needs no
// Tracing and an app builds its clients once, wherever it likes. A call whose context holds no recording span (tracing
// off, an unsampled trace, or background work that has no Root) makes no span and no trace of its own.
//
// It ends when the response body is read to its end or closed, so it times the whole answer: a body that is never
// closed never ends its span, and so is never exported. A body that fails midway (the connection cut, the context
// cancelled) ends it failed. A response that upgrades the connection (101) keeps its body's Write. A panic in base ends
// the span failed and goes on. CloseIdleConnections reaches base.
//
// It is a transport, not a gate: a traceparent already on the request (a browser's, through a proxy) is passed on as it
// is, and none is added. Whoever must not pass one on checks it where the request comes in.
func Transport(base http.RoundTripper, peer string, opts ...ClientOption) http.RoundTripper {
	if base == nil {
		base = http.DefaultTransport
	}
	c := &client{next: base, peer: peer}
	for _, o := range opts {
		o(c)
	}
	return c
}

// CloseIdleConnections is base's, so a client whose transport changes (a new certificate) can shut the old connections.
func (c *client) CloseIdleConnections() {
	if x, ok := c.next.(interface{ CloseIdleConnections() }); ok {
		x.CloseIdleConnections()
	}
}

func (c *client) RoundTrip(req *http.Request) (resp *http.Response, err error) {
	parent := trace.SpanFromContext(req.Context())
	if !parent.IsRecording() {
		return c.next.RoundTrip(req)
	}
	op := req.Method
	if c.op != nil {
		op = c.op(req)
	}
	ctx, sp := parent.TracerProvider().Tracer(tracerName).Start(req.Context(), c.peer+" "+op, trace.WithSpanKind(trace.SpanKindClient),
		trace.WithAttributes(attribute.String("http.request.method", req.Method), attribute.String("peer.service", c.peer)))
	if req.ContentLength > 0 {
		sp.SetAttributes(attribute.Int64("http.request.body.size", req.ContentLength))
	}
	returned := false
	defer func() {
		if !returned { // a panic in base: the span is not lost
			failed(sp, "panic")
			sp.End()
		}
	}()
	resp, err = c.next.RoundTrip(req.WithContext(ctx))
	returned = true
	if err != nil {
		failed(sp, errClass(err))
		sp.End()
		return nil, err
	}
	sp.SetAttributes(attribute.Int("http.response.status_code", resp.StatusCode))
	if resp.StatusCode >= 400 {
		failed(sp, "http_"+strconv.Itoa(resp.StatusCode))
	}
	if resp.Body == nil {
		sp.End()
		return resp, nil
	}
	b := &endBody{ReadCloser: resp.Body, sp: sp, ctx: req.Context()}
	if w, ok := resp.Body.(io.Writer); ok {
		resp.Body = &rwBody{endBody: b, w: w}
	} else {
		resp.Body = b
	}
	return resp, nil
}

// failed marks sp as failed with a class and no text: an error's text can hold the URL.
func failed(sp trace.Span, class string) {
	sp.SetAttributes(attribute.String("error.type", class))
	sp.SetStatus(codes.Error, "")
}

func errClass(err error) string {
	var ne net.Error
	switch {
	case errors.Is(err, context.Canceled):
		return "canceled"
	case errors.Is(err, context.DeadlineExceeded), errors.As(err, &ne) && ne.Timeout():
		return "timeout"
	default:
		return "transport"
	}
}

// endBody ends the span once, at the body's end or its close, with the bytes read. Read and Close may be called from
// different goroutines.
type endBody struct {
	io.ReadCloser
	sp    trace.Span
	ctx   context.Context //nolint:containedctx // the request's, to tell a body cut by its cancellation from one the caller dropped
	ended atomic.Bool
	eof   atomic.Bool
	n     atomic.Int64
}

func (b *endBody) Read(p []byte) (int, error) {
	n, err := b.ReadCloser.Read(p)
	b.n.Add(int64(n))
	switch {
	case err == nil:
	case errors.Is(err, io.EOF):
		b.eof.Store(true)
		b.end("")
	default:
		b.end(errClass(err))
	}
	return n, err
}

func (b *endBody) Close() error {
	err := b.ReadCloser.Close()
	class := ""
	if !b.eof.Load() && b.ctx.Err() != nil { // closed before the end by a cancelled or expired request: not a success
		class = errClass(b.ctx.Err())
	}
	b.end(class)
	return err
}

func (b *endBody) end(class string) {
	if !b.ended.CompareAndSwap(false, true) {
		return
	}
	b.sp.SetAttributes(attribute.Int64("http.response.body.size", b.n.Load()))
	if class != "" {
		failed(b.sp, class)
	}
	b.sp.End()
}

// rwBody is endBody over a body that can be written to (the connection of an upgraded response).
type rwBody struct {
	*endBody
	w io.Writer
}

func (b *rwBody) Write(p []byte) (int, error) { return b.w.Write(p) }
