package controlstate

import "encoding/json"

// MaxUnitBytes bounds the metadata of one unit of work, as Bytes measures
// it. The Ledger adapter commits a unit of work as one batch, and Ledger v3
// refuses a batch that carries more than 1 MiB of metadata, by default: the
// limit is per command, summed over every transaction of the batch (ledger
// main f919af17d, internal/domain/processing/processor.go:285-288,
// docs/technical/architecture/subsystems/admission/metadata-limits.md). A
// unit of work that grows with the data, such as an evaluation of a busy
// period, keeps under it; the quarter left is headroom.
const MaxUnitBytes = 768 << 10

// Bytes returns an upper bound of the metadata an adapter writes for the
// unit of work: every field, live field and claim field, encoded, plus what
// each entry costs besides its fields (the keys that name and index it).
// The Ledger adapter's tests hold it to this bound.
func (u UnitOfWork) Bytes() int {
	n := 0
	written := make(map[Key]bool, len(u.Put))
	for _, w := range u.Put {
		written[w.Key] = true
		n += WriteBytes(w)
	}
	for _, p := range u.Expect {
		if !written[p.Key] {
			n += entryBytes(p.Key) // a precondition without a write
		}
	}
	for _, b := range u.Bumps {
		n += BumpBytes(b)
	}
	for _, r := range u.Records {
		n += RecordBytes(r)
	}
	if c := u.Claim; c != nil {
		n += entryBytes(c.Subject) + len(c.Ref)
		for k, v := range c.Fields {
			n += fieldBytes + len(k) + len(v)
		}
	}
	return n
}

// WriteBytes is what a write adds to Bytes.
func WriteBytes(w Write) int {
	// The key names the entity a second time, and the fields a list filters
	// on are copied beside the fields: identifiers, all shorter than the key.
	return 4*entryBytes(w.Key) + encodedBytes(w.Fields)
}

// BumpBytes is what a bump adds to Bytes.
func BumpBytes(b Bump) int {
	n := entryBytes(b.Key)
	for k, v := range b.Live {
		n += fieldBytes + len(k) + len(v)
	}
	return n
}

// RecordBytes is what a record adds to Bytes.
func RecordBytes(r Record) int {
	return 2*entryBytes(r.Subject) + encodedBytes(r.Fields)
}

// entryBytes is what an entry costs besides its fields: its key, and the
// names and short values the adapter adds to name and index it.
func entryBytes(k Key) int { return 128 + len(k.Kind) + len(k.ID) }

// fieldBytes covers the prefix an adapter adds to a field name.
const fieldBytes = 16

func encodedBytes(fields map[string]string) int {
	b, _ := json.Marshal(fields) // a map of strings always encodes
	return len(b)
}
