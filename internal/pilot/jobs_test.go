package pilot

import (
	"strings"
	"testing"
)

func TestSealedWork(t *testing.T) {
	a := App{StorageKey: strings.Repeat("a", 48)}
	blob, e := a.seal("id", Input{Title: "private"})
	var in Input
	if e != nil || a.open("id", blob, &in) != nil || in.Title != "private" {
		t.Fatal("restore")
	}
	if a.open("other", blob, &in) == nil {
		t.Fatal("substitution")
	}
	blob[0] ^= 1
	if a.open("id", blob, &in) == nil {
		t.Fatal("tamper")
	}
}
