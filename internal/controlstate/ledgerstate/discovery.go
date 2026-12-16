package ledgerstate

import (
	"context"
	"fmt"
	"time"

	"github.com/formancehq/reconciliation/internal/controlstate"
	"github.com/formancehq/reconciliation/internal/ledgerpb/commonpb"
	"github.com/formancehq/reconciliation/internal/ledgerpb/grpcprotocol"
	"github.com/formancehq/reconciliation/internal/ledgerpb/servicepb"
)

// Limits are the ledger's metadata limits, which it enforces per command
// (ledger main 547874fe3, internal/domain/metadata_limits.go), and the
// retention of its idempotency keys. They are replicated cluster policy,
// read with Discovery.
type Limits struct {
	EntriesPerEntity uint64
	KeyBytes         uint64
	ValueBytes       uint64
	EntityBytes      uint64
	CommandBytes     uint64
	// IdempotencyTTL is how long the ledger replays a key; 0 means that a key
	// never expires.
	IdempotencyTTL time.Duration
}

// IdempotencyRetention is IdempotencyTTL in words, for the startup log.
func (l Limits) IdempotencyRetention() string {
	if l.IdempotencyTTL == 0 {
		return "forever"
	}
	return l.IdempotencyTTL.String()
}

// DefaultLimits are the ledger's defaults, used until Discover reads the
// cluster's policy.
var DefaultLimits = Limits{
	EntriesPerEntity: 128, KeyBytes: 256, ValueBytes: 16 << 10, EntityBytes: 64 << 10, CommandBytes: 1 << 20,
	IdempotencyTTL: 24 * time.Hour,
}

// Discovery is what Discover found.
type Discovery struct {
	ProtocolVersion string
	ServerVersion   string
	Limits          Limits
}

// Discover asks the ledger, before anything else, which protocol it speaks
// and what its cluster policy is. A protocol this build does not speak fails
// fast with a clear message, instead of a FailedPrecondition on the first
// write. The limits it reads are checked before every commit, so a unit of
// work that breaks one fails with ErrInvalid and keeps its key, instead of
// freezing it on METADATA_LIMIT_EXCEEDED.
func (s *Store) Discover(ctx context.Context) (Discovery, error) {
	resp, err := s.client.Service().Discovery(ctx, &servicepb.DiscoveryRequest{})
	if err != nil {
		return Discovery{}, mapReadError(fmt.Errorf("discovery: %w", err))
	}
	d := Discovery{
		ProtocolVersion: resp.GetServerInfo().GetProtocolVersion(),
		ServerVersion:   resp.GetServerInfo().GetVersion(),
		Limits:          limitsOf(resp.GetClusterPolicy()),
	}
	if d.ProtocolVersion != grpcprotocol.Version {
		return d, fmt.Errorf("%w: the ledger speaks gRPC protocol %q, this build speaks %q: deploy a matching pair", controlstate.ErrRejected, d.ProtocolVersion, grpcprotocol.Version)
	}
	s.limits = d.Limits
	return d, nil
}

// limitsOf reads the cluster policy. A metadata limit of 0 keeps the default,
// as the ledger does before its policy is committed. A retention of 0 is a
// value of its own: the ledger never expires a key (common.proto,
// idempotency_ttl_micros).
func limitsOf(p *commonpb.ClusterPolicy) Limits {
	l := DefaultLimits
	if p == nil {
		return l
	}
	set := func(dst *uint64, v uint64) {
		if v > 0 {
			*dst = v
		}
	}
	set(&l.EntriesPerEntity, p.GetMetadataMaxEntriesPerEntity())
	set(&l.KeyBytes, p.GetMetadataMaxKeyBytes())
	set(&l.ValueBytes, p.GetMetadataMaxValueBytes())
	set(&l.EntityBytes, p.GetMetadataMaxEntityBytes())
	set(&l.CommandBytes, p.GetMetadataMaxCommandBytes())
	l.IdempotencyTTL = time.Duration(p.GetIdempotencyTtlMicros()) * time.Microsecond
	return l
}

// checkLimits checks a batch against the limits before it reaches the
// ledger: transaction metadata and each account's metadata are entities, and
// the whole batch is one command, so the command limit counts the metadata of
// every transaction (ledger main f919af17d,
// internal/domain/processing/processor.go:285-288).
func checkLimits(l Limits, requests []*servicepb.Request) error {
	command := uint64(0)
	for i, r := range requests {
		tx := r.GetApply().GetAction().GetCreateTransaction()
		if tx == nil {
			continue
		}
		check := func(entity string, md map[string]*commonpb.MetadataValue) error {
			if uint64(len(md)) > l.EntriesPerEntity {
				return fmt.Errorf("%w: transaction %d: %s has %d metadata entries, the ledger allows %d", controlstate.ErrInvalid, i, entity, len(md), l.EntriesPerEntity)
			}
			size := uint64(0)
			for k, v := range md {
				vb := uint64(len(v.GetStringValue()))
				if uint64(len(k)) > l.KeyBytes {
					return fmt.Errorf("%w: transaction %d: %s: metadata key %q is longer than %d bytes", controlstate.ErrInvalid, i, entity, k, l.KeyBytes)
				}
				if vb > l.ValueBytes {
					return fmt.Errorf("%w: transaction %d: %s: metadata value %q is %d bytes, the ledger allows %d", controlstate.ErrInvalid, i, entity, k, vb, l.ValueBytes)
				}
				size += uint64(len(k)) + vb
			}
			if size > l.EntityBytes {
				return fmt.Errorf("%w: transaction %d: %s carries %d bytes of metadata, the ledger allows %d", controlstate.ErrInvalid, i, entity, size, l.EntityBytes)
			}
			command += size
			return nil
		}
		if err := check("the transaction", tx.GetMetadata()); err != nil {
			return err
		}
		for addr, md := range tx.GetAccountMetadata() {
			if err := check("account "+addr, md.GetValues()); err != nil {
				return err
			}
		}
	}
	if command > l.CommandBytes {
		return fmt.Errorf("%w: the batch carries %d bytes of metadata, the ledger allows %d per command", controlstate.ErrInvalid, command, l.CommandBytes)
	}
	return nil
}
