package controlstate_test

import (
	"testing"

	"github.com/stretchr/testify/assert"

	"github.com/formancehq/reconciliation/internal/controlstate"
)

// The content key is the identity a store replays a unit of work by: the same
// content gives the same key, and any difference in what is written another.
func TestContentKey(t *testing.T) {
	a, b := controlstate.Key{Kind: "alert", ID: "a"}, controlstate.Key{Kind: "alert", ID: "b"}
	unit := func(change func(*controlstate.UnitOfWork)) string {
		u := controlstate.UnitOfWork{
			Expect:  []controlstate.Precondition{{Key: a, Version: 1}, {Key: b, Version: 2}},
			Put:     []controlstate.Write{{Key: a, Fields: map[string]string{"x": "1", "y": "2"}, Move: map[string]int64{"OPEN": 1}}, {Key: b}},
			Records: []controlstate.Record{{Kind: "activity", Subject: a, Fields: map[string]string{"event": "e"}}, {Kind: "activity", Subject: b}},
			Claim:   &controlstate.Claim{Ref: "r", Subject: a, Fields: map[string]string{"fp": "f"}},
		}
		change(&u)
		return u.ContentKey()
	}
	base := unit(func(*controlstate.UnitOfWork) {})
	assert.Equal(t, base, unit(func(u *controlstate.UnitOfWork) {
		u.Expect[0], u.Expect[1] = u.Expect[1], u.Expect[0]
		u.Put[0], u.Put[1] = u.Put[1], u.Put[0]
	}), "preconditions and writes are sets")

	seen := map[string]string{base: "base"}
	for name, change := range map[string]func(*controlstate.UnitOfWork){
		"version":      func(u *controlstate.UnitOfWork) { u.Expect[0].Version = 3 },
		"field":        func(u *controlstate.UnitOfWork) { u.Put[0].Fields["x"] = "9" },
		"move":         func(u *controlstate.UnitOfWork) { u.Put[0].Move["OPEN"] = -1 },
		"record field": func(u *controlstate.UnitOfWork) { u.Records[0].Fields["event"] = "other" },
		"record kind":  func(u *controlstate.UnitOfWork) { u.Records[0].Kind = "capture" },
		"record order": func(u *controlstate.UnitOfWork) { u.Records[0], u.Records[1] = u.Records[1], u.Records[0] },
		"claim ref":    func(u *controlstate.UnitOfWork) { u.Claim.Ref = "s" },
		"claim field":  func(u *controlstate.UnitOfWork) { u.Claim.Fields["fp"] = "g" },
		"no claim":     func(u *controlstate.UnitOfWork) { u.Claim = nil },
	} {
		k := unit(change)
		assert.Empty(t, seen[k], "%s keeps the key", name)
		seen[k] = name
	}
}

// Deriving the key leaves the unit of work as the caller built it.
func TestContentKeyKeepsTheOrderOfTheUnit(t *testing.T) {
	a, b := controlstate.Key{Kind: "alert", ID: "a"}, controlstate.Key{Kind: "alert", ID: "b"}
	u := controlstate.UnitOfWork{Put: []controlstate.Write{{Key: b}, {Key: a}}}
	u.ContentKey()
	assert.Equal(t, b, u.Put[0].Key)
}
