// Listing of the genesis issuances.

package state

import (
	"bytes"
	"testing"

	"galben.org/node/internal/monetary"
	"galben.org/node/internal/protocol"
)

func TestReserves(t *testing.T) {
	f := setup(t, protocol.BlockRules{})
	list := func(v *View) map[ID]Amount {
		found := make(map[ID]Amount)
		var last ID
		v.Reserves(func(id ID, n Amount) bool {
			if len(found) != 0 && bytes.Compare(last[:], id[:]) >= 0 {
				t.Fatal("issuances out of order")
			}
			last = id
			found[id] = n
			return true
		})
		return found
	}
	found := list(f.initial)
	if len(found) != monetary.GenesisTransactionCount {
		t.Fatal("wrong number of issuances", len(found))
	}
	for _, id := range f.sources {
		if found[id] != units(monetary.GenesisInitialAmount) {
			t.Fatal("wrong initial amount", found[id])
		}
	}
	// One partial and one complete withdrawal.
	v := f.next(t, f.initial, f.withdraw(0, 1, 20, Address{7}, 40_000_000), f.withdraw(1, 2, 20, Address{7}, monetary.GenesisInitialAmount))
	found = list(v)
	if len(found) != monetary.GenesisTransactionCount || found[f.sources[0]] != units(monetary.GenesisInitialAmount-40_000_000) || found[f.sources[1]] != (Amount{}) || found[f.sources[2]] != units(monetary.GenesisInitialAmount) {
		t.Fatal("wrong remaining amounts")
	}
	visits := 0
	v.Reserves(func(ID, Amount) bool { visits++; return visits < 3 })
	if visits != 3 {
		t.Fatal("the scan did not stop", visits)
	}
}
