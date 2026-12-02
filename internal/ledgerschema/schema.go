package ledgerschema

// Record metadata keys of the control-ledger layout (RFC 0022): a transaction
// that carries a record names its kind ("capture" or "activity"), its fields
// as a JSON object, and the rule it belongs to. internal/controlstate/ledgerstate
// writes them; the audit API reads them to label a write.
const (
	RecordMetaKind   = "cs_record_kind"
	RecordMetaFields = "cs_record_fields"
	RecordMetaRule   = "rule"
)
