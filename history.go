package state

import (
	"encoding/binary"

	"galben.org/node/internal/transaction"
)

// History is the replay protection record of one address. It holds the latest
// accepted timestamp and the last height at which that entry still applies.
type History struct{ Timestamp, ExpiryHeight uint64 }

// history reads an unexpired record. An expired entry can remain in storage
// until cleanup removes it, so the height is always checked here.
func (v *View) history(k string) (History, bool) {
	raw, ok := v.records.Get(k)
	if !ok {
		return History{}, false
	}
	// The 16-byte value packs the timestamp and the expiry height.
	h := History{binary.BigEndian.Uint64(raw[:8]), binary.BigEndian.Uint64(raw[8:])}
	if h.ExpiryHeight <= v.height {
		return History{}, false
	}
	return h, true
}

// TransferHistory returns the active record of a as a sender.
func (v *View) TransferHistory(a Address) (History, bool) { return v.history(accountKey(transfer, a)) }

// WithdrawalHistory returns the active record of a as a withdrawal recipient.
func (v *View) WithdrawalHistory(a Address) (History, bool) {
	return v.history(accountKey(withdrawal, a))
}

// The working view stays at the parent's height until all entries have run.
func (v *View) advance(k string, ts, until uint64) error {
	if err := transaction.CheckValidity(v.height+1, until); err != nil {
		return err
	}
	if old, ok := v.history(k); ok {
		if ts <= old.Timestamp {
			return ErrHistory
		}
		// Keep the later expiry, so that an earlier transaction with a longer
		// validity cannot be replayed after the new one expires.
		until = max(until, old.ExpiryHeight)
		v.records = v.records.Delete(expiry + heightKey(old.ExpiryHeight) + k)
	}
	var raw Amount
	binary.BigEndian.PutUint64(raw[:8], ts)
	binary.BigEndian.PutUint64(raw[8:], until)
	// Store the record and an index entry ordered by expiry height.
	v.records = v.records.Put(k, raw).Put(expiry+heightKey(until)+k, Amount{})
	return nil
}

// Expiry is logical at close. Physical cleanup is bounded and may lag.
// An old index entry must never delete a subsequently renewed history.
func (v *View) cleanup(limit int) {
	v.records.Range(expiry, prefixEnd(expiry), func(index string, _ Amount) bool {
		h := binary.BigEndian.Uint64([]byte(index[1:9]))
		if h > v.height || limit == 0 {
			return false
		}
		k := index[9:]
		if raw, ok := v.records.Get(k); ok && binary.BigEndian.Uint64(raw[8:]) == h {
			v.records = v.records.Delete(k)
		}
		v.records = v.records.Delete(index)
		limit--
		return true
	})
}
