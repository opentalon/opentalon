// Package emit is the only writer of session events; a nil Sink or NoOpSink is its only off-switch.
package emit

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"log/slog"

	"github.com/opentalon/opentalon/internal/actor"
)

// Event is one structured session event before persistence.
//
// Producers don't build this directly — Emit<Type> helpers fill it from
// ctx + a typed args struct. The adapter in cmd/opentalon converts to
// store.SessionEvent before Submit.
//
// ID is generated producer-side by send() so the value is available to
// callers (via the helper return value) before the row hits the store.
// The store accepts a pre-populated ID and skips its own generation; the
// duplicated generator there is the fallback for any caller that builds
// SessionEvent directly without going through emit.
type Event struct {
	ID         string
	SessionID  string
	GroupID    string
	EventType  string
	ParentID   string
	DurationMS int64
	Payload    json.RawMessage
}

// Sink receives one structured event from a producer. Implementations
// must not block: producers call Emit on the orchestrator hot path, and
// the production implementation is an async buffered writer that drops
// on overflow rather than back-pressuring.
type Sink interface {
	Emit(ctx context.Context, evt Event)
}

// NoOpSink discards every event. Use it as the zero-value default in
// tests or in code paths that have no state store configured.
type NoOpSink struct{}

// Emit satisfies Sink.
func (NoOpSink) Emit(context.Context, Event) {}

// MultiSink fans one event out to several sinks in registration order. It
// adds no buffering of its own — each child's Emit must honour the Sink
// contract and not block (the production children are async buffered
// writers that drop on overflow). Used to tee the single event stream to
// both the persistent writer and an out-of-process consumer (the event
// webhook) without either sink knowing the other exists.
//
// A nil child is skipped, so callers can compose without nil-guarding.
// Note: MultiSink is not itself a NoOpSink, so wrapping the store adapter
// in one forfeits send()'s pre-marshal NoOpSink short-circuit — that is
// fine, since a MultiSink is only constructed when a real second consumer
// (a configured webhook) is present and the payload has to be marshalled
// for it regardless.
type MultiSink []Sink

// Emit forwards evt to every non-nil child sink.
func (m MultiSink) Emit(ctx context.Context, evt Event) {
	for _, s := range m {
		if s == nil {
			continue
		}
		s.Emit(ctx, evt)
	}
}

// ----- parent-event context carrier -----

type parentEventIDKey struct{}

// WithParent returns a context that carries parentEventID as the parent
// of any event emitted with it.
//
// Pattern: at a logical boundary (tool dispatch, compaction, …) the
// caller captures the event_id it just emitted via Emit<Type> and wraps
// the ctx with WithParent before passing it deeper. Helpers further down
// the stack auto-populate Event.ParentID from this slot.
//
// Empty parentEventID is a no-op — the original context is returned
// unchanged.
func WithParent(ctx context.Context, parentEventID string) context.Context {
	if parentEventID == "" {
		return ctx
	}
	return context.WithValue(ctx, parentEventIDKey{}, parentEventID)
}

// ParentID returns the parent event_id stored on ctx, or "" when none.
func ParentID(ctx context.Context) string {
	if ctx == nil {
		return ""
	}
	v := ctx.Value(parentEventIDKey{})
	if v == nil {
		return ""
	}
	s, _ := v.(string)
	return s
}

// ----- internal helper shared by every Emit<Type> -----

// send marshals payload, stamps the canonical fields from ctx, and
// hands the resulting Event to sink.Emit. Returns the generated event
// id so callers can chain it as parent on subsequent emits via
// WithParent(ctx, id). Returns "" if the event was dropped (nil sink,
// NoOpSink, marshal failure, or id generator failure).
//
// A nil sink and the NoOpSink zero-value are silent no-ops, so callers
// don't need to nil-check at every emission site. Short-circuiting
// NoOpSink BEFORE json.Marshal is important: it's the default when the
// orchestrator runs without a state DB, and the hot path emits multiple
// events per LLM turn — we don't want to pay marshalling cost just to
// discard the bytes.
//
// durationMS is split out from payload because the row-level column is
// what analytics queries index — payloads that carry a latency_ms field
// of their own pass the same value here so the column stays in sync.
func send(ctx context.Context, sink Sink, eventType string, payload any, durationMS int64) string {
	return sendWithID(ctx, sink, "", eventType, payload, durationMS)
}

func sendWithID(ctx context.Context, sink Sink, id, eventType string, payload any, durationMS int64) string {
	if sink == nil {
		return ""
	}
	if _, ok := sink.(NoOpSink); ok {
		return ""
	}
	raw, err := json.Marshal(payload)
	if err != nil {
		slog.Warn("session event emit: payload marshal failed",
			"event_type", eventType,
			"error", err,
		)
		return ""
	}
	if id == "" {
		if id, err = NewEventID(); err != nil {
			slog.Warn("session event emit: id generation failed",
				"event_type", eventType,
				"error", err,
			)
			return ""
		}
	}
	sink.Emit(ctx, Event{
		ID:         id,
		SessionID:  actor.SessionID(ctx),
		GroupID:    actor.GroupID(ctx),
		EventType:  eventType,
		ParentID:   ParentID(ctx),
		DurationMS: durationMS,
		Payload:    raw,
	})
	return id
}

// NewEventID returns a 32-char hex id, matching the shape of the
// fallback generator in store.session_events. Generating producer-side
// lets callers thread the id as parent_id on subsequent emits.
func NewEventID() (string, error) {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	return hex.EncodeToString(b[:]), nil
}

// sha256Hex returns the lowercase-hex SHA256 of s. Used by helpers whose
// payload declares a *_sha256 field — keeps the digest computation out
// of caller code so it cannot drift.
func sha256Hex(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])
}
