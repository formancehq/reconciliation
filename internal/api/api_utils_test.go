package api

import (
	"io"
	"testing"

	gomock "go.uber.org/mock/gomock"

	v5log "github.com/formancehq/go-libs/v5/pkg/observe/log"

	"github.com/formancehq/reconciliation/internal/api/backend"
)

func newTestingBackend(t *testing.T) (*backend.MockBackend, *backend.MockService) {
	ctrl := gomock.NewController(t)
	mockService := backend.NewMockService(ctrl)
	backend := backend.NewMockBackend(ctrl)
	backend.
		EXPECT().
		GetService().
		MinTimes(0).
		Return(mockService)
	t.Cleanup(func() {
		ctrl.Finish()
	})
	return backend, mockService
}

// discardLogger is the application logger of the router in tests that do not
// read the logs.
var discardLogger = v5log.NewDefaultLogger(io.Discard, false, false, false)
