package ledgerschema

// Record metadata keys of the control-ledger layout (RFC 0022): a transaction
// that carries a record names its kind ("capture" or "activity") and its
// fields as a JSON object. internal/controlstate/ledgerstate writes and reads
// them.
const (
	RecordMetaKind   = "cs_record_kind"
	RecordMetaFields = "cs_record_fields"
)
