// Package telemetry sets up OpenTelemetry tracing for a service and carries
// trace context across process boundaries that are not HTTP or gRPC.
//
// Setup is configured only by the standard OpenTelemetry environment
// variables. Without an OTLP endpoint no spans are exported (the tracer is a
// no-op), so tests and local runs need no collector. W3C tracecontext and
// baggage propagation is always installed, so a service that does not export
// still passes an incoming trace context on.
package telemetry

import (
	"context"
	"fmt"
	"os"
	"time"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/exporters/otlp/otlptrace/otlptracehttp"
	"go.opentelemetry.io/otel/propagation"
	"go.opentelemetry.io/otel/sdk/resource"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	semconv "go.opentelemetry.io/otel/semconv/v1.45.0"
)

// Propagator is the W3C tracecontext and baggage propagator every service uses.
func Propagator() propagation.TextMapPropagator {
	return propagation.NewCompositeTextMapPropagator(propagation.TraceContext{}, propagation.Baggage{})
}

// Enabled reports whether the environment asks for trace export: an OTLP
// endpoint (general or traces-specific) is set, and OTEL_SDK_DISABLED is not true.
func Enabled() bool {
	if os.Getenv("OTEL_SDK_DISABLED") == "true" {
		return false
	}
	return os.Getenv("OTEL_EXPORTER_OTLP_ENDPOINT") != "" || os.Getenv("OTEL_EXPORTER_OTLP_TRACES_ENDPOINT") != ""
}

// Setup installs the global propagator and, when OTEL_EXPORTER_OTLP_ENDPOINT is
// set, a tracer provider that exports spans over OTLP/HTTP. service is the
// default service name, overridden by OTEL_SERVICE_NAME. The returned function
// flushes and stops the exporter; call it before the process exits. It is never nil.
func Setup(ctx context.Context, service string) (shutdown func(context.Context) error, err error) {
	otel.SetTextMapPropagator(Propagator())
	if !Enabled() {
		return func(context.Context) error { return nil }, nil
	}
	exp, err := otlptracehttp.New(ctx)
	if err != nil {
		return func(context.Context) error { return nil }, fmt.Errorf("create OTLP trace exporter: %w", err)
	}
	// WithFromEnv reads OTEL_SERVICE_NAME and OTEL_RESOURCE_ATTRIBUTES, and wins
	// over the default name.
	res, err := resource.New(ctx,
		resource.WithAttributes(semconv.ServiceName(service)),
		resource.WithFromEnv(),
	)
	if err != nil {
		return func(context.Context) error { return nil }, fmt.Errorf("create trace resource: %w", err)
	}
	tp := sdktrace.NewTracerProvider(sdktrace.WithBatcher(exp), sdktrace.WithResource(res))
	otel.SetTracerProvider(tp)
	return func(ctx context.Context) error {
		sctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		return tp.Shutdown(sctx)
	}, nil
}

// Headers returns the trace context of ctx as W3C header names and values
// (traceparent, tracestate), or nil when ctx carries no span. Use it to store a
// trace context beside data, such as an outbox row.
func Headers(ctx context.Context) map[string]string {
	c := propagation.MapCarrier{}
	otel.GetTextMapPropagator().Inject(ctx, c)
	if len(c) == 0 {
		return nil
	}
	return c
}

// FromHeaders returns ctx with the trace context found in h as the remote
// parent, the inverse of Headers.
func FromHeaders(ctx context.Context, h map[string]string) context.Context {
	return otel.GetTextMapPropagator().Extract(ctx, propagation.MapCarrier(h))
}
