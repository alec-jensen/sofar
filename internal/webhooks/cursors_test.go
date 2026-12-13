package webhooks

import (
	"testing"
	"time"
)

// The same instant in two zone values is the same position: no write on a quiet minute.
func TestS19_18_CursorsCompareInstantsNotZones(t *testing.T) {
	at := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	a := cursors{Txns: at, Events: 3, Started: true}
	b := a
	b.Txns = at.In(time.FixedZone("same-as-utc", 0))
	if !a.same(b) {
		t.Fatal("the same instant in another zone value must count as unchanged")
	}
	b.Events = 4
	if a.same(b) {
		t.Fatal("a moved position must count as changed")
	}
}
