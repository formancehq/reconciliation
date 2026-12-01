package ledgerschema

// Activity metadata keys the audit API reads to label a control-ledger
// transaction (internal/ledger.auditLabels). The prototype's chart, metadata
// schema and indexes were removed with it (9d890450); the control-ledger
// layout lives in internal/controlstate/ledgerstate.
const (
	ActivityMetaKind            = "activity_kind"
	ActivityMetaRule            = "activity_rule_id"
	ActivityMetaAt              = "activity_occurred_at"
	ActivityMetaContractVersion = "activity_contract_version"
	ActivityMetaCorrelation     = "activity_correlation_id"
	ActivityMetaPayload         = "activity_payload"
)
