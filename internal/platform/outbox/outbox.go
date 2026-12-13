// Package outbox is the transactional outbox: the write API a context uses
// inside its domain transaction, and the Relay that publishes what was written.
//
// A context never writes to Kafka from a domain transaction (that would be a dual
// write). It calls Add with its open transaction, so the domain change and the
// event commit or roll back together, and the relay (cmd/outbox-relay) delivers
// the event to Kafka afterwards, at least once.
//
// Ordering: the relay publishes in id order and a single relay holds an advisory
// lock, so rows for one key are published in id order. Ids are allocated at
// insert time, not commit time, so for two rows with the same key to be
// committed in id order a writer must insert its outbox row after changing the
// keyed entity's own row in the same transaction (for a case event, after the
// write to the case): that row lock serialises writers for the key. Rows with
// different keys have no order between them, which is all Kafka promises anyway.
package outbox

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/TheJacobRoberts/casefile/internal/platform/db/sqlc"
)

// Message is one event to publish: the record's topic, key, value and optional
// string headers.
type Message struct {
	TenantID string
	Topic    string
	Key      string
	Payload  []byte
	Headers  map[string]string
}

// Add inserts m into the outbox using db, which must be the caller's open
// domain transaction, and returns the row's id.
func Add(ctx context.Context, db sqlc.DBTX, m Message) (int64, error) {
	var headers []byte
	if len(m.Headers) > 0 {
		var err error
		if headers, err = json.Marshal(m.Headers); err != nil {
			return 0, fmt.Errorf("marshal outbox headers: %w", err)
		}
	}
	id, err := sqlc.New(db).InsertOutbox(ctx, sqlc.InsertOutboxParams{
		TenantID: m.TenantID, Topic: m.Topic, Key: m.Key, Payload: m.Payload, Headers: headers,
	})
	if err != nil {
		return 0, fmt.Errorf("insert outbox row: %w", err)
	}
	return id, nil
}
