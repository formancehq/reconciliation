package ledgerschema

import (
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/formancehq/reconciliation/internal/ledgerpb/commonpb"
)

// QueryFilter builders. The ledger's list and aggregate RPCs take a
// commonpb.QueryFilter proto (the ledger's filterexpr text parser is server-side
// only), so the client constructs the proto directly. Every read is ad hoc: the
// control ledger registers no prepared queries (see schema.go).

// FilterAddressPrefix matches accounts whose address starts with prefix
// (filterexpr: `address == "<prefix>*"`).
func FilterAddressPrefix(prefix string) *commonpb.QueryFilter {
	return &commonpb.QueryFilter{
		Filter: &commonpb.QueryFilter_Address{
			Address: &commonpb.AddressMatch{
				Match: &commonpb.AddressMatch_HardcodedPrefix{HardcodedPrefix: prefix},
				Role:  commonpb.AddressRole_ADDRESS_ROLE_ANY,
			},
		},
	}
}

// FilterAddressExact matches exactly one account address (filterexpr:
// `address == "<addr>"`, no prefix semantics).
func FilterAddressExact(address string) *commonpb.QueryFilter {
	return &commonpb.QueryFilter{
		Filter: &commonpb.QueryFilter_Address{
			Address: &commonpb.AddressMatch{
				Match: &commonpb.AddressMatch_HardcodedExact{HardcodedExact: address},
				Role:  commonpb.AddressRole_ADDRESS_ROLE_ANY,
			},
		},
	}
}

// FilterDestination matches the transactions that post to an account.
func FilterDestination(address string) *commonpb.QueryFilter {
	return &commonpb.QueryFilter{
		Filter: &commonpb.QueryFilter_Address{
			Address: &commonpb.AddressMatch{
				Role:  commonpb.AddressRole_ADDRESS_ROLE_DESTINATION,
				Match: &commonpb.AddressMatch_HardcodedExact{HardcodedExact: address},
			},
		},
	}
}

// FilterMetadataString matches `metadata[key] == v`.
func FilterMetadataString(key, v string) *commonpb.QueryFilter {
	return &commonpb.QueryFilter{
		Filter: &commonpb.QueryFilter_Field{
			Field: &commonpb.FieldCondition{
				Field: &commonpb.FieldRef{Metadata: key},
				Condition: &commonpb.FieldCondition_StringCond{
					StringCond: &commonpb.StringCondition{
						Value: &commonpb.StringCondition_Hardcoded{Hardcoded: v},
					},
				},
			},
		},
	}
}

// FilterMetadataBool matches `metadata[key] == v`.
func FilterMetadataBool(key string, v bool) *commonpb.QueryFilter {
	return &commonpb.QueryFilter{
		Filter: &commonpb.QueryFilter_Field{
			Field: &commonpb.FieldCondition{
				Field: &commonpb.FieldRef{Metadata: key},
				Condition: &commonpb.FieldCondition_BoolCond{
					BoolCond: &commonpb.BoolCondition{
						Value: &commonpb.BoolCondition_Hardcoded{Hardcoded: v},
					},
				},
			},
		},
	}
}

// FilterMetadataInt64Range matches a signed-int / datetime metadata field
// against a bound range (filterexpr: `metadata[key] > min and metadata[key] <
// max`). Datetime fields are stored as int64 micros and accept int bounds
// verbatim. Nil min/max leaves that side unbounded.
func FilterMetadataInt64Range(key string, min, max *int64, minExclusive, maxExclusive bool) *commonpb.QueryFilter {
	cond := &commonpb.IntCondition{MinExclusive: minExclusive, MaxExclusive: maxExclusive}
	if min != nil {
		cond.Min = min
	}

	if max != nil {
		cond.Max = max
	}

	return &commonpb.QueryFilter{
		Filter: &commonpb.QueryFilter_Field{
			Field: &commonpb.FieldCondition{
				Field:     &commonpb.FieldRef{Metadata: key},
				Condition: &commonpb.FieldCondition_IntCond{IntCond: cond},
			},
		},
	}
}

// FilterMetadataExists matches accounts that carry `metadata[key]` at all
// (filterexpr: `metadata[key] exists`), regardless of value. includeNull keeps
// keys explicitly set to a null value in the match set; false requires a
// non-null value. Needs the key's accounts index like any other metadata filter.
func FilterMetadataExists(key string, includeNull bool) *commonpb.QueryFilter {
	return &commonpb.QueryFilter{
		Filter: &commonpb.QueryFilter_Field{
			Field: &commonpb.FieldCondition{
				Field: &commonpb.FieldRef{Metadata: key},
				Condition: &commonpb.FieldCondition_ExistsCond{
					ExistsCond: &commonpb.ExistsCondition{IncludeNull: includeNull},
				},
			},
		},
	}
}

