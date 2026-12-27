package telemetry

// Quiet roots: background rounds (a refresh every half minute) are most spans and say the same each time. A quiet root's
// trace is held until the root ends, then passed on if the round failed in a way the last ones had not, was slow, or is one
// in Every. Deciding at the end keeps what is wanted (the failed, the slow) and drops the rest.
//
// A round has a fixed name: the table of names is bounded, and a round is told from the last of its name. A round is
// failed when its root failed or any of its children did, and its failures are the root's class and each failed child's
// name and class (never a text: a port or an id in it would make every failure new). The failures of a name are
// remembered, a small set, until a round of it succeeds.
//
// The hold is bounded: at most maxHeld traces of at most maxSpans spans each. A trace older than maxAge is slow by
// definition, and is passed on as it is when it is let go. Past the other bounds the trace (or span) is dropped, and one
// WARN line a hour says how many (Dropped counts them too).

import (
	"context"
	"log/slog"
	"sync"
	"sync/atomic"
	"time"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/trace"
)

const (
	maxHeld  = 64               // quiet traces held at once
	maxSpans = 256              // spans held for one trace
	maxAge   = 10 * time.Minute // a root that never ended
	maxNames = 64               // round names told apart
	maxFails = 16               // failures remembered for one name
	maxFate  = 512              // trace ids whose later spans are passed or dropped as the trace was
	warnEach = time.Hour        // at most one WARN line for what was dropped
)

// Keep says which quiet rounds are passed on besides a new kind of failure: one in Every (the first, then each Every-th,
// failed or not; 0: none) and any that took Slow or more (0: none).
type Keep struct {
	Every int
	Slow  time.Duration
}

// QuietRoot is Root for a round that repeats: its trace is held until the root ends and passed on if it was one in
// keep.Every, took keep.Slow or more, or failed differently from the last rounds of the same name. The name must be fixed
// (no id or address in it). Without tracing it is Root's no-op.
func (t *Tracing) QuietRoot(ctx context.Context, name string, keep Keep, attrs ...attribute.KeyValue) (context.Context, trace.Span) {
	if t == nil || t.tp == nil {
		return t.Root(ctx, name)
	}
	ctx, sp := t.tp.Tracer(tracerName).Start(ctx, name, trace.WithNewRoot(), trace.WithAttributes(attrs...))
	if t.q != nil {
		t.q.hold(sp.SpanContext().TraceID(), keep) // only this trace is held: a span started under the round, in a trace of its own, is not
	}
	return ctx, sp
}

// Dropped is how many quiet traces and spans were dropped at a bound (never for being quiet).
func (t *Tracing) Dropped() int64 {
	if t == nil || t.q == nil {
		return 0
	}
	return t.q.dropped.Load()
}

type round struct {
	keep  Keep
	began time.Time
	spans []sdktrace.ReadOnlySpan // the ended children
	fails map[string]struct{}     // what failed in them: name and class
}

// add holds an ended child, and what failed in it; false: the trace is at its bound.
func (r *round) add(s sdktrace.ReadOnlySpan) bool {
	if len(r.spans) >= maxSpans {
		return false
	}
	r.spans = append(r.spans, s)
	if s.Status().Code == codes.Error && len(r.fails) < maxFails {
		if r.fails == nil {
			r.fails = map[string]struct{}{}
		}
		r.fails[s.Name()+" "+classOf(s.Attributes())] = struct{}{}
	}
	return true
}

type nameState struct {
	n     int
	fails map[string]struct{} // the failures told since the last success
}

// quiet is the span processor in front of the exporter's batcher.
type quiet struct {
	next sdktrace.SpanProcessor

	mu      sync.Mutex
	held    map[trace.TraceID]*round
	fate    map[trace.TraceID]bool // a trace let go: true, passed on; false, dropped. Its later spans follow it.
	ring    [maxFate]trace.TraceID
	ringAt  int
	names   map[string]*nameState
	dropped atomic.Int64
	lost    struct{ traces, spans int64 } // dropped since the last WARN
	warned  time.Time
	age     time.Duration // a round older than this is let go (maxAge; a test's own)
}

func newQuiet(next sdktrace.SpanProcessor) *quiet {
	return &quiet{next: next, held: map[trace.TraceID]*round{}, fate: map[trace.TraceID]bool{}, names: map[string]*nameState{}, age: maxAge}
}

