// Expiry of the payment history and rotation of the fee window.

package state

import (
	"galben.org/node/internal/protocol"
	"galben.org/node/internal/storage/memory"
	"testing"
)

func TestExpiryAndCleanup(t *testing.T) {
	a := Address{1}
	k := accountKey(transfer, a)
	v := View{records: memory.New[Amount](), height: 99}
	if err := v.advance(k, 0, 2115); err != nil {
		t.Fatal(err)
	}
	if err := v.advance(k, 0, 100); err != ErrHistory {
		t.Fatal(err)
	}
	if err := v.advance(k, 1, 100); err != nil {
		t.Fatal(err)
	}
	if h, ok := v.TransferHistory(a); !ok || h.Timestamp != 1 || h.ExpiryHeight != 2115 {
		t.Fatal(h)
	}
	if err := v.advance(accountKey(withdrawal, a), 0, 100); err != nil {
		t.Fatal(err)
	}
	v.height = 100
	if _, ok := v.WithdrawalHistory(a); ok {
		t.Fatal("expired withdrawal")
	}
	v.height = 2114
	if err := v.advance(k, 1, 2115); err != ErrHistory {
		t.Fatal("inclusive expiry")
	}
	old := v
	v.height = 2115
	if _, ok := v.TransferHistory(a); ok {
		t.Fatal("expired transfer")
	}
	if err := v.advance(k, 0, 2116); err != nil {
		t.Fatal(err)
	}
	v.cleanup(10)
	if _, ok := v.TransferHistory(a); !ok {
		t.Fatal("stale index removed new history")
	}
	if _, ok := old.TransferHistory(a); !ok {
		t.Fatal("rollback lost history")
	}
	v.height = 2116
	v.cleanup(10)
	if _, ok := v.records.Get(k); ok {
		t.Fatal("stale record")
	}
}

func TestRollingFeesAndAudit(t *testing.T) {
	v := View{records: memory.New[Amount](), totals: newTotals()}
	for i := uint64(1); i <= 2020; i++ {
		v.records = v.records.Put(feeKey(i), Amount{15: byte(i)})
		v.height = i
	}
	f, err := v.FeeHistory()
	if err != nil || len(f) != 2016 || f[0][15] != 5 || f[2015][15] != 228 {
		t.Fatal(err, len(f))
	}
	v.records = v.records.Put(accountKey(balance, Address{0xff}), Amount{15: 1})
	if v.Audit() != ErrConservation {
		t.Fatal("inconsistent balances")
	}
}

func TestCleanupLimit(t *testing.T) {
	v := &View{records: memory.New[Amount]()}
	for i := range 5 {
		if err := v.advance(accountKey(transfer, Address{byte(i + 1)}), 1, uint64(i+1)); err != nil {
			t.Fatal(err)
		}
	}
	count := func() (n int) {
		v.records.Range("", "\xff", func(string, Amount) bool { n++; return true })
		return n
	}
	v.height = 4
	// Each history has one index entry. The oldest are removed first.
	for _, want := range []int{6, 2, 2} {
		v.cleanup(2)
		if got := count(); got != want {
			t.Fatal("records left", got, want)
		}
	}
	if h, ok := v.TransferHistory(Address{5}); !ok || h.ExpiryHeight != 5 {
		t.Fatal("active history removed")
	}
}

func TestFinishRemovesExpiredHistory(t *testing.T) {
	f := setup(t, protocol.BlockRules{})
	a := Address{2}
	k := accountKey(withdrawal, a)
	v := f.next(t, f.initial, f.withdraw(0, 1, 2, a, 10_000))
	if _, ok := v.records.Get(k); !ok {
		t.Fatal("missing history")
	}
	closed := f.next(t, v)
	for _, key := range []string{k, expiry + heightKey(2) + k} {
		if _, ok := closed.records.Get(key); ok {
			t.Fatal("expired record kept")
		}
	}
	if _, ok := v.WithdrawalHistory(a); !ok {
		t.Fatal("cleanup changed the parent")
	}
}
