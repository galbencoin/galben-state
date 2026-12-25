package state

import (
	"encoding/binary"
	"math/big"

	"galben.org/node/internal/monetary"
)

func (v *View) addBalance(a Address, delta *big.Int) error {
	n := v.Balance(a).Units()
	n.Add(n, delta)
	if n.Sign() < 0 {
		return ErrBalance
	}
	amount, err := monetary.FromUnits(n)
	if err != nil {
		return err
	}
	v.set(accountKey(balance, a), amount)
	v.totals.available.Add(v.totals.available, delta)
	return nil
}

func (v *View) schedule(kind string, h uint64, a Address, n Amount) error {
	if n == (Amount{}) {
		return nil
	}
	k := kind + heightKey(h) + string(a[:])
	prev, _ := v.records.Get(k)
	sum, err := prev.Add(n)
	if err != nil {
		return err
	}
	v.records = v.records.Put(k, sum)
	t := v.totals.immature
	if kind == deposit {
		t = v.totals.locked
	}
	t.Add(t, n.Units())
	return nil
}

// Process only the due buckets, before checking PoS funding or spending.
func (v *View) mature(h uint64) error {
	for _, kind := range []string{deposit, reward} {
		var err error
		v.records.Range(kind, prefixEnd(kind), func(k string, n Amount) bool {
			if binary.BigEndian.Uint64([]byte(k[1:9])) > h {
				return false
			}
			a := Address([]byte(k[9:]))
			err = v.addBalance(a, n.Units())
			if err != nil {
				return false
			}
			t := v.totals.immature
			if kind == deposit {
				t = v.totals.locked
			}
			t.Sub(t, n.Units())
			v.records = v.records.Delete(k)
			return true
		})
		if err != nil {
			return err
		}
	}
	return nil
}

type Account struct{ AvailableBalance, LockedBalance, ImmatureBalance Amount }

func (v *View) Account(a Address) Account {
	out := Account{AvailableBalance: v.Balance(a)}
	for kind, dst := range map[string]*Amount{deposit: &out.LockedBalance, reward: &out.ImmatureBalance} {
		// Both maturity intervals in version 1 are one block.
		*dst, _ = v.records.Get(kind + heightKey(v.height+1) + string(a[:]))
	}
	return out
}

func (v *View) withdraw(id ID, n Amount) error {
	left, ok := v.Reserve(id)
	if !ok || left.Cmp(n) < 0 {
		return ErrReserve
	}
	remaining, err := left.Sub(n)
	if err != nil {
		return err
	}
	v.records = v.records.Put(reserve+string(id[:]), remaining)
	v.totals.reserved.Sub(v.totals.reserved, n.Units())
	return nil
}
