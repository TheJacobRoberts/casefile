package testsupport

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"strings"
	"time"

	tcexec "github.com/testcontainers/testcontainers-go/exec"
	"github.com/testcontainers/testcontainers-go/modules/redpanda"
	"github.com/twmb/franz-go/pkg/kadm"
	"github.com/twmb/franz-go/pkg/kgo"
)

// brokerCheckTimeout bounds the write check. A healthy broker passes in well
// under a second; a broker that cannot take writes otherwise shows up as
// produce calls that hang until the package's test timeout.
const brokerCheckTimeout = 20 * time.Second

// checkBroker proves a freshly started broker takes writes: it creates a
// topic and produces one record to it. On failure the error carries what the
// broker reports and how it is reached, since a test that only times out on a
// produce says nothing about why.
func checkBroker(c *redpanda.Container, brokers []string) error {
	ctx, cancel := context.WithTimeout(context.Background(), brokerCheckTimeout)
	defer cancel()
	err := writeProbe(ctx, brokers)
	if err == nil {
		return nil
	}
	return fmt.Errorf("redpanda at %v does not take writes: %w\n%s", brokers, err, brokerDiagnostics(c, brokers))
}

func writeProbe(ctx context.Context, brokers []string) error {
	cl, err := kgo.NewClient(kgo.SeedBrokers(brokers...))
	if err != nil {
		return err
	}
	defer cl.Close()
	topic := Topic("testsupport.probe")
	resp, err := kadm.NewClient(cl).CreateTopics(ctx, 1, 1, nil, topic)
	if err == nil {
		err = resp.Error()
	}
	if err != nil {
		return fmt.Errorf("create topic %s: %w", topic, err)
	}
	if err := cl.ProduceSync(ctx, &kgo.Record{Topic: topic, Value: []byte("probe")}).FirstErr(); err != nil {
		return fmt.Errorf("produce to %s: %w", topic, err)
	}
	return nil
}

// brokerDiagnostics gathers, best effort, what a failed write check needs to
// be understood: where "localhost" resolves, the container's port bindings,
// the brokers its metadata advertises, rpk's view of the cluster, and the end
// of its log.
func brokerDiagnostics(c *redpanda.Container, brokers []string) string {
	var b strings.Builder
	// Each step gets its own deadline, so one that hangs leaves the rest.
	step := func(title string, run func(context.Context) string) {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		fmt.Fprintf(&b, "--- %s\n%s\n", title, strings.TrimSpace(run(ctx)))
	}

	step("localhost resolves to", func(ctx context.Context) string {
		addrs, err := net.DefaultResolver.LookupHost(ctx, "localhost")
		return fmt.Sprint(addrs, " ", errString(err))
	})
	step("port bindings (host side of each container port)", func(ctx context.Context) string {
		info, err := c.Inspect(ctx)
		if err != nil {
			return err.Error()
		}
		return fmt.Sprintf("%+v", info.NetworkSettings.Ports)
	})
	step("advertised brokers", func(ctx context.Context) string {
		cl, err := kgo.NewClient(kgo.SeedBrokers(brokers...))
		if err != nil {
			return err.Error()
		}
		defer cl.Close()
		md, err := kadm.NewClient(cl).BrokerMetadata(ctx)
		return fmt.Sprintf("%v %s", md.Brokers, errString(err))
	})
	step("rpk cluster health", func(ctx context.Context) string { return execOutput(ctx, c, "rpk", "cluster", "health") })
	step("rpk topic list", func(ctx context.Context) string { return execOutput(ctx, c, "rpk", "topic", "list") })
	step("broker log (last 60 lines)", func(ctx context.Context) string {
		rc, err := c.Logs(ctx)
		if err != nil {
			return err.Error()
		}
		defer func() { _ = rc.Close() }()
		raw, _ := io.ReadAll(rc)
		return lastLines(string(raw), 60)
	})
	return b.String()
}

func execOutput(ctx context.Context, c *redpanda.Container, cmd ...string) string {
	code, r, err := c.Exec(ctx, cmd, tcexec.Multiplexed())
	if err != nil {
		return err.Error()
	}
	var out bytes.Buffer
	_, _ = io.Copy(&out, r)
	return fmt.Sprintf("exit %d\n%s", code, out.String())
}

func lastLines(s string, n int) string {
	lines := strings.Split(strings.TrimRight(s, "\n"), "\n")
	if len(lines) > n {
		lines = lines[len(lines)-n:]
	}
	return strings.Join(lines, "\n")
}

func errString(err error) string {
	if err == nil || errors.Is(err, context.Canceled) {
		return ""
	}
	return err.Error()
}
