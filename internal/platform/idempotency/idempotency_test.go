package idempotency_test

import (
	"context"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/dynamodb"
	"github.com/aws/aws-sdk-go-v2/service/dynamodb/types"

	platformdynamo "github.com/TheJacobRoberts/casefile/internal/platform/dynamodb"
	"github.com/TheJacobRoberts/casefile/internal/platform/idempotency"
	"github.com/TheJacobRoberts/casefile/internal/platform/testsupport"
)

func TestDynamoStore(t *testing.T) {
	if testing.Short() {
		t.Skip("integration test needs Docker")
	}
	ctx := context.Background()
	client := testsupport.DynamoDB(t)
	const table = "idempotency"
	// Creating twice must be safe: every service start does it.
	for range 2 {
		if err := platformdynamo.EnsureTable(ctx, client, table, idempotency.HashKey, idempotency.TTLAttribute); err != nil {
			t.Fatal(err)
		}
	}

	ttl, err := client.DescribeTimeToLive(ctx, &dynamodb.DescribeTimeToLiveInput{TableName: aws.String(table)})
	if err != nil {
		t.Fatal(err)
	}
	d := ttl.TimeToLiveDescription
	if d == nil || aws.ToString(d.AttributeName) != idempotency.TTLAttribute ||
		(d.TimeToLiveStatus != types.TimeToLiveStatusEnabled && d.TimeToLiveStatus != types.TimeToLiveStatusEnabling) {
		t.Fatalf("ttl not enabled on %s: %+v", idempotency.TTLAttribute, d)
	}

	store := idempotency.NewDynamoStore(client, table, time.Hour)
	if rec, err := store.Get(ctx, "t1", "k"); err != nil || rec != nil {
		t.Fatalf("Get on empty = %v, %v", rec, err)
	}
	want := idempotency.Record{RequestHash: "h", EventID: "e1", AccountID: "acc-1"}
	if existing, err := store.Reserve(ctx, "t1", "k", want); err != nil || existing != nil {
		t.Fatalf("first Reserve = %+v, %v, want nil, nil", existing, err)
	}
	got, err := store.Get(ctx, "t1", "k")
	if err != nil || got == nil || got.RequestHash != "h" || got.EventID != "e1" ||
		got.AccountID != "acc-1" || got.Status != idempotency.Pending {
		t.Fatalf("Get after Reserve = %+v, %v, want pending record", got, err)
	}
	// A second reservation, even with another hash, returns the existing record unchanged.
	other := idempotency.Record{RequestHash: "h2", EventID: "e2", AccountID: "acc-2"}
	existing, err := store.Reserve(ctx, "t1", "k", other)
	if err != nil || existing == nil || existing.RequestHash != "h" || existing.EventID != "e1" {
		t.Errorf("second Reserve = %+v, %v, want the original record", existing, err)
	}
	// Complete is conditional on the request hash the record was reserved with.
	if err := store.Complete(ctx, "t1", "k", "h2"); err == nil {
		t.Error("Complete with a different request hash succeeded")
	}
	if got, _ := store.Get(ctx, "t1", "k"); got == nil || got.Status != idempotency.Pending {
		t.Errorf("Get after rejected Complete = %+v, want still pending", got)
	}
	if err := store.Complete(ctx, "t1", "missing", "h"); err == nil {
		t.Error("Complete of a missing key succeeded")
	}
	if err := store.Complete(ctx, "t1", "k", "h"); err != nil {
		t.Fatal(err)
	}
	if got, _ := store.Get(ctx, "t1", "k"); got == nil || got.Status != idempotency.Complete || got.EventID != "e1" {
		t.Errorf("Get after Complete = %+v, want complete record with original result", got)
	}
	if rec, _ := store.Get(ctx, "t2", "k"); rec != nil {
		t.Errorf("key leaked across tenants: %+v", rec)
	}

	// A record past its expiry is absent even before DynamoDB deletes it, and
	// its key can be reserved again.
	short := idempotency.NewDynamoStore(client, table, time.Second)
	if _, err := short.Reserve(ctx, "t1", "exp", want); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(10 * time.Second)
	for {
		rec, err := short.Get(ctx, "t1", "exp")
		if err != nil {
			t.Fatal(err)
		}
		if rec == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("record never expired")
		}
		time.Sleep(200 * time.Millisecond) //nolint:forbidigo // poll interval of a deadline loop
	}
	if existing, err := short.Reserve(ctx, "t1", "exp", other); err != nil || existing != nil {
		t.Errorf("Reserve over expired record = %+v, %v, want nil, nil", existing, err)
	}
}
