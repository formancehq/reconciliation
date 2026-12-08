package service

import (
	bunpaginate "github.com/formancehq/go-libs/v5/pkg/storage/bun/paginate"

	"github.com/formancehq/reconciliation/internal/store"
)

// Lists read on the Ledger, one page per request (RFC 0022, Pagination). The
// API cursor carries the Ledger's own cursor in Continue, and the phase of a
// list made of several reads; a request reads at most a page of entries from
// the Ledger per phase it crosses, never the whole history. The Ledger pages
// forward only, so a page has no previous cursor.

// pageLimit is the page size of a query, the default when unset.
func pageLimit(size uint64) int {
	if size == 0 {
		return int(bunpaginate.QueryDefaultPageSize)
	}
	return int(size)
}

// ledgerPage answers one page of a list read on the Ledger. next is the
// Ledger's cursor after the page, within phase; done is true when no phase
// has anything left.
func ledgerPage[O, T any](q bunpaginate.OffsetPaginatedQuery[store.PaginatedQueryOptions[O]], items []T, next string, phase int, done bool) *bunpaginate.Cursor[T] {
	if items == nil {
		items = []T{}
	}
	out := &bunpaginate.Cursor[T]{PageSize: pageLimit(q.PageSize), Data: items, HasMore: !done}
	if !done {
		cp := q
		cp.Offset = 0
		cp.Options.Continue, cp.Options.Phase = next, phase
		out.Next = cp.EncodeAsCursor()
	}
	return out
}
