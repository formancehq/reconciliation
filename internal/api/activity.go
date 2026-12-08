package api

import (
	"fmt"
	"net/http"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	bunpaginate "github.com/formancehq/go-libs/v5/pkg/storage/bun/paginate"
	"github.com/formancehq/go-libs/v5/pkg/transport/api"

	"github.com/formancehq/reconciliation/internal/api/backend"
	"github.com/formancehq/reconciliation/internal/store"
)

func listRuleActivitiesHandler(b backend.Backend) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if err := validateQueryParams(r.URL.RawQuery, QueryKeyCursor, QueryKeyPageSize, QueryKeyView, QueryKeyCategory,
			QueryKeyPeriod, QueryKeyVerdict, QueryKeyStartTime, QueryKeyEndTime); err != nil {
			api.BadRequest(w, ErrValidation, err)
			return
		}

		id, err := uuid.Parse(chi.URLParam(r, "ruleID"))
		if err != nil {
			badPathID(w, "ruleID", err)
			return
		}
		q := store.GetRuleActivitiesQuery{}
		if raw := r.URL.Query().Get(QueryKeyCursor); raw != "" {
			if err := bunpaginate.UnmarshalCursor(raw, &q); err != nil {
				api.BadRequest(w, ErrValidation, fmt.Errorf("invalid '%s' query param", QueryKeyCursor))
				return
			}
			if err := validateCursorPageSize(q.PageSize); err != nil {
				api.BadRequest(w, ErrValidation, fmt.Errorf("invalid '%s' query param: %w", QueryKeyCursor, err))
				return
			}
			if err := validateRuleActivitiesFilters(q.Options.Options, time.Now()); err != nil {
				api.BadRequest(w, ErrValidation, fmt.Errorf("invalid '%s' query param: %w", QueryKeyCursor, err))
				return
			}
		} else {
			opts, err := getPaginatedQueryOptionsRuleActivities(r)
			if err != nil {
				api.BadRequest(w, ErrValidation, err)
				return
			}
			q = store.NewGetRuleActivitiesQuery(*opts)
		}
		cursor, err := b.GetService().ListRuleActivities(r.Context(), id, q)
		if err != nil {
			handleServiceErrors(w, r, err)
			return
		}
		api.RenderCursor(w, *cursor)
	}
}
