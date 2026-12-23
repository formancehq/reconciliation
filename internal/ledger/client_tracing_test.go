package ledger

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/propagation"
	"go.opentelemetry.io/otel/trace"
)

// withTraceContextPropagator installs the W3C propagator the service installs
// when tracing is on (go-libs otlptraces), and restores the previous one.
// It mutates a global, so the tests that use it do not run in parallel.
func withTraceContextPropagator(t *testing.T) {
	t.Helper()
	previous := otel.GetTextMapPropagator()
	otel.SetTextMapPropagator(propagation.TraceContext{})
	t.Cleanup(func() { otel.SetTextMapPropagator(previous) })
}

// tracedContext is a context inside a sampled trace, as a traced HTTP request
// or evaluation would be.
func tracedContext(t *testing.T) (context.Context, trace.TraceID) {
	t.Helper()
	traceID, err := trace.TraceIDFromHex("4bf92f3577b34da6a3ce929d0e0e4736")
	require.NoError(t, err)
	spanID, err := trace.SpanIDFromHex("00f067aa0ba902b7")
	require.NoError(t, err)
	parent := trace.NewSpanContext(trace.SpanContextConfig{
		TraceID:    traceID,
		SpanID:     spanID,
		TraceFlags: trace.FlagsSampled,
		Remote:     true,
	})

	return trace.ContextWithRemoteSpanContext(t.Context(), parent), traceID
}

// traceIDOnTheWire reads the trace ID out of the traceparent the server got.
func traceIDOnTheWire(t *testing.T, traceparent []string) trace.TraceID {
	t.Helper()
	require.Len(t, traceparent, 1, "one traceparent on the RPC")
	carrier := propagation.MapCarrier{"traceparent": traceparent[0]}
	got := trace.SpanContextFromContext(propagation.TraceContext{}.Extract(context.Background(), carrier))
	require.True(t, got.IsValid(), "a valid traceparent: %q", traceparent[0])

	return got.TraceID()
}

// The Ledger's gRPC server is instrumented with otelgrpc, so a call that
// carries the caller's trace context joins the caller's trace: one trace from
// the Reconciliation request down to the Ledger's handling of it.
func TestClientCarriesTheTraceContextOnUnaryRPC(t *testing.T) {
	withTraceContextPropagator(t)
	service, client := dialCapturingServer(t)
	ctx, traceID := tracedContext(t)

	_, err := client.GetLedgerInfo(ctx, "default")

	require.NoError(t, err)
	require.Equal(t, traceID, traceIDOnTheWire(t, service.unary.Get("traceparent")))
}

// Streams carry it too: the list reads stream their pages.
func TestClientCarriesTheTraceContextOnStreamingRPC(t *testing.T) {
	withTraceContextPropagator(t)
	service, client := dialCapturingServer(t)
	ctx, traceID := tracedContext(t)

	_, err := client.ListSigningKeyIDs(ctx)

	require.NoError(t, err)
	require.Equal(t, traceID, traceIDOnTheWire(t, service.stream.Get("traceparent")))
}
