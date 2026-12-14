package kafka_test

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/twmb/franz-go/pkg/kgo"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/trace"

	"github.com/TheJacobRoberts/casefile/internal/platform/kafka"
	"github.com/TheJacobRoberts/casefile/internal/platform/telemetry/testtrace"
	"github.com/TheJacobRoberts/casefile/internal/platform/testsupport"
)

// The consumer receives the producer's trace context through the record's
// headers: the handler's span context is in the same trace as the caller that
// published, and its consumer span is a child of the producer's publish span.
func TestConsumerContinuesProducersTraceThroughKafkaHeaders(t *testing.T) {
	if testing.Short() {
		t.Skip("integration test needs Docker")
	}
	spans := testtrace.Install(t)
	topic, group := testsupport.Topic("trace.events"), testsupport.Group("trace-group")
	brokers := testsupport.Redpanda(t)
	if err := kafka.EnsureTopic(context.Background(), brokers, topic, 1); err != nil {
		t.Fatal(err)
	}
	prod, err := kafka.NewProducer(brokers, topic, 5*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(prod.Close)

	var (
		mu       sync.Mutex
		received trace.SpanContext
		headers  []kgo.RecordHeader
	)
	run(t, brokers, group, topic, func(ctx context.Context, rec *kgo.Record) error {
		mu.Lock()
		defer mu.Unlock()
		received = trace.SpanContextFromContext(ctx)
		headers = rec.Headers
		return nil
	})

	ctx, root := otel.Tracer("test").Start(context.Background(), "request")
	if err := prod.Publish(ctx, []byte("k"), []byte("v")); err != nil {
		t.Fatal(err)
	}
	root.End()

	eventually(t, "the handler to see a span context", func() bool {
		mu.Lock()
		defer mu.Unlock()
		return received.IsValid()
	})
	mu.Lock()
	defer mu.Unlock()
	if received.TraceID() != root.SpanContext().TraceID() {
		t.Errorf("handler trace id %s, want the producer's %s", received.TraceID(), root.SpanContext().TraceID())
	}
	var hasTraceparent bool
	for _, h := range headers {
		hasTraceparent = hasTraceparent || h.Key == "traceparent"
	}
	if !hasTraceparent {
		t.Error("record has no traceparent header")
	}

	// The consumer span is the handler's span and its parent is the publish span.
	var publish, process string
	var parentOfProcess trace.SpanID
	eventually(t, "the consume span to end", func() bool {
		for _, s := range spans.Ended() {
			switch s.Name() {
			case topic + " publish":
				publish = s.SpanContext().SpanID().String()
			case topic + " process":
				process = s.SpanContext().SpanID().String()
				parentOfProcess = s.Parent().SpanID()
			}
		}
		return publish != "" && process != ""
	})
	if parentOfProcess.String() != publish {
		t.Errorf("consumer span parent %s, want the publish span %s", parentOfProcess, publish)
	}
	if process != received.SpanID().String() {
		t.Errorf("handler ran in span %s, want the consumer span %s", received.SpanID(), process)
	}
}
