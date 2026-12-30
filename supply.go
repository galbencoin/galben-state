package state

import "math/big"

type totals struct{ issued, available, locked, immature, reserved *big.Int }

func newTotals() totals {
	return totals{new(big.Int), new(big.Int), new(big.Int), new(big.Int), new(big.Int)}
}
func clone(n *big.Int) *big.Int { return new(big.Int).Set(n) }
func (t totals) copy() totals {
	return totals{clone(t.issued), clone(t.available), clone(t.locked), clone(t.immature), clone(t.reserved)}
}

// Supply lists monetary totals in minimum units. NetSupply equals TotalSupply
// because nothing is burned. CirculatingSupply adds AvailableSupply and
// ImmatureSupply. It excludes LockedSupply, held in stake deposits, and
// RemainingGenesisSupply, not yet withdrawn from the genesis reserves.
type Supply struct {
	TotalSupply, NetSupply, BurnedSupply, RemainingGenesisSupply     *big.Int
	CirculatingSupply, AvailableSupply, LockedSupply, ImmatureSupply *big.Int
}

func (v *View) Supply() Supply {
	t := v.totals.copy()
	circulating := new(big.Int).Add(t.available, t.immature)
	return Supply{t.issued, clone(t.issued), new(big.Int), t.reserved, circulating, t.available, t.locked, t.immature}
}
func (t totals) check() error {
	sum := new(big.Int)
	for _, n := range []*big.Int{t.available, t.locked, t.immature, t.reserved} {
		if n.Sign() < 0 {
			return ErrConservation
		}
		sum.Add(sum, n)
	}
	if sum.Cmp(t.issued) != 0 {
		return ErrConservation
	}
	return nil
}

// Audit recomputes all monetary categories independently of the running counters.
func (v *View) Audit() error {
	for prefix, want := range map[string]*big.Int{balance: v.totals.available, deposit: v.totals.locked, reward: v.totals.immature, reserve: v.totals.reserved} {
		sum := new(big.Int)
		v.records.Range(prefix, prefixEnd(prefix), func(_ string, n Amount) bool { sum.Add(sum, n.Units()); return true })
		if sum.Cmp(want) != 0 {
			return ErrConservation
		}
	}
	return v.totals.check()
}
