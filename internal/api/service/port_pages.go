package service

import (
	bunpaginate "github.com/formancehq/go-libs/v5/pkg/storage/bun/paginate"

	"github.com/formancehq/reconciliation/internal/store"
)

// Lists read on the Ledger, one page per request (RFC 0022, Pagination). The
// API cursor carries the Ledger's own cursor in Continue. The Ledger pages forward
// only, so a page has no previous cursor.

// pageLimit is the page size of a query, the default when unset.
func pageLimit(size uint64) int {
	if size == 0 {
		return int(bunpaginate.QueryDefaultPageSize)
	}
	return int(size)
}

// ledgerPage answers one page of a list read on the Ledger. next is the
// Ledger's cursor after the page, empty on the last one.
func ledgerPage[F, T any](q store.Page[F], items []T, next string) *bunpaginate.Cursor[T] {
	if items == nil {
		items = []T{}
	}
	out := &bunpaginate.Cursor[T]{PageSize: pageLimit(q.PageSize), Data: items, HasMore: next != ""}
	if out.HasMore {
		q.Continue = next
		out.Next = bunpaginate.EncodeCursor(q)
	}
	return out
}
