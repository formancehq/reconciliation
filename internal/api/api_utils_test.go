package api

import (
	"io"
	"testing"

	gomock "go.uber.org/mock/gomock"

	v5log "github.com/formancehq/go-libs/v5/pkg/observe/log"

	"github.com/formancehq/reconciliation/internal/api/backend"
)

func newMockService(t *testing.T) *backend.MockService {
	t.Helper()
	return backend.NewMockService(gomock.NewController(t))
}

// discardLogger is the application logger of the router in tests that do not
// read the logs.
var discardLogger = v5log.NewDefaultLogger(io.Discard, false, false, false)
