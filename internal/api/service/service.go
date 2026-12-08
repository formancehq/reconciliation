package service

import (
	"time"

	"github.com/formancehq/reconciliation/internal/engine"
	"github.com/formancehq/reconciliation/internal/templates"
)

// Service holds what rule validation and the preview need: the engine, the
// template registry and the resolvers. It stores nothing; PortService
// serves the API on the control ledger and lends these helpers from here.
type Service struct {
	engine    *engine.Engine
	templates *templates.Registry
	resolvers engine.Resolvers
	// now is the clock of the preview; PortService sets its own.
	now func() time.Time
}

// NewService builds the helpers. The engine, the registry and the resolvers
// are required.
func NewService(eng *engine.Engine, reg *templates.Registry, res engine.Resolvers) *Service {
	return &Service{engine: eng, templates: reg, resolvers: res, now: func() time.Time { return time.Now().UTC() }}
}
