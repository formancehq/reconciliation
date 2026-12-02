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

// Activity metadata keys the prototype store wrote on every control-ledger
// transaction. The audit API still reads them, so entries written before the
// prototype was removed (9d890450) keep their labels.
const (
	ActivityMetaKind            = "activity_kind"
	ActivityMetaRule            = "activity_rule_id"
	ActivityMetaAt              = "activity_occurred_at"
	ActivityMetaContractVersion = "activity_contract_version"
	ActivityMetaCorrelation     = "activity_correlation_id"
	ActivityMetaPayload         = "activity_payload"
)
