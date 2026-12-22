package api

import (
	"net/http"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	"github.com/formancehq/go-libs/v5/pkg/transport/api"

	"github.com/formancehq/reconciliation/internal/api/backend"
	"github.com/formancehq/reconciliation/internal/store"
)

func listRuleActivitiesHandler(svc backend.Service) http.HandlerFunc {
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
		q, err := readPage(r, "timeline:"+id.String(), ruleActivitiesFilters, func(f store.RuleActivitiesFilters) error {
			return validateRuleActivitiesFilters(f, time.Now())
		})
		if err != nil {
			api.BadRequest(w, ErrValidation, err)
			return
		}
		cursor, err := svc.ListRuleActivities(r.Context(), id, q)
		if err != nil {
			handleServiceErrors(w, r, err)
			return
		}
		api.RenderCursor(w, *cursor)
	}
}
