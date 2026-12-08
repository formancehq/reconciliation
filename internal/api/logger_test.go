package api

import (
	"bytes"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	gomock "go.uber.org/mock/gomock"

	"github.com/formancehq/go-libs/v5/pkg/audit"
	auth "github.com/formancehq/go-libs/v5/pkg/authn/jwt"
	"github.com/formancehq/go-libs/v5/pkg/messaging/publish"
	v5log "github.com/formancehq/go-libs/v5/pkg/observe/log"
	sharedapi "github.com/formancehq/go-libs/v5/pkg/transport/api"
)

// failListRules answers GET /rules with a 500, logged through the logger the
// router is given, and returns the one JSON line the log holds.
func failListRules(t *testing.T, tracesOn bool) map[string]any {
	t.Helper()

	var out bytes.Buffer
	logger := v5log.NewDefaultLogger(&out, false, true, tracesOn)
	b, mockSvc := newTestingBackend(t)
	router := newRouter(b, sharedapi.ServiceInfo{}, ModuleInfo{}, auth.NewNoAuth(), AuthConfig{}, nil, publish.InMemory(), audit.Config{}, logger)
	mockSvc.EXPECT().ListRules(gomock.Any(), gomock.Any()).Return(nil, errors.New("boom"))

	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/rules", nil))
	require.Equal(t, http.StatusInternalServerError, rec.Code)

	var entry map[string]any
	require.NoError(t, json.Unmarshal(out.Bytes(), &entry), "one JSON line: %q", out.String())
	require.Equal(t, "error", entry["level"])
	require.Equal(t, "internal error: boom", entry["msg"])
	return entry
}

// TestRequestErrorsGoToTheApplicationLogger: an error logged while serving a
// request goes to the logger the router is given, the one service.New builds
// from --json-formatting-logger and the traces exporter, so the request path
// logs in the same format as the rest of the process.
func TestRequestErrorsGoToTheApplicationLogger(t *testing.T) {
	t.Parallel()

	entry := failListRules(t, false)
	require.NotContains(t, entry, "trace_id")
}

// TestRequestErrorsCarryTheRequestSpan: with traces on, a request error
// names the span of the request, so the log line leads to its trace. It sets
// the global tracer provider, so it does not run in parallel.
func TestRequestErrorsCarryTheRequestSpan(t *testing.T) {
	previous := otel.GetTracerProvider()
	provider := sdktrace.NewTracerProvider()
	otel.SetTracerProvider(provider)
	t.Cleanup(func() {
		otel.SetTracerProvider(previous)
		_ = provider.Shutdown(t.Context())
	})

	entry := failListRules(t, true)
	require.Regexp(t, "^[0-9a-f]{32}$", entry["trace_id"])
	require.NotEqual(t, "00000000000000000000000000000000", entry["trace_id"])
	require.Regexp(t, "^[0-9a-f]{16}$", entry["span_id"])
}