// FilterAccountHasAsset matches the accounts that hold a volume cell of asset
// now (filterexpr: `has asset EUR/2`), a negative balance included. A cell at
// zero still matches: the Ledger never drops one. It needs the account-asset index.
func FilterAccountHasAsset(asset string) (*commonpb.QueryFilter, error) {
	base, suffix, hasPrecision := strings.Cut(asset, "/")
	var precision uint64
	if hasPrecision {
		var err error
		if precision, err = strconv.ParseUint(suffix, 10, 8); err != nil {
			return nil, fmt.Errorf("asset %q: precision: %w", asset, err)
		}
	}
	if base == "" {
		return nil, fmt.Errorf("asset %q has no code", asset)
	}
	return &commonpb.QueryFilter{
		Filter: &commonpb.QueryFilter_AccountHasAsset{
			AccountHasAsset: &commonpb.AccountHasAssetCondition{AssetBase: base, Precision: uint32(precision)},
		},
	}, nil
}

// FilterAll ANDs the given filters (filterexpr: `a and b and ...`).
func FilterAll(filters ...*commonpb.QueryFilter) *commonpb.QueryFilter {
	return &commonpb.QueryFilter{
		Filter: &commonpb.QueryFilter_And{And: &commonpb.AndFilter{Filters: filters}},
	}
}

// FilterAny ORs the given filters (filterexpr: `a or b or ...`).
func FilterAny(filters ...*commonpb.QueryFilter) *commonpb.QueryFilter {
	return &commonpb.QueryFilter{
		Filter: &commonpb.QueryFilter_Or{Or: &commonpb.OrFilter{Filters: filters}},
	}
}

// FilterNot negates a filter (filterexpr: `not (a)`).
func FilterNot(f *commonpb.QueryFilter) *commonpb.QueryFilter {
	return &commonpb.QueryFilter{
		Filter: &commonpb.QueryFilter_Not{Not: &commonpb.NotFilter{Filter: f}},
	}
}

// FilterReference matches a transaction's reference exactly. It reads the
// transaction reference index: transactions only.
func FilterReference(reference string) *commonpb.QueryFilter {
	return &commonpb.QueryFilter{
		Filter: &commonpb.QueryFilter_Reference{
			Reference: &commonpb.ReferenceCondition{
				Cond: &commonpb.StringCondition{Value: &commonpb.StringCondition_Hardcoded{Hardcoded: reference}},
			},
		},
	}
}

// FilterTransactionTimestamp matches the transactions whose timestamp is in
// [from, to); a zero bound leaves that side open. The ledger stores
// timestamps in microseconds and needs the TX_BUILTIN_INDEX_TIMESTAMP index
// for this filter.
func FilterTransactionTimestamp(from, to time.Time) *commonpb.QueryFilter {
	cond := &commonpb.UintCondition{}
	if !from.IsZero() {
		cond.Min = new(uint64(max(from.UnixMicro(), 0)))
	}
	if !to.IsZero() {
		cond.Max, cond.MaxExclusive = new(uint64(max(to.UnixMicro(), 0))), true
	}
	return &commonpb.QueryFilter{
		Filter: &commonpb.QueryFilter_BuiltinUint{
			BuiltinUint: &commonpb.BuiltinUintCondition{
				Field: commonpb.TransactionBuiltinIndex_TX_BUILTIN_INDEX_TIMESTAMP,
				Cond:  cond,
			},
		},
	}
}

// FilterTransactionIDBetween matches the transactions whose ID is in
// (after, before), both exclusive; zero leaves that side open. A range of
// transaction IDs needs no index. Nil when both sides are open.
func FilterTransactionIDBetween(after, before uint64) *commonpb.QueryFilter {
	if after == 0 && before == 0 {
		return nil
	}
	cond := &commonpb.UintCondition{}
	if after != 0 {
		cond.Min, cond.MinExclusive = new(after), true
	}
	if before != 0 {
		cond.Max, cond.MaxExclusive = new(before), true
	}
	return transactionIDCondition(cond)
}

// FilterTransactionIDAbove matches the transactions whose ID is greater than
// after, transaction 0 excluded when after is 0. It needs no index:
// transactions only.
func FilterTransactionIDAbove(after uint64) *commonpb.QueryFilter {
	return transactionIDCondition(&commonpb.UintCondition{Min: new(after), MinExclusive: true})
}

func transactionIDCondition(cond *commonpb.UintCondition) *commonpb.QueryFilter {
	return &commonpb.QueryFilter{
		Filter: &commonpb.QueryFilter_BuiltinUint{
			BuiltinUint: &commonpb.BuiltinUintCondition{
				Field: commonpb.TransactionBuiltinIndex_TX_BUILTIN_INDEX_ID,
				Cond:  cond,
			},
		},
	}
}
