package service

import (
	"encoding/json"
	"fmt"
)

// Bounds on what people type into a rule or an alert action. An alert keeps
// its fields in one control-ledger value of at most 16 KiB, next to its
// evidence; these keep the text a person adds small enough that an alert
// always fits (alertlife.FitAlert is the last line), and refuse the rest
// with a 400 that names the limit, instead of a write that fails later.
const (
	// MaxNoteBytes bounds the note of an acknowledgement, a resolution, an
	// acceptance or a snooze.
	MaxNoteBytes = 1024
	// MaxActorBytes bounds who acts: the declared `by`, and the token subject.
	MaxActorBytes = 256
	// MaxLabels and MaxLabelsBytes bound a rule's labels, which every alert
	// of the rule carries; MaxLabelsBytes is their JSON encoding.
	MaxLabels      = 32
	MaxLabelsBytes = 1024
	// MaxTransactionRefs bounds the bookings a resolution cites, and
	// MaxRefBytes the ledger name and the reference of each.
	MaxTransactionRefs = 10
	MaxRefBytes        = 128
)

func checkNote(op, note string) error {
	if len(note) > MaxNoteBytes {
		return fmt.Errorf("%w: %s: 'note' is %d bytes, at most %d", ErrValidation, op, len(note), MaxNoteBytes)
	}
	return nil
}

func checkLabels(labels map[string]string) error {
	if len(labels) > MaxLabels {
		return fmt.Errorf("labels: %d labels, at most %d", len(labels), MaxLabels)
	}
	b, err := json.Marshal(labels)
	if err != nil {
		return fmt.Errorf("labels: %w", err)
	}
	if len(b) > MaxLabelsBytes {
		return fmt.Errorf("labels: %d bytes encoded, at most %d", len(b), MaxLabelsBytes)
	}
	return nil
}
