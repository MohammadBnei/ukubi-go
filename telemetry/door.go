package telemetry

// The door: what may leave the process is decided here, in one place, around the exporter, whoever made the span.
//
// A span made by a library (otelhttp, otelconnect, otelgrpc: told by its instrumentation scope) keeps only the
// attributes on libraryKeys, the same on its events and links. The libraries record more with each release (the query
// string, the caller's address, headers), and nobody asked for it, so the list says what is wanted and the rest never
// leaves. A span an app makes keeps every attribute it set, since it chose them, but not the text of a failure: a
// status description is replaced by the span's error.type (or "error"), and an exception event keeps its type alone.
// An outside caller's tracestate is cleared on a link, and on the span and its parent.

import (
	"context"
	"strconv"
	"strings"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	"go.opentelemetry.io/otel/trace"
)

type door struct{ next sdktrace.SpanExporter }

func (d door) ExportSpans(ctx context.Context, spans []sdktrace.ReadOnlySpan) error {
	out := make([]sdktrace.ReadOnlySpan, len(spans))
	for i, s := range spans {
		out[i] = clean(s)
	}
	return d.next.ExportSpans(ctx, out)
}

func (d door) Shutdown(ctx context.Context) error { return d.next.Shutdown(ctx) }

// isLibrary is whether a scope is a library's: an instrumentation scope is its module path, whose first element has a dot
// (go.opentelemetry.io/..., connectrpc.com/...). An app names its own tracer without one ("ukubi-game").
func isLibrary(scope string) bool {
	first, _, _ := strings.Cut(scope, "/")
	return strings.Contains(first, ".")
}

// libraryKeys are the attributes a library's span may carry out: the route, the method, the answer, the sizes, the RPC and
// the kind of failure. Not on it: the path and query, the user agent, any address or port, any header, any message text.
func libraryKeys(k attribute.Key) bool {
	switch k {
	case "http.request.method", "http.response.status_code", "http.route", "http.request.body.size", "http.response.body.size",
		"url.scheme", "network.protocol.name", "network.protocol.version", "error.type",
		"rpc.system", "rpc.service", "rpc.method", "rpc.grpc.status_code", "rpc.connect_rpc.error_code",
		"rpc.system.name", "rpc.response.status_code", "rpc.status_code", // the names of the pinned otelconnect v0.12 (response.status_code) and otelgrpc v0.73 (status_code)
		"rpc.message.type", "rpc.message.id", "rpc.message.uncompressed_size", "rpc.message.compressed_size",
		"message.type", "message.id", "message.uncompressed_size", "message.compressed_size":
		return true
	}
	return false
}

func only(attrs []attribute.KeyValue) []attribute.KeyValue {
	out := make([]attribute.KeyValue, 0, len(attrs))
	for _, a := range attrs {
		if libraryKeys(a.Key) {
			out = append(out, a)
		}
	}
	return out
}

func clean(ro sdktrace.ReadOnlySpan) sdktrace.ReadOnlySpan {
	s := tracetest.SpanStubFromReadOnlySpan(ro)
	lib := isLibrary(s.InstrumentationScope.Name)
	if lib {
		s.Attributes = only(s.Attributes)
	}
	s.Attributes = tidy(s.Attributes)
	for i, e := range s.Events {
		switch {
		case lib:
			s.Events[i].Attributes = only(e.Attributes)
		case e.Name == "exception":
			keep := []attribute.KeyValue{}
			for _, a := range e.Attributes {
				if a.Key == "exception.type" {
					keep = append(keep, a)
				}
			}
			s.Events[i].Attributes = keep
		}
	}
	s.SpanContext = s.SpanContext.WithTraceState(trace.TraceState{})
	s.Parent = s.Parent.WithTraceState(trace.TraceState{})
	for i, l := range s.Links {
		s.Links[i].SpanContext = l.SpanContext.WithTraceState(trace.TraceState{})
		if lib {
			s.Links[i].Attributes = only(l.Attributes)
		}
	}
	if s.Status.Code == codes.Error {
		s.Status.Description = classOf(s.Attributes)
	} else {
		s.Status.Description = ""
	}
	return s.Snapshot()
}

// tidy is attrs with an error.type that is no short identifier made "error": it is a class, and an app can put any text in it.
func tidy(attrs []attribute.KeyValue) []attribute.KeyValue {
	for i, a := range attrs {
		if a.Key == "error.type" && !shortClass(text(a.Value)) {
			attrs[i] = attribute.String("error.type", "error")
		}
	}
	return attrs
}

// classOf is a failed span's class: its error.type, else the RPC's status code, else "error". Only a short identifier is
// trusted (an app can put any text in error.type); anything else is "error".
func classOf(attrs []attribute.KeyValue) string {
	var rpc string
	for _, a := range attrs {
		switch a.Key {
		case "error.type":
			if c := text(a.Value); shortClass(c) {
				return c
			}
			return "error"
		case "rpc.response.status_code", "rpc.status_code", "rpc.grpc.status_code", "rpc.connect_rpc.error_code":
			if c := text(a.Value); shortClass(c) {
				rpc = c
			}
		}
	}
	if rpc != "" {
		return rpc
	}
	return "error"
}

// text is a value as a string: a string, or an integer (a status code).
func text(v attribute.Value) string {
	if v.Type() == attribute.INT64 {
		return strconv.FormatInt(v.AsInt64(), 10)
	}
	return v.AsString()
}

func shortClass(c string) bool {
	if c == "" || len(c) > 32 {
		return false
	}
	for _, r := range c {
		if (r < 'a' || r > 'z') && (r < 'A' || r > 'Z') && (r < '0' || r > '9') && r != '_' && r != '.' && r != '-' {
			return false
		}
	}
	return true
}
