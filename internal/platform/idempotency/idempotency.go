// Package idempotency stores the response to a request under a tenant-scoped
// idempotency key, so a retry can be answered without repeating its effect.
package idempotency

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/feature/dynamodb/expression"
	"github.com/aws/aws-sdk-go-v2/service/dynamodb"
	"github.com/aws/aws-sdk-go-v2/service/dynamodb/types"
)

// Table layout. TTLAttribute holds the expiry as epoch seconds, which is the
// format DynamoDB TTL requires.
const (
	HashKey      = "pk"
	TTLAttribute = "expires_at"
)

// Status is the state of a stored key.
type Status string

const (
	// Pending means the key is reserved and a publish was attempted or is in
	// flight; its outcome is unknown, so it is never replayed.
	Pending Status = "pending"
	// Complete means the publish succeeded and the result may be replayed.
	Complete Status = "complete"
)

// Record is what is remembered about a request. The result fields are
// protocol-neutral so every transport can build its own response.
type Record struct {
	// RequestHash fingerprints the request payload, to detect key reuse with a
	// different payload.
	RequestHash string
	// EventID is the identity the event is (or was) published under.
	EventID   string
	AccountID string
	Status    Status
}

// Store reserves keys and records their results, by (tenant, key).
type Store interface {
	// Get returns the live record for the key, or nil if there is none.
	Get(ctx context.Context, tenant, key string) (*Record, error)
	// Reserve atomically stores rec as Pending if no live record exists and
	// returns (nil, nil). If one exists it stores nothing and returns it.
	Reserve(ctx context.Context, tenant, key string, rec Record) (*Record, error)
	// Complete marks the key's record Complete, only if it still exists with
	// the same request hash.
	Complete(ctx context.Context, tenant, key, requestHash string) error
}

// DynamoStore is a Store backed by a DynamoDB table.
type DynamoStore struct {
	client *dynamodb.Client
	table  string
	ttl    time.Duration
	now    func() time.Time
}

// NewDynamoStore returns a store whose records expire ttl after they are written.
func NewDynamoStore(client *dynamodb.Client, table string, ttl time.Duration) *DynamoStore {
	return &DynamoStore{client: client, table: table, ttl: ttl, now: time.Now}
}

func itemKey(tenant, key string) string { return tenant + "#" + key }

// Get implements Store. DynamoDB deletes expired items lazily (up to days
// late), so an item past its expiry is treated as absent.
func (s *DynamoStore) Get(ctx context.Context, tenant, key string) (*Record, error) {
	out, err := s.client.GetItem(ctx, &dynamodb.GetItemInput{
		TableName:      aws.String(s.table),
		ConsistentRead: aws.Bool(true),
		Key:            map[string]types.AttributeValue{HashKey: &types.AttributeValueMemberS{Value: itemKey(tenant, key)}},
	})
	if err != nil {
		return nil, fmt.Errorf("get idempotency key: %w", err)
	}
	if len(out.Item) == 0 {
		return nil, nil
	}
	exp, err := numberAttr(out.Item, TTLAttribute)
	if err != nil {
		return nil, err
	}
	if exp <= s.now().Unix() {
		return nil, nil
	}
	rec := &Record{
		RequestHash: stringAttr(out.Item, "request_hash"),
		EventID:     stringAttr(out.Item, "event_id"),
		AccountID:   stringAttr(out.Item, "account_id"),
		Status:      Status(stringAttr(out.Item, "status")),
	}
	if rec.RequestHash == "" || rec.EventID == "" || (rec.Status != Pending && rec.Status != Complete) {
		return nil, errors.New("idempotency item is malformed")
	}
	return rec, nil
}

// Reserve implements Store.
func (s *DynamoStore) Reserve(ctx context.Context, tenant, key string, rec Record) (*Record, error) {
	now := s.now()
	cond := expression.Or(
		expression.AttributeNotExists(expression.Name(HashKey)),
		expression.Name(TTLAttribute).LessThanEqual(expression.Value(now.Unix())),
	)
	expr, err := expression.NewBuilder().WithCondition(cond).Build()
	if err != nil {
		return nil, fmt.Errorf("build condition: %w", err)
	}
	_, err = s.client.PutItem(ctx, &dynamodb.PutItemInput{
		TableName: aws.String(s.table),
		Item: map[string]types.AttributeValue{
			HashKey:        &types.AttributeValueMemberS{Value: itemKey(tenant, key)},
			"request_hash": &types.AttributeValueMemberS{Value: rec.RequestHash},
			"event_id":     &types.AttributeValueMemberS{Value: rec.EventID},
			"account_id":   &types.AttributeValueMemberS{Value: rec.AccountID},
			"status":       &types.AttributeValueMemberS{Value: string(Pending)},
			TTLAttribute:   &types.AttributeValueMemberN{Value: strconv.FormatInt(now.Add(s.ttl).Unix(), 10)},
		},
		ConditionExpression:       expr.Condition(),
		ExpressionAttributeNames:  expr.Names(),
		ExpressionAttributeValues: expr.Values(),
	})
	var failed *types.ConditionalCheckFailedException
	if errors.As(err, &failed) {
		existing, gerr := s.Get(ctx, tenant, key)
		if gerr != nil {
			return nil, gerr
		}
		if existing == nil {
			return nil, errors.New("idempotency key expired during reservation; retry")
		}
		return existing, nil
	}
	if err != nil {
		return nil, fmt.Errorf("reserve idempotency key: %w", err)
	}
	return nil, nil
}

// Complete implements Store.
func (s *DynamoStore) Complete(ctx context.Context, tenant, key, requestHash string) error {
	_, err := s.client.UpdateItem(ctx, &dynamodb.UpdateItemInput{
		TableName:                aws.String(s.table),
		Key:                      map[string]types.AttributeValue{HashKey: &types.AttributeValueMemberS{Value: itemKey(tenant, key)}},
		UpdateExpression:         aws.String("SET #s = :c"),
		ConditionExpression:      aws.String("attribute_exists(" + HashKey + ") AND request_hash = :h"),
		ExpressionAttributeNames: map[string]string{"#s": "status"},
		ExpressionAttributeValues: map[string]types.AttributeValue{
			":c": &types.AttributeValueMemberS{Value: string(Complete)},
			":h": &types.AttributeValueMemberS{Value: requestHash},
		},
	})
	if err != nil {
		return fmt.Errorf("complete idempotency key: %w", err)
	}
	return nil
}

func stringAttr(item map[string]types.AttributeValue, name string) string {
	v, _ := item[name].(*types.AttributeValueMemberS)
	if v == nil {
		return ""
	}
	return v.Value
}

func numberAttr(item map[string]types.AttributeValue, name string) (int64, error) {
	n, ok := item[name].(*types.AttributeValueMemberN)
	if !ok {
		return 0, fmt.Errorf("idempotency item has no numeric %s", name)
	}
	v, err := strconv.ParseInt(n.Value, 10, 64)
	if err != nil {
		return 0, fmt.Errorf("idempotency item %s: %w", name, err)
	}
	return v, nil
}
