package engine

import (
	"testing"
)

func TestSumAccountMetadataInt(t *testing.T) {
	accts := []Account{
		{Address: "mirror:a", Metadata: map[string]string{"ext": "1000"}},
		{Address: "mirror:b", Metadata: map[string]string{"ext": " 250 "}}, // trimmed
	}
	got, err := SumAccountMetadataInt(accts, "ext")
	if err != nil {
		t.Fatalf("SumAccountMetadataInt: %v", err)
	}
	if got.String() != "1250" {
		t.Errorf("sum = %s, want 1250", got)
	}
}

func TestSumAccountMetadataInt_MissingKey(t *testing.T) {
	accts := []Account{{Address: "mirror:a", Metadata: map[string]string{"other": "1"}}}
	if _, err := SumAccountMetadataInt(accts, "ext"); err == nil {
		t.Fatal("expected error on missing key, got nil")
	}
}

func TestSumAccountMetadataInt_NonInteger(t *testing.T) {
	accts := []Account{{Address: "mirror:a", Metadata: map[string]string{"ext": "12.5"}}}
	if _, err := SumAccountMetadataInt(accts, "ext"); err == nil {
		t.Fatal("expected error on non-integer value, got nil")
	}
}

func TestValidAssetCode(t *testing.T) {
	valid := []string{
		"USD", "USDC", "EURC", "A", "BTC", "USD/2", "EURC/6", "BTC/8",
		"USD/1", "USD/255", "A0", "ABCDEFGHIJKLMNOPQ", // 17-char base (max)
	}
	for _, s := range valid {
		if !ValidAssetCode(s) {
			t.Errorf("ValidAssetCode(%q) = false, want true", s)
		}
	}

	invalid := []string{
		"",                   // empty
		"usd",                // lowercase base
		"usdc",               // lowercase
		"1USD",               // leading digit
		"USD_TOKEN",          // underscore not allowed by the ledger's core validator
		"US-D",               // hyphen
		"USD/",               // empty precision
		"USD/0",              // precision zero
		"USD/02",             // leading zero
		"USD/256",            // precision above 255
		"USD/2/3",            // second slash
		"USD/x",              // non-numeric precision
		"ABCDEFGHIJKLMNOPQR", // 18-char base (over max)
		"updated_at",         // sidecar suffix
		"note",               // typo suffix (lowercase)
		" USD",               // leading space
	}
	for _, s := range invalid {
		if ValidAssetCode(s) {
			t.Errorf("ValidAssetCode(%q) = true, want false", s)
		}
	}
}

// TestEvaluate_MetadataInt exercises the metadataInt builtin end-to-end through
// the kernel: it reads an integer metadata field off the matched accounts and
// sums it, so a mirror account carrying a synced balance reconciles against a
// hardcoded expectation.
