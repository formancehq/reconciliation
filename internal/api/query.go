package api

import (
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"

	bunpaginate "github.com/formancehq/go-libs/v5/pkg/storage/bun/paginate"
)

const (
	MaxPageSize     = 100
	DefaultPageSize = bunpaginate.QueryDefaultPageSize

	QueryKeyCursor   = "cursor"
	QueryKeyPageSize = "pageSize"
	QueryKeyPeriod   = "periodID"
	QueryKeyVerdict  = "verdict"
	// The rules and the alerts lists.
	QueryKeyEnabled      = "enabled"
	QueryKeyTemplateKind = "templateKind"
	QueryKeyStatus       = "status"
	QueryKeyAccepted     = "accepted"
	QueryKeyRule         = "ruleID"
	QueryKeyFingerprint  = "fingerprint"
	QueryKeySeverity     = "severity"
	// A rule's timeline.
	QueryKeyView      = "view"
	QueryKeyCategory  = "category"
	QueryKeyStartTime = "startTime"
	QueryKeyAfterTx   = "afterTransactionID"
	QueryKeyBeforeTx  = "beforeTransactionID"
	QueryKeyOrder     = "order"
	QueryKeyEndTime   = "endTime"
)

var (
	ErrInvalidPageSize = errors.New("invalid 'pageSize' query param")
)

func getPageSize(r *http.Request) (uint64, error) {
	pageSizeParam := r.URL.Query().Get(QueryKeyPageSize)
	if pageSizeParam == "" {
		return DefaultPageSize, nil
	}

	pageSize, err := strconv.ParseUint(pageSizeParam, 10, 32)
	if err != nil || pageSize == 0 {
		return 0, ErrInvalidPageSize
	}

	if pageSize > MaxPageSize {
		return MaxPageSize, nil
	}

	return pageSize, nil
}

// validateCursorPageSize guards against forged cursors: they get the bounds
// getPageSize enforces.
func validateCursorPageSize(pageSize uint64) error {
	if pageSize == 0 || pageSize > MaxPageSize {
		return ErrInvalidPageSize
	}
	return nil
}

// validateQueryParams rejects a malformed query string, every parameter outside
// allowed and one sent twice. A list endpoint that ignored one, or the second
// value, would answer another list than the one asked for. It parses rawQuery
// itself because url.URL.Query drops a malformed pair, such as status=%ZZ,
// without an error.
func validateQueryParams(rawQuery string, allowed ...string) error {
	q, err := url.ParseQuery(rawQuery)
	if err != nil {
		return fmt.Errorf("invalid query string: %w", err)
	}

	var unknown []string
	for _, key := range slices.Sorted(maps.Keys(q)) {
		if !slices.Contains(allowed, key) {
			unknown = append(unknown, strconv.Quote(key))
		} else if len(q[key]) > 1 {
			return fmt.Errorf("query parameter %q takes one value, not %d", key, len(q[key]))
		}
	}
	if len(unknown) == 0 {
		return nil
	}

	return fmt.Errorf("unknown query parameter %s: this endpoint reads only %s", strings.Join(unknown, ", "), strings.Join(slices.Sorted(slices.Values(allowed)), ", "))
}
