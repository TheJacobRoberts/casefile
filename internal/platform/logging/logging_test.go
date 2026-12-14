package logging_test

import (
	"bytes"
	"context"
	"encoding/json"
	"testing"

	"github.com/TheJacobRoberts/casefile/internal/platform/logging"
	"github.com/TheJacobRoberts/casefile/internal/platform/telemetry/testtrace"
	"go.opentelemetry.io/otel"
)

func line(t *testing.T, b *bytes.Buffer) map[string]any {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal(b.Bytes(), &m); err != nil {
		t.Fatalf("log line %q: %v", b.String(), err)
	}
	b.Reset()
	return m
}

func TestLogLinesCarryTraceIDWhenSpanActive(t *testing.T) {
	testtrace.Install(t)
	var buf bytes.Buffer
	log := logging.New(&buf, "svc").With("k", "v")

	ctx, span := otel.Tracer("test").Start(context.Background(), "work")
	log.InfoContext(ctx, "inside")
	got := line(t, &buf)
	if got["trace_id"] != span.SpanContext().TraceID().String() || got["span_id"] != span.SpanContext().SpanID().String() {
		t.Errorf("trace fields = %v/%v, want the span's %v/%v", got["trace_id"], got["span_id"], span.SpanContext().TraceID(), span.SpanContext().SpanID())
	}
	if got["service"] != "svc" || got["k"] != "v" {
		t.Errorf("lost attributes: %v", got)
	}
	span.End()

	log.InfoContext(context.Background(), "outside")
	if got := line(t, &buf); got["trace_id"] != nil || got["span_id"] != nil {
		t.Errorf("trace fields present without a span: %v", got)
	}
}
