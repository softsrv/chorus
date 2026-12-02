package middleware

import (
	"context"
	"log/slog"
	"net/http"
	"slices"

	"github.com/google/uuid"
)

// requestIDKeyType is an unexported struct used as the context key for request IDs.
// Using a distinct struct type (rather than a typed string) makes collisions with
// other packages impossible, even if they use the same underlying string value.
type requestIDKeyType struct{}

var requestIDKey = requestIDKeyType{}

// RequestID attaches a unique request ID to the context and response header.
func RequestID(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		id, err := uuid.NewV7()
		if err != nil {
			id = uuid.New() // fallback to v4
		}
		requestID := id.String()

		ctx := context.WithValue(r.Context(), requestIDKey, requestID)
		w.Header().Set("X-Request-ID", requestID)
		next.ServeHTTP(w, r.WithContext(ctx))
	})
}

// GetRequestID retrieves the request ID from context.
func GetRequestID(ctx context.Context) string {
	if id, ok := ctx.Value(requestIDKey).(string); ok {
		return id
	}
	return ""
}

// RequestIDLogHandler adds the ID from RequestID to the root of each request
// record. The wrapper owns the root request_id key; callers cannot override it.
func RequestIDLogHandler(next slog.Handler) slog.Handler {
	return requestIDLogHandler{root: next, derived: next}
}

const requestIDLogKey = "request_id"

type requestIDLogHandler struct {
	root, derived slog.Handler
	steps         []logDerivation
	grouped       bool
}

type logDerivation struct {
	group string
	attrs []slog.Attr
}

func (d logDerivation) apply(h slog.Handler) slog.Handler {
	if d.group != "" {
		return h.WithGroup(d.group)
	}
	// A handler is allowed to retain or modify the slice it receives.
	return h.WithAttrs(slices.Clone(d.attrs))
}

func (h requestIDLogHandler) Enabled(ctx context.Context, level slog.Level) bool {
	return h.derived.Enabled(ctx, level)
}

func (h requestIDLogHandler) Handle(ctx context.Context, record slog.Record) error {
	next := h.derived
	if id := GetRequestID(ctx); id != "" {
		// Apply the ID before replaying the logger's groups and attributes.
		next = h.root.WithAttrs([]slog.Attr{slog.String(requestIDLogKey, id)})
		for _, d := range h.steps {
			next = d.apply(next)
		}
	}
	if !h.grouped {
		clean := slog.NewRecord(record.Time, record.Level, record.Message, record.PC)
		record.Attrs(func(attr slog.Attr) bool {
			clean.AddAttrs(rootLogAttr(attr))
			return true
		})
		record = clean
	}
	return next.Handle(ctx, record)
}

func (h requestIDLogHandler) WithAttrs(attrs []slog.Attr) slog.Handler {
	attrs = slices.Clone(attrs)
	if !h.grouped {
		for i, attr := range attrs {
			attrs[i] = rootLogAttr(attr)
		}
	}
	return h.with(logDerivation{attrs: attrs})
}

func (h requestIDLogHandler) WithGroup(name string) slog.Handler {
	// No caller may create a group at the reserved root key either.
	if name == "" || (!h.grouped && name == requestIDLogKey) {
		return h
	}
	h.grouped = true
	return h.with(logDerivation{group: name})
}

func (h requestIDLogHandler) with(d logDerivation) requestIDLogHandler {
	h.steps = append(slices.Clone(h.steps), d)
	h.derived = d.apply(h.derived)
	return h
}

// Unnamed groups inline their keys into the surrounding object. Named groups
// have their own namespace, so only inline groups can introduce a root key.
func rootLogAttr(attr slog.Attr) slog.Attr {
	if attr.Key == requestIDLogKey {
		return slog.Attr{}
	}
	if attr.Key == "" {
		attr.Value = attr.Value.Resolve()
		if attr.Value.Kind() == slog.KindGroup {
			members := slices.Clone(attr.Value.Group())
			for i, member := range members {
				members[i] = rootLogAttr(member)
			}
			attr.Value = slog.GroupValue(members...)
		}
	}
	return attr
}
