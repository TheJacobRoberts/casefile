// Package testsupport starts the real dependencies integration tests run
// against, using testcontainers. It is imported only from tests.
//
// Containers are shared per test package: each kind starts lazily, on first
// use, and every later test in the package reuses it. Starting several
// containers per test overloaded Docker Desktop (port mapping timed out), and
// it was slow. Tests stay isolated by taking a fresh resource from the shared
// container: Postgres gives each test its own database cloned from a migrated
// template, Redis is flushed, DynamoDB tables are dropped (or uniquely named),
// and Kafka tests take unique topic names from Topic. Tests that share a
// container therefore must not run in parallel with each other.
//
// A package that uses testsupport should call Main from its TestMain, which
// terminates the containers when the package's tests finish. (testcontainers'
// reaper removes them anyway if the process dies.)
package testsupport

import (
	"context"
	"fmt"
	"net"
	"net/url"
	"os"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/service/dynamodb"
	"github.com/jackc/pgx/v5/pgxpool"
	goredis "github.com/redis/go-redis/v9"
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

// Main runs the package's tests, then terminates the shared containers. Call it
// from TestMain in every package that uses testsupport.
func Main(m *testing.M) {
	code := m.Run()
	Shutdown()
	os.Exit(code)
}

var (
	mu         sync.Mutex
	containers []testcontainers.Container
	adminPool  *pgxpool.Pool
)

// track remembers a container so Shutdown can terminate it.
func track(c testcontainers.Container) {
	if c == nil {
		return
	}
	mu.Lock()
	defer mu.Unlock()
	containers = append(containers, c)
}

// Shutdown terminates every shared container started so far. Main calls it.
func Shutdown() {
	mu.Lock()
	defer mu.Unlock()
	if adminPool != nil {
		adminPool.Close()
		adminPool = nil
	}
	for _, c := range containers {
		_ = testcontainers.TerminateContainer(c)
	}
	containers = nil
}

// startAttempts is how many times a shared container start is tried. Docker
// Desktop occasionally stalls mapping ports ("context deadline exceeded") even
// for a single container; a fresh attempt usually succeeds.
const startAttempts = 2

// lazy starts a shared resource on first use, under a mutex, so concurrent
// callers wait for one start (the effect of a sync.Once). A start that fails
// every attempt is not remembered: the next test tries again, so one Docker
// stall fails one test, not the rest of the package.
type lazy[T any] struct {
	mu    sync.Mutex
	ready bool
	val   T
}

func (l *lazy[T]) get(t *testing.T, name string, start func(context.Context) (T, error)) T {
	t.Helper()
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.ready {
		return l.val
	}
	var err error
	for attempt := 1; attempt <= startAttempts; attempt++ {
		var v T
		if v, err = start(context.Background()); err == nil {
			l.val, l.ready = v, true
			return v
		}
		t.Logf("start shared %s (attempt %d of %d): %v", name, attempt, startAttempts, err)
	}
	t.Fatalf("start shared %s: %v", name, err)
	return l.val
}

var topicSeq atomic.Int64

// Topic returns a topic name unique within this process, built from base, so
// tests sharing a broker never see each other's records.
func Topic(base string) string {
	return fmt.Sprintf("%s.t%d", base, topicSeq.Add(1))
}

var redpandaOnce lazy[[]string]

// Redpanda returns the seed brokers of the package's shared broker, starting it
// on first use and checking it takes a write (see checkBroker). Use Topic for topic names. A test that stops or kills the
// broker must use DedicatedRedpanda instead.
func Redpanda(t *testing.T) []string {
	t.Helper()
	return redpandaOnce.get(t, "redpanda", func(ctx context.Context) ([]string, error) {
		c, err := startRedpanda(ctx)
		if c != nil {
			track(c)
		}
		if err != nil {
			return nil, err
		}
		broker, err := c.KafkaSeedBroker(ctx)
		if err != nil {
			return nil, err
		}
		if err := checkBroker(c, []string{broker}); err != nil {
			return nil, err
		}
		return []string{broker}, nil
	})
}

// DedicatedRedpanda starts a broker private to the test, terminated when it
// ends, and returns it so the test can stop it.
func DedicatedRedpanda(t *testing.T) (*redpanda.Container, []string) {
	t.Helper()
	ctx := context.Background()
	c, err := startRedpanda(ctx)
	cleanup(t, c, err)
	broker, err := c.KafkaSeedBroker(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := checkBroker(c, []string{broker}); err != nil {
		t.Fatal(err)
	}
	return c, []string{broker}
}

// testBrokerMinFreeBytes replaces Redpanda's default write reserve of 5 GiB.
// Below the reserve the broker answers every produce with KAFKA_STORAGE_ERROR
// (which clients retry until they time out) while still reporting itself
// healthy. Test brokers hold kilobytes, and a CI runner's disk can drop below
// 5 GiB partway through make verify, so the default failed every Kafka test
// that ran after that point.
const testBrokerMinFreeBytes = 10 << 20

func startRedpanda(ctx context.Context) (*redpanda.Container, error) {
	return redpanda.Run(ctx, "docker.redpanda.com/redpandadata/redpanda:v24.3.18",
		redpanda.WithBootstrapConfig("storage_min_free_bytes", testBrokerMinFreeBytes))
}

// AppPassword is the application role's password in test databases.
const AppPassword = "casefile_app_test"

const templateDB = "casefile_template"

type pgShared struct {
	ownerURL *url.URL // owner role, on the container's default database
}

var (
	pgOnce lazy[*pgShared]
	pgSeq  atomic.Int64
)

func startPostgres(ctx context.Context) (*pgShared, error) {
	c, err := postgres.Run(ctx, "postgres:17-alpine",
		postgres.WithDatabase("casefile"),
		postgres.WithUsername("casefile"),
		postgres.WithPassword("casefile"),
		postgres.BasicWaitStrategies(),
	)
	if c != nil {
		track(c)
	}
	if err != nil {
		return nil, err
	}
	raw, err := c.ConnectionString(ctx, "sslmode=disable")
	if err != nil {
		return nil, err
	}
	u, err := url.Parse(raw)
	if err != nil {
		return nil, err
	}
	admin, err := db.Connect(ctx, u.String())
	if err != nil {
		return nil, err
	}
	mu.Lock()
	if adminPool != nil { // left by a failed earlier attempt
		adminPool.Close()
	}
	adminPool = admin
	mu.Unlock()

	// Migrate once into a template; every test clones it.
	if _, err := admin.Exec(ctx, "CREATE DATABASE "+templateDB); err != nil {
		return nil, err
	}
	tmpl, err := db.Connect(ctx, withDatabase(u, templateDB))
	if err != nil {
		return nil, err
	}
	defer tmpl.Close() // a template must have no open sessions when it is cloned
	if err := db.Migrate(ctx, tmpl); err != nil {
		return nil, err
	}
	if err := db.SetAppPassword(ctx, tmpl, AppPassword); err != nil {
		return nil, err
	}
	if err := identity.LoadDevUsers(ctx, tmpl); err != nil {
		return nil, err
	}
	return &pgShared{ownerURL: u}, nil
}

func withDatabase(u *url.URL, name string) string {
	c := *u
	c.Path = "/" + name
	return c.String()
}

// Postgres returns a pool, connected as the application role like the services,
// on a fresh database that has the migrations applied and the dev fixture users
// loaded. The database is a clone of a migrated template in the package's shared
// server, and is dropped when the test ends. Use PostgresWithOwner when a test
// needs the owner too.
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
	sh := pgOnce.get(t, "postgres", startPostgres)
	name := fmt.Sprintf("test_%d", pgSeq.Add(1))
	mu.Lock()
	admin := adminPool
	mu.Unlock()
	if admin == nil {
		t.Fatal("postgres admin pool is closed")
	}
	if _, err := admin.Exec(ctx, "CREATE DATABASE "+name+" TEMPLATE "+templateDB); err != nil {
		t.Fatalf("clone template database: %v", err)
	}
	// Registered first, so it runs after the pools below are closed.
	t.Cleanup(func() { _, _ = admin.Exec(context.Background(), "DROP DATABASE IF EXISTS "+name+" WITH (FORCE)") })

	owner, err := db.Connect(ctx, withDatabase(sh.ownerURL, name))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(owner.Close)
	u, err := url.Parse(withDatabase(sh.ownerURL, name))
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

var redisOnce lazy[string]

// Redis returns the host:port address of the package's shared server, starting
// it on first use, with every key flushed so the test starts empty.
func Redis(t *testing.T) string {
	t.Helper()
	addr := redisOnce.get(t, "redis", func(ctx context.Context) (string, error) {
		c, err := redis.Run(ctx, "redis:7-alpine")
		if c != nil {
			track(c)
		}
		if err != nil {
			return "", err
		}
		return c.Endpoint(ctx, "")
	})
	rdb := goredis.NewClient(&goredis.Options{Addr: addr})
	defer func() { _ = rdb.Close() }()
	if err := rdb.FlushAll(context.Background()).Err(); err != nil {
		t.Fatalf("flush redis: %v", err)
	}
	return addr
}

var dynamoOnce lazy[string]

func dynamoEndpoint(t *testing.T) string {
	t.Helper()
	return dynamoOnce.get(t, "dynamodb", func(ctx context.Context) (string, error) {
		c, err := testcontainers.GenericContainer(ctx, testcontainers.GenericContainerRequest{
			ContainerRequest: testcontainers.ContainerRequest{
				Image:        "amazon/dynamodb-local:3.3.2",
				Cmd:          []string{"-jar", "DynamoDBLocal.jar", "-inMemory", "-sharedDb"},
				ExposedPorts: []string{"8000/tcp"},
				WaitingFor:   wait.ForListeningPort("8000/tcp"),
			},
			Started: true,
		})
		if c != nil {
			track(c)
		}
		if err != nil {
			return "", err
		}
		host, err := c.Host(ctx)
		if err != nil {
			return "", err
		}
		port, err := c.MappedPort(ctx, "8000/tcp")
		if err != nil {
			return "", err
		}
		return "http://" + net.JoinHostPort(host, port.Port()), nil
	})
}

func dynamoClient(t *testing.T) *dynamodb.Client {
	t.Helper()
	client, err := platformdynamo.NewClient(context.Background(), dynamoEndpoint(t), "us-east-1")
	if err != nil {
		t.Fatal(err)
	}
	return client
}

// DynamoDB returns a client for the package's shared DynamoDB Local, starting
// it on first use, with every table dropped so the test starts empty.
func DynamoDB(t *testing.T) *dynamodb.Client {
	t.Helper()
	client := dynamoClient(t)
	ctx := context.Background()
	var start *string
	for {
		out, err := client.ListTables(ctx, &dynamodb.ListTablesInput{ExclusiveStartTableName: start})
		if err != nil {
			t.Fatalf("list dynamodb tables: %v", err)
		}
		for _, name := range out.TableNames {
			if _, err := client.DeleteTable(ctx, &dynamodb.DeleteTableInput{TableName: &name}); err != nil {
				t.Fatalf("drop dynamodb table %s: %v", name, err)
			}
		}
		if out.LastEvaluatedTableName == nil {
			break
		}
		start = out.LastEvaluatedTableName
	}
	return client
}

var tableSeq atomic.Int64

// IdempotencyStore creates an idempotency table, uniquely named so tests that
// share DynamoDB Local never see each other's keys, and returns a store over it
// with the given key TTL.
func IdempotencyStore(t *testing.T, ttl time.Duration) *idempotency.DynamoStore {
	t.Helper()
	client := dynamoClient(t)
	table := fmt.Sprintf("idempotency-%d", tableSeq.Add(1))
	if err := platformdynamo.EnsureTable(context.Background(), client, table, idempotency.HashKey, idempotency.TTLAttribute); err != nil {
		t.Fatal(err)
	}
	return idempotency.NewDynamoStore(client, table, ttl)
}

// cleanup terminates a container the test owns when the test ends.
func cleanup(t *testing.T, c testcontainers.Container, err error) {
	t.Helper()
	if c != nil {
		t.Cleanup(func() { _ = testcontainers.TerminateContainer(c) })
	}
	if err != nil {
		t.Fatalf("start container: %v", err)
	}
}

// Group returns a consumer group name unique within this process, so committed
// offsets never leak between tests (or repeated runs) on the shared broker.
func Group(base string) string { return Topic(base) }
