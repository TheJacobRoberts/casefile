// Package grpcserver runs a gRPC server with request metrics, reflection and
// graceful shutdown.
package grpcserver

import (
	"context"
	"errors"
	"fmt"
	"net"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"go.opentelemetry.io/contrib/instrumentation/google.golang.org/grpc/otelgrpc"
	"google.golang.org/grpc"
	"google.golang.org/grpc/reflection"
	"google.golang.org/grpc/status"
)

// New returns a server whose unary calls are counted by method and status code
// and timed, with the metrics registered on reg. Server reflection is enabled
// so tools such as grpcurl work without proto files; register services on the
// returned server before calling Run.
func New(reg prometheus.Registerer, opts ...grpc.ServerOption) *grpc.Server {
	reqs := prometheus.NewCounterVec(prometheus.CounterOpts{
		Name: "grpc_server_requests_total",
		Help: "gRPC requests by method and status code.",
	}, []string{"method", "code"})
	dur := prometheus.NewHistogramVec(prometheus.HistogramOpts{
		Name:    "grpc_server_request_duration_seconds",
		Help:    "gRPC request latency by method.",
		Buckets: prometheus.DefBuckets,
	}, []string{"method"})
	reg.MustRegister(reqs, dur)

	intercept := func(ctx context.Context, req any, info *grpc.UnaryServerInfo, h grpc.UnaryHandler) (any, error) {
		start := time.Now()
		resp, err := h(ctx, req)
		reqs.WithLabelValues(info.FullMethod, status.Code(err).String()).Inc()
		dur.WithLabelValues(info.FullMethod).Observe(time.Since(start).Seconds())
		return resp, err
	}
	// The stats handler starts a server span per call, continuing the caller's trace.
	srv := grpc.NewServer(append([]grpc.ServerOption{grpc.StatsHandler(otelgrpc.NewServerHandler()), grpc.ChainUnaryInterceptor(intercept)}, opts...)...)
	reflection.Register(srv)
	return srv
}

// Run serves srv on addr until ctx is cancelled, then stops gracefully,
// forcing a stop if in-flight calls take longer than 10 seconds.
func Run(ctx context.Context, addr string, srv *grpc.Server) error {
	var lc net.ListenConfig
	lis, err := lc.Listen(ctx, "tcp", addr)
	if err != nil {
		return fmt.Errorf("listen on %s: %w", addr, err)
	}
	errc := make(chan error, 1)
	go func() { errc <- srv.Serve(lis) }()

	select {
	case err := <-errc:
		return err
	case <-ctx.Done():
	}
	done := make(chan struct{})
	go func() { srv.GracefulStop(); close(done) }()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		srv.Stop()
	}
	if err := <-errc; err != nil && !errors.Is(err, grpc.ErrServerStopped) {
		return err
	}
	return nil
}
