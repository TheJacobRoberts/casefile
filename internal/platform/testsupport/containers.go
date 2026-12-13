// Package testsupport starts the real dependencies integration tests run
// against, using testcontainers. It is imported only from tests.
package testsupport

import (
	"context"
	"net"
	"net/url"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/service/dynamodb"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/testcontainers/testcontainers-go"
	"github.com/testcontainers/testcontainers-go/modules/postgres"
	"github.com/testcontainers/testcontainers-go/modules/redis"
	"github.com/testcontainers/testcontainers-go/modules/redpanda"
	"github.com/testcontainers/testcontainers-go/wait"

	"github.com/TheJacobRoberts/casefile/internal/platform/db"
	platformdynamo "github.com/TheJacobRoberts/casefile/internal/platform/dynamodb"
	"github.com/TheJacobRoberts/casefile/internal/platform/idempotency"
	"github.com/TheJacobRoberts/casefile/internal/platform/identity"
)

// Redpanda starts a broker and returns its seed brokers.
func Redpanda(t *testing.T) []string {
	t.Helper()
	ctx := context.Background()
	c, err := redpanda.Run(ctx, "docker.redpanda.com/redpandadata/redpanda:v24.3.18")
	cleanup(t, c, err)
	broker, err := c.KafkaSeedBroker(ctx)
	if err != nil {
		t.Fatal(err)
	}
	return []string{broker}
}

// AppPassword is the application role's password in test databases.
const AppPassword = "casefile_app_test"

// Postgres starts a database, applies the migrations as the owner role, loads the
// dev fixture users and returns a pool connected as the application role, like
// the services. Use PostgresWithOwner when a test needs the owner too.
func Postgres(t *testing.T) *pgxpool.Pool {
	t.Helper()
	app, _ := PostgresWithOwner(t)
	return app
}

// PostgresWithOwner is Postgres, and also returns a pool connected as the owner
// role, for the few tests that must do what the application role cannot.
func PostgresWithOwner(t *testing.T) (app, owner *pgxpool.Pool) {
	t.Helper()
	ctx := context.Background()
	c, err := postgres.Run(ctx, "postgres:17-alpine",
		postgres.WithDatabase("casefile"),
		postgres.WithUsername("casefile"),
		postgres.WithPassword("casefile"),
		postgres.BasicWaitStrategies(),
	)
	cleanup(t, c, err)
	ownerURL, err := c.ConnectionString(ctx, "sslmode=disable")
	if err != nil {
		t.Fatal(err)
	}
	owner, err = db.Connect(ctx, ownerURL)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(owner.Close)
	if err := db.Migrate(ctx, owner); err != nil {
		t.Fatal(err)
	}
	if err := db.SetAppPassword(ctx, owner, AppPassword); err != nil {
		t.Fatal(err)
	}
	if err := identity.LoadDevUsers(ctx, owner); err != nil {
		t.Fatal(err)
	}
	u, err := url.Parse(ownerURL)
	if err != nil {
		t.Fatal(err)
	}
	u.User = url.UserPassword(db.AppRole, AppPassword)
	app, err = db.Connect(ctx, u.String())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(app.Close)
	return app, owner
}

// Redis starts a server and returns its host:port address.
func Redis(t *testing.T) string {
	t.Helper()
	ctx := context.Background()
	c, err := redis.Run(ctx, "redis:7-alpine")
	cleanup(t, c, err)
	endpoint, err := c.Endpoint(ctx, "")
	if err != nil {
		t.Fatal(err)
	}
	return endpoint
}

// DynamoDB starts DynamoDB Local and returns a client for it.
func DynamoDB(t *testing.T) *dynamodb.Client {
	t.Helper()
	ctx := context.Background()
	c, err := testcontainers.GenericContainer(ctx, testcontainers.GenericContainerRequest{
		ContainerRequest: testcontainers.ContainerRequest{
			Image:        "amazon/dynamodb-local:3.3.2",
			Cmd:          []string{"-jar", "DynamoDBLocal.jar", "-inMemory", "-sharedDb"},
			ExposedPorts: []string{"8000/tcp"},
			WaitingFor:   wait.ForListeningPort("8000/tcp"),
		},
		Started: true,
	})
	cleanup(t, c, err)
	host, err := c.Host(ctx)
	if err != nil {
		t.Fatal(err)
	}
	port, err := c.MappedPort(ctx, "8000/tcp")
	if err != nil {
		t.Fatal(err)
	}
	client, err := platformdynamo.NewClient(ctx, "http://"+net.JoinHostPort(host, port.Port()), "us-east-1")
	if err != nil {
		t.Fatal(err)
	}
	return client
}

// IdempotencyStore starts DynamoDB Local, creates the idempotency table and
// returns a store over it with the given key TTL.
func IdempotencyStore(t *testing.T, ttl time.Duration) *idempotency.DynamoStore {
	t.Helper()
	client := DynamoDB(t)
	const table = "idempotency"
	if err := platformdynamo.EnsureTable(context.Background(), client, table, idempotency.HashKey, idempotency.TTLAttribute); err != nil {
		t.Fatal(err)
	}
	return idempotency.NewDynamoStore(client, table, ttl)
}

func cleanup(t *testing.T, c testcontainers.Container, err error) {
	t.Helper()
	if c != nil {
		t.Cleanup(func() { _ = testcontainers.TerminateContainer(c) })
	}
	if err != nil {
		t.Fatalf("start container: %v", err)
	}
}
