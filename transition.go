package state

import (
	"math"
	"math/big"

	"galben.org/node/internal/block"
	"galben.org/node/internal/chain"
	"galben.org/node/internal/identity"
	"galben.org/node/internal/monetary"
	"galben.org/node/internal/poas/pos"
	"galben.org/node/internal/transaction"
)

// Transition is private to one validation attempt. Only the validator publishes
// its final ChangeSet after signatures, PoW, ASR and conservation have passed.
type Transition struct {
	parent, next     *View
	block            *block.Block
	deltas           map[Address]*big.Int
	staker           Address
	stake, stakeCost big.Int
	fees             Amount
	subsidy          Amount
}

// delta returns the accumulated balance change of a, creating it if needed.
func (t *Transition) delta(a Address) *big.Int {
	if t.deltas[a] == nil {
		t.deltas[a] = new(big.Int)
	}
	return t.deltas[a]
}

// credit adds n to the pending change of a.
func (t *Transition) credit(a Address, n Amount) {
	d := t.delta(a)
	d.Add(d, n.Units())
}

// debit subtracts n from the pending change of a.
func (t *Transition) debit(a Address, n Amount) {
	d := t.delta(a)
	d.Sub(d, n.Units())
}

// transferFunds records a transfer or batch transfer. Balances are not
// checked here, because later credits in the same block can cover the
// payment.
func (t *Transition) transferFunds(key identity.PublicKey, ts, until uint64, rs []transaction.Recipient, fee Amount) error {
	a := identity.DeriveAddress(key)
	if err := t.next.advance(accountKey(transfer, a), ts, until); err != nil {
		return err
	}
	for _, r := range rs {
		t.debit(a, r.Amount)
		t.credit(r.RecipientAddress, r.Amount)
	}
	t.debit(a, fee)
	return nil
}

// entry applies the effects of one transaction. Subsidy and fee payments are
// handled later by CheckRewards and Finish.
func (t *Transition) entry(tx transaction.Transaction) error {
	switch x := tx.(type) {
	case *transaction.Transfer:
		return t.transferFunds(x.SenderPublicKey, x.Timestamp, x.ValidUntilHeight, []transaction.Recipient{{RecipientAddress: x.RecipientAddress, Amount: x.Amount}}, x.Fee)
	case *transaction.BatchTransfer:
		return t.transferFunds(x.SenderPublicKey, x.Timestamp, x.ValidUntilHeight, x.Recipients, x.Fee)
	case *transaction.GenesisWithdrawal:
		if err := t.next.advance(accountKey(withdrawal, x.RecipientAddress), x.Timestamp, x.ValidUntilHeight); err != nil {
			return err
		}
		if err := t.next.withdraw(x.GenesisTransactionHash, x.Amount); err != nil {
			return err
		}
		t.credit(x.RecipientAddress, x.Amount)
	case *transaction.StakeDeposit:
		a := identity.DeriveAddress(x.SenderPublicKey)
		// All deposits in a block must come from the same account.
		if t.stake.Sign() > 0 && t.staker != a {
			return ErrStake
		}
		t.staker = a
		t.stake.Add(&t.stake, x.Amount.Units())
		t.stakeCost.Add(&t.stakeCost, monetary.Sum(x.Amount, x.Fee))
		t.debit(a, x.Amount)
		t.debit(a, x.Fee)
	}
	return nil
}

// Prepare evaluates all payments together. A credit in this block may cover
// a transfer, but the staker must already have the deposit and its fee.
func (v *View) Prepare(b *block.Block) (*Transition, error) {
	if !v.extends(b) {
		return nil, ErrParent
	}
	c, err := b.Check(block.RulesFor(v.config))
	if err != nil {
		return nil, err
	}
	return v.PrepareChecked(c)
}

// extends reports whether b is a child of this view.
func (v *View) extends(b *block.Block) bool {
	return b != nil && v.height != math.MaxUint64 && b.Header.Height == v.height+1 && b.Header.PreviousBlockHash == v.tip
}

