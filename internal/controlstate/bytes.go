package controlstate

// MaxUnitBytes bounds the metadata of one unit of work, as Bytes measures
// it. The Ledger adapter commits a unit of work as one batch, and Ledger v3
// refuses a batch that carries more than 1 MiB of metadata, by default: the
// limit is per command, summed over every transaction of the batch (ledger
// main f919af17d, internal/domain/processing/processor.go:285-288,
// docs/technical/architecture/subsystems/admission/metadata-limits.md). A
// unit of work that grows with the data, such as an evaluation of a busy
// period, keeps under it; the quarter left is headroom.
const MaxUnitBytes = 768 << 10

// MaxUnitEntries bounds the entries of one unit of work, as WriteEntries counts
// them. Ledger v3 lists what a batch may touch before it proposes it, one entry
// per account field, balance and reference, and refuses a list of more than
// 4,096 (--max-execution-plan-size; ledger main 33b01bc66,
// internal/infra/plan/builder.go). Discovery does not tell the limit. The
// quarter left is headroom.
const MaxUnitEntries = 3072

// Bytes returns an upper bound of the metadata an adapter writes for the
// unit of work: the fields each write changes, its record and the claim, plus
// what an adapter adds to name them. The Ledger adapter's tests hold it to
// this bound.
func (u UnitOfWork) Bytes() int {
	n := 0
	for _, w := range u.Put {
		n += WriteBytes(w)
	}
	if c := u.Claim; c != nil {
		n += fieldsBytes(c.Fields)
	}
	return n
}

// WriteBytes is what a write adds to Bytes, its record included.
func WriteBytes(w Write) int {
	n := fieldsBytes(w.Changes())
	if w.Record != nil {
		n += nameBytes + len(w.Record.Kind) + fieldsBytes(w.Record.Fields)
	}
	return n
}

// WriteEntries is what a write adds to the entries of a unit of work: one per
// field it changes, then its balances and its reference. Its record adds none.
func WriteEntries(w Write) int { return len(w.Changes()) + 4 }

// nameBytes covers what an adapter adds to a name: a prefix, or the field
// that holds a record's kind.
const nameBytes = 16

func fieldsBytes(fields map[string]string) int {
	n := 0
	for k, v := range fields {
		n += nameBytes + len(k) + len(v)
	}
	return n
}
