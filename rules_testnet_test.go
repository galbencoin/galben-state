//go:build testnet

// Stake lock with experimental rules.

package state

import (
	"testing"

	"galben.org/node/internal/block"
	"galben.org/node/internal/monetary"
)

func TestStakeLock(t *testing.T) {
	for _, lock := range []uint64{1, 3} {
		r := block.DefaultRules()
		r.StakeLockBlocks = lock
		f := setup(t, r)
		v := f.next(t, f.next(t, f.initial), f.stake(40_000, 1))
		free := int64(monetary.InitialBlockSubsidy - 40_001)
		immature := int64(monetary.InitialBlockSubsidy + 1)
		for h := uint64(2); h < 2+lock; h++ {
			expectAccount(t, v, f.address, free, 40_000, immature)
			next := free + immature
			if h+1 == 2+lock {
				next += 40_000
			}
			if got := v.NextFunds(f.address).Int64(); got != next {
				t.Fatal("next funds", lock, h, got, next)
			}
			if err := must(restore(v)).Audit(); err != nil {
				t.Fatal(err)
			}
			free, immature = free+immature, monetary.InitialBlockSubsidy
			v = f.next(t, v)
		}
		expectAccount(t, v, f.address, free+40_000, 0, immature)
	}
}