// PrepareChecked is Prepare for a body that was already checked with the rules
// of this network.
func (v *View) PrepareChecked(c block.Checked) (*Transition, error) {
	b := c.Block()
	if !v.extends(b) {
		return nil, ErrParent
	}
	if c.Rules() != block.RulesFor(v.config) {
		return nil, ErrContext
	}
	// Work on a shallow copy with its own counters and key tracking.
	next := *v
	next.changed = make(map[string]struct{})
	next.records = tracked{v.records, next.changed}
	next.totals = v.totals.copy()
	if err := next.mature(b.Header.Height); err != nil {
		return nil, err
	}
	// Balance changes accumulate in deltas and are applied once at the end.
	t := &Transition{parent: v, next: &next, block: b, deltas: make(map[Address]*big.Int)}
	fees, err := transaction.TotalFees(b.Body)
	if err != nil {
		return nil, err
	}
	t.fees = fees
	for _, tx := range b.Body {
		if err := t.entry(tx); err != nil {
			return nil, err
		}
	}
	// The balance still excludes the payments of this block, so the staker
	// must own the deposit and its fee in advance.
	if next.Balance(t.staker).Units().Cmp(&t.stakeCost) < 0 {
		return nil, ErrStake
	}
	for a, d := range t.deltas {
		if err := next.addBalance(a, d); err != nil {
			return nil, err
		}
	}
	t.deltas = nil
	return t, nil
}

// Fees returns the total fees paid by the transactions of the block.
func (t *Transition) Fees() Amount { return t.fees }

// CheckStake compares the deposits with the minimum for this height.
func (t *Transition) CheckStake() error {
	required, err := pos.RequiredStakeFrom(t.block.Header.Height, block.RulesFor(t.parent.config).StakeActivationHeight)
	if err != nil {
		return err
	}
	if t.stake.Cmp(required.Units()) < 0 {
		return ErrStake
	}
	return nil
}

// CheckRewards requires the exact subsidy and fee payments. It must run
// before Finish, which uses the subsidy recorded here.
func (t *Transition) CheckRewards() error {
	h := t.block.Header.Height
	// The fee history is only needed after the first complete window.
	var history []Amount
	if h > monetary.SubsidyFeeWindow {
		var err error
		history, err = t.parent.FeeHistory()
		if err != nil {
			return err
		}
	}
	base, err := monetary.BlockSubsidy(h, history)
	if err != nil {
		return err
	}
	if t.block.Body[0].(*transaction.BlockSubsidy).Amount != base || t.block.Body[1].(*transaction.FeePayment).Amount != t.fees {
		return ErrReward
	}
	t.subsidy = base
	return nil
}

// Finish schedules the deposit and the rewards, closes the block and returns
// the change. The transition cannot be used again.
func (t *Transition) Finish() (*ChangeSet, error) {
	if t.next == nil || t.subsidy == (Amount{}) {
		return nil, ErrReward
	}
	if err := t.CheckStake(); err != nil {
		return nil, err
	}
	// Detach the working view so that a second call fails.
	v := t.next
	t.next = nil
	b := t.block
	h := b.Header.Height
	if t.stake.Sign() > 0 {
		release, err := pos.ReleaseAfter(h, block.RulesFor(v.config).StakeLockBlocks)
		if err != nil {
			return nil, err
		}
		amount, err := monetary.FromUnits(&t.stake)
		if err != nil {
			return nil, err
		}
		if err := v.schedule(deposit, release, t.staker, amount); err != nil {
			return nil, err
		}
	}
	if h > math.MaxUint64-monetary.RewardMaturityBlocks {
		return nil, monetary.ErrOverflow
	}
	maturity := h + monetary.RewardMaturityBlocks
	if err := v.schedule(reward, maturity, b.Body[0].(*transaction.BlockSubsidy).RecipientAddress, t.subsidy); err != nil {
		return nil, err
	}
	if err := v.schedule(reward, maturity, b.Body[1].(*transaction.FeePayment).RecipientAddress, t.fees); err != nil {
		return nil, err
	}
	// Only the subsidy creates new units. Fees change hands.
	v.totals.issued.Add(v.totals.issued, t.subsidy.Units())
	if err := v.totals.check(); err != nil {
		return nil, err
	}
	work, err := chain.AccumulatedWork(t.parent.work, h, b.Header.PowTarget)
	if err != nil {
		return nil, err
	}
	v.work = work
	v.height, v.tip = h, b.Hash
	v.headers = v.headers.Put(heightKey(h), newHeaderRecord(&b.Header, b.Hash))
	v.records = v.records.Put(feeKey(h), t.fees)
	v.cleanup(block.MaxTransactionsPerBlock)
	// Remove the tracking wrapper. The published view keeps the plain tree
	// and the set of changed keys.
	v.records = v.records.(tracked).View
	return &ChangeSet{after: v}, nil
}
