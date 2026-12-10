package commonpb

func TxBuiltinIndexID(b TransactionBuiltinIndex) *IndexID {
	return &IndexID{Kind: &IndexID_TxBuiltin{TxBuiltin: b}}
}

func MetadataIndexIDFor(target TargetType, key string) *IndexID {
	return &IndexID{Kind: &IndexID_Metadata{Metadata: &MetadataIndexID{Target: target, Key: key}}}
}

func TxMetadataIndexID(key string) *IndexID {
	return MetadataIndexIDFor(TargetType_TARGET_TYPE_TRANSACTION, key)
}

func AccountMetadataIndexID(key string) *IndexID {
	return MetadataIndexIDFor(TargetType_TARGET_TYPE_ACCOUNT, key)
}