func (q *quiet) OnStart(ctx context.Context, s sdktrace.ReadWriteSpan) { q.next.OnStart(ctx, s) }

// hold registers a trace as a quiet round's, before anything else of it ends.
func (q *quiet) hold(id trace.TraceID, k Keep) {
	q.mu.Lock()
	pass := q.sweep(time.Now())
	if len(q.held) >= maxHeld {
		q.settle(id, false)
		q.lose(1, 0)
	} else {
		q.held[id] = &round{keep: k, began: time.Now()}
	}
	q.mu.Unlock()
	q.send(pass)
}

// sweep lets go of the rounds that never ended, which are slow by definition: it returns their spans to pass on.
func (q *quiet) sweep(now time.Time) (pass []sdktrace.ReadOnlySpan) {
	for id, r := range q.held {
		if now.Sub(r.began) > q.age {
			pass = append(pass, r.spans...)
			delete(q.held, id)
			q.settle(id, true)
		}
	}
	return pass
}

// settle remembers what became of a trace, for its spans that end later.
func (q *quiet) settle(id trace.TraceID, passed bool) {
	delete(q.fate, q.ring[q.ringAt])
	q.ring[q.ringAt], q.ringAt = id, (q.ringAt+1)%maxFate
	q.fate[id] = passed
}

func (q *quiet) lose(traces, spans int64) {
	q.dropped.Add(traces + spans)
	q.lost.traces += traces
	q.lost.spans += spans
}

// warn says what was dropped, once an hour at most; called with q.mu held.
func (q *quiet) warn(now time.Time) {
	if (q.lost.traces > 0 || q.lost.spans > 0) && now.Sub(q.warned) >= warnEach {
		slog.Warn("telemetry: quiet traces dropped at a bound", "traces", q.lost.traces, "spans", q.lost.spans)
		q.lost.traces, q.lost.spans, q.warned = 0, 0, now
	}
}

func (q *quiet) send(spans []sdktrace.ReadOnlySpan) {
	for _, s := range spans {
		q.next.OnEnd(s)
	}
}

func (q *quiet) OnEnd(s sdktrace.ReadOnlySpan) {
	id := s.SpanContext().TraceID()
	q.mu.Lock()
	now := time.Now()
	pass := q.sweep(now)
	r, held := q.held[id]
	switch passed, known := q.fate[id]; {
	case held && s.Parent().IsValid():
		if !r.add(s) {
			q.lose(0, 1)
		}
	case held:
		delete(q.held, id)
		if q.decide(r, s) {
			pass = append(append(pass, r.spans...), s)
		} else {
			q.settle(id, false) // a child that ends after its root follows it: nothing of the trace gets out alone
		}
	case known && !passed: // the trace was dropped: so are its late spans, which are not counted again
	default: // not a quiet round's, or a trace that was passed on
		pass = append(pass, s)
	}
	q.warn(now)
	q.mu.Unlock()
	q.send(pass)
}

// decide is whether a root that ended is passed on. Called with q.mu held.
func (q *quiet) decide(r *round, s sdktrace.ReadOnlySpan) bool {
	st := q.names[s.Name()]
	if st == nil {
		if len(q.names) >= maxNames {
			for k := range q.names { // a name is forgotten to make room: its next round looks like a first
				delete(q.names, k)
				break
			}
		}
		st = &nameState{fails: map[string]struct{}{}}
		q.names[s.Name()] = st
	}
	st.n++
	pass := r.keep.Every > 0 && (st.n-1)%r.keep.Every == 0 || r.keep.Slow > 0 && s.EndTime().Sub(s.StartTime()) >= r.keep.Slow
	failed := map[string]struct{}{}
	for f := range r.fails {
		failed[f] = struct{}{}
	}
	if s.Status().Code == codes.Error {
		failed["root "+classOf(s.Attributes())] = struct{}{}
	}
	if len(failed) == 0 {
		clear(st.fails)
		return pass
	}
	for f := range failed {
		if _, told := st.fails[f]; !told {
			pass = true
			if len(st.fails) >= maxFails {
				clear(st.fails) // too many kinds: begin again, and say them again
			}
			st.fails[f] = struct{}{}
		}
	}
	return pass
}

func (q *quiet) Shutdown(ctx context.Context) error   { return q.next.Shutdown(ctx) }
func (q *quiet) ForceFlush(ctx context.Context) error { return q.next.ForceFlush(ctx) }
