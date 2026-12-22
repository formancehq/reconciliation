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
func ledgerPage[F, T any](q store.Page[F], items []T, next string, phase int, done bool) *bunpaginate.Cursor[T] {
	if items == nil {
		items = []T{}
	}
	out := &bunpaginate.Cursor[T]{PageSize: pageLimit(q.PageSize), Data: items, HasMore: !done}
	if !done {
		q.Continue, q.Phase = next, phase
		out.Next = bunpaginate.EncodeCursor(q)
	}
	return out
}

// offsetPage cuts one page out of a list read whole.
func offsetPage[F, T any](q store.Page[F], items []T) *bunpaginate.Cursor[T] {
	size := pageLimit(q.PageSize)
	start := int(min(q.Offset, uint64(len(items))))
	end := min(start+size, len(items))
	out := &bunpaginate.Cursor[T]{PageSize: size, Data: items[start:end], HasMore: end < len(items)}
	if start > 0 {
		q.Offset = uint64(max(start-size, 0))
		out.Previous = bunpaginate.EncodeCursor(q)
	}
	if out.HasMore {
		q.Offset = uint64(end)
		out.Next = bunpaginate.EncodeCursor(q)
	}
	return out
}
