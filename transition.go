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

func (t *Transition) delta(a Address) *big.Int {
	if t.deltas[a] == nil {
		t.deltas[a] = new(big.Int)
	}
	return t.deltas[a]
}
func (t *Transition) credit(a Address, n Amount) {
	d := t.delta(a)
	d.Add(d, n.Units())
}
func (t *Transition) debit(a Address, n Amount) {
	d := t.delta(a)
	d.Sub(d, n.Units())
}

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
	if b == nil || v.height == math.MaxUint64 || b.Header.Height != v.height+1 || b.Header.PreviousBlockHash != v.tip {
		return nil, ErrParent
	}
	if err := b.CheckBodyWithRules(block.RulesFor(v.config)); err != nil {
		return nil, err
	}
	next := *v
	next.changed = make(map[string]struct{})
	next.records = tracked{v.records, next.changed}
	next.totals = v.totals.copy()
	if err := next.mature(b.Header.Height); err != nil {
		return nil, err
	}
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

func (t *Transition) Fees() Amount { return t.fees }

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

func (t *Transition) CheckRewards() error {
	h := t.block.Header.Height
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

func (t *Transition) Finish() (*ChangeSet, error) {
	if t.next == nil || t.subsidy == (Amount{}) {
		return nil, ErrReward
	}
	if err := t.CheckStake(); err != nil {
		return nil, err
	}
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
	v.records = v.records.(tracked).View
	return &ChangeSet{before: t.parent, after: v}, nil
}
