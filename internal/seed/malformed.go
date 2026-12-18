package seed

import (
	"context"
	"time"

	"github.com/TheJacobRoberts/casefile/internal/platform/kafka"
)

// MalformedWarning explains what PublishMalformed does to the stack.
const MalformedWarning = `WARNING: publishing a malformed event straight to payments.events.
The scorer and the backoffice consumer cannot parse it. Each moves it to the
dead-letter topic payments.events.dlq (one record per consumer group), commits
past it and carries on, so payments behind it are still processed. The
DeadLetteredRecords alert fires; see docs/runbooks/dead-letter-queue.md to
inspect it and, once the cause is fixed, replay it (a record that is still
malformed is dead-lettered again). This is deliberate (the poison-message drill).`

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
