package respond

import (
	"context"
	"reflect"
	"sync"
)

// Trace records the wire types one request decoded and wrote. It is the
// observation seam the integration tests use to compare each route with its
// declared types; production requests carry no Trace and record nothing.
type Trace struct {
	mu      sync.Mutex
	decoded []reflect.Type
	wrote   []reflect.Type
}

type traceKey struct{}

// WithTrace returns ctx carrying t, so TraceDecoded and JSON record into it.
func WithTrace(ctx context.Context, t *Trace) context.Context {
	return context.WithValue(ctx, traceKey{}, t)
}

func traceFrom(ctx context.Context) *Trace {
	if t, ok := ctx.Value(traceKey{}).(*Trace); ok {
		return t
	}
	return nil
}

// TraceDecoded records the type a request body is decoded into (dst's
// pointee). Without a Trace in ctx it does nothing.
func TraceDecoded(ctx context.Context, dst any) {
	if t := traceFrom(ctx); t != nil {
		t.add(&t.decoded, dst)
	}
}

// wrote records the type of a success body JSON writes. Error statuses
// (400 and above) carry the common envelope and are not recorded.
func wrote(ctx context.Context, status int, v any) {
	if status >= 400 {
		return
	}
	if t := traceFrom(ctx); t != nil {
		t.add(&t.wrote, v)
	}
}

func (t *Trace) add(list *[]reflect.Type, v any) {
	typ := reflect.TypeOf(v)
	if typ != nil && typ.Kind() == reflect.Pointer {
		typ = typ.Elem() // a decode target is &x; record x's type
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	*list = append(*list, typ)
}

// Decoded returns the types decoded so far, in order.
func (t *Trace) Decoded() []reflect.Type {
	t.mu.Lock()
	defer t.mu.Unlock()
	return append([]reflect.Type(nil), t.decoded...)
}

// Wrote returns the success body types written so far, in order.
func (t *Trace) Wrote() []reflect.Type {
	t.mu.Lock()
	defer t.mu.Unlock()
	return append([]reflect.Type(nil), t.wrote...)
}
