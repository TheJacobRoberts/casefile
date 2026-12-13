package seed

import (
	"context"
	"time"

	"github.com/TheJacobRoberts/casefile/internal/platform/kafka"
)

// MalformedWarning explains what PublishMalformed does to the stack.
const MalformedWarning = `WARNING: publishing a malformed event straight to payments.events.
Until the dead-letter topic exists (ticket #20) the scorer cannot skip it: it
retries that record forever, never commits it, and every payment behind it
stays unscored while consumer lag grows. This is deliberate (the poison-message
drill), but it breaks the stack you run it against.
Recover locally with: make down   (removes the volumes, then make up for a clean stack)`

// PublishMalformed writes one record that is not a valid PaymentEvent protobuf
// to topic. It is the only place the seed tool bypasses the ingest API.
func PublishMalformed(ctx context.Context, brokers []string, topic string) error {
	if err := kafka.EnsureTopic(ctx, brokers, topic, 6); err != nil {
		return err
	}
	p, err := kafka.NewProducer(brokers, topic, 10*time.Second)
	if err != nil {
		return err
	}
	defer p.Close()
	return p.Publish(ctx, []byte("seed-malformed"), []byte("\xff\xff seed: not a protobuf payment event"))
}
