package respond

import (
	"context"
	"net/http"
	"net/http/httptest"
	"reflect"
	"testing"
)

type tracedBody struct {
	Name string `json:"name"`
}

// write answers with respond.JSON and returns what the client received.
func write(ctx context.Context, status int, v any) (code int, header http.Header, body string) {
	rec := httptest.NewRecorder()
	JSON(ctx, rec, status, v)
	return rec.Code, rec.Header(), rec.Body.String()
}

// A trace in the context changes nothing a client receives.
func TestJSONWritesTheSameWithAndWithoutATrace(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		status int
		v      any
	}{
		{"struct", http.StatusOK, tracedBody{Name: "a"}},
		{"pointer", http.StatusCreated, &tracedBody{Name: "b"}},
		{"nil pointer", http.StatusOK, (*tracedBody)(nil)},
		{"error envelope", http.StatusUnprocessableEntity, ErrorBody{Error: ErrorDetail{Code: "c", Message: "m"}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			plainCode, plainHeader, plainBody := write(context.Background(), tc.status, tc.v)
			code, header, body := write(WithTrace(context.Background(), &Trace{}), tc.status, tc.v)
			if code != plainCode || body != plainBody || !reflect.DeepEqual(header, plainHeader) {
				t.Errorf("with trace: %d %v %q, without: %d %v %q", code, header, body, plainCode, plainHeader, plainBody)
			}
		})
	}
}

func TestJSONRecordsOnlySuccessBodiesIntoATrace(t *testing.T) {
	t.Parallel()
	trace := &Trace{}
	ctx := WithTrace(context.Background(), trace)
	write(ctx, http.StatusOK, tracedBody{})
	write(ctx, http.StatusCreated, &tracedBody{})
	write(ctx, http.StatusBadRequest, ErrorBody{})
	want := []reflect.Type{reflect.TypeFor[tracedBody](), reflect.TypeFor[*tracedBody]()}
	if got := trace.Wrote(); !reflect.DeepEqual(got, want) {
		t.Errorf("wrote %v, want %v (error bodies are not recorded)", got, want)
	}
	if got := trace.Decoded(); len(got) != 0 {
		t.Errorf("decoded %v, want none", got)
	}
}

// Without a trace in the context nothing is recorded, and nothing panics.
func TestNoTraceRecordsNothing(t *testing.T) {
	t.Parallel()
	write(context.Background(), http.StatusOK, tracedBody{})
	TraceDecoded(context.Background(), &tracedBody{})
	// A trace that was never attached to the context stays empty.
	trace := &Trace{}
	write(context.Background(), http.StatusOK, tracedBody{})
	TraceDecoded(context.Background(), &tracedBody{})
	if len(trace.Wrote()) != 0 || len(trace.Decoded()) != 0 {
		t.Errorf("unattached trace recorded %v / %v", trace.Wrote(), trace.Decoded())
	}
}

func TestTraceDecodedRecordsThePointee(t *testing.T) {
	t.Parallel()
	trace := &Trace{}
	ctx := WithTrace(context.Background(), trace)
	TraceDecoded(ctx, &tracedBody{})
	want := []reflect.Type{reflect.TypeFor[tracedBody]()}
	if got := trace.Decoded(); !reflect.DeepEqual(got, want) {
		t.Errorf("decoded %v, want %v", got, want)
	}
}
