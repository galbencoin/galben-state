// Application of blocks: payments, stake, rewards and reversal.

package state

import (
	"bytes"
	"errors"
	"math/big"
	"testing"

	"galben.org/node/internal/block"
	"galben.org/node/internal/identity"
	"galben.org/node/internal/monetary"
	"galben.org/node/internal/poas/pos"
	"galben.org/node/internal/protocol"
	"galben.org/node/internal/transaction"
)

func must[T any](v T, err error) T {
	if err != nil {
		panic(err)
	}
	return v
}

func units(n int64) Amount { return must(monetary.FromUnits(big.NewInt(n))) }

// fixture builds blocks with correct rewards. Prepare does not verify
// signatures or proofs, so only the genesis block needs a real key.
type fixture struct {
	key     identity.PublicKey
	address Address
	sources []ID
	initial *View
}

func setup(t testing.TB, rules protocol.BlockRules) fixture {
	t.Helper()
	sk := must(identity.GenerateKey())
	id := block.ChainID{1}
	g := &block.Block{Header: block.Header{Version: block.Version, PublicKey: sk.PublicKey(), TransactionCount: monetary.GenesisTransactionCount}}
	for range monetary.GenesisTransactionCount {
		g.Body = append(g.Body, must(transaction.NewGenesisIssuance()))
	}
	ctx := g.Header.Context(id)
	g.Header.MerkleRoot = must(g.Body.MerkleRoot(&ctx))
	if err := g.Sign(id, sk); err != nil {
		t.Fatal(err)
	}
	cfg := protocol.NetworkConfig{Mode: protocol.CompiledNetworkMode, ChainID: id, GenesisBlockHash: g.Hash, Consensus: protocol.Consensus{BaseDifficulty: 2, DifficultyGrowthInterval: 105120}, Rules: rules}
	f := fixture{key: identity.PublicKey{1}, initial: must(Initial(cfg, g))}
	f.address = identity.DeriveAddress(f.key)
	for _, tx := range g.Body {
		f.sources = append(f.sources, must(ctx.Hash(tx)))
	}
	return f
}

func (f fixture) withdraw(source int, ts, until uint64, to Address, n int64) transaction.Transaction {
	return must(transaction.NewGenesisWithdrawal(ts, until, f.sources[source], transaction.Recipient{RecipientAddress: to, Amount: units(n)}))
}

func pay(key identity.PublicKey, ts, until uint64, to Address, n, fee int64) transaction.Transaction {
	return must(transaction.NewTransfer(ts, until, key, transaction.Recipient{RecipientAddress: to, Amount: units(n)}, units(fee)))
}

func (f fixture) stake(n, fee int64) transaction.Transaction {
	return must(transaction.NewStakeDeposit(f.key, units(n), units(fee)))
}

// child pays the exact subsidy and fees to the fixture address.
func (f fixture) child(p *View, extra ...transaction.Transaction) *block.Block {
	h := p.Height() + 1
	body := append(block.Body{
		must(transaction.NewBlockSubsidy(transaction.Recipient{RecipientAddress: f.address, Amount: must(monetary.BlockSubsidy(h, must(p.FeeHistory())))})),
		must(transaction.NewFeePayment(transaction.Recipient{RecipientAddress: f.address, Amount: must(transaction.TotalFees(extra))})),
	}, extra...)
	b := &block.Block{Body: body, Header: block.Header{
		Version: block.Version, Height: h, PreviousBlockHash: p.Tip(), Timestamp: h * block.MinimumBlockInterval,
		TransactionCount: uint32(len(body)), PowTarget: [block.TargetSize]byte{1},
	}}
	b.Hash = must(b.Header.Hash())
	return b
}

func connect(p *View, b *block.Block) (*View, error) {
	tr, err := p.Prepare(b)
	if err != nil {
		return nil, err
	}
	if err = tr.CheckStake(); err != nil {
		return nil, err
	}
	if err = tr.CheckRewards(); err != nil {
		return nil, err
	}
	c, err := tr.Finish()
	if err != nil {
		return nil, err
	}
	return c.Result(), nil
}

func (f fixture) next(t testing.TB, p *View, extra ...transaction.Transaction) *View {
	t.Helper()
	v, err := connect(p, f.child(p, extra...))
	if err != nil {
		t.Fatal(p.Height()+1, err)
	}
	return v
}

// climb adds blocks with the minimum stake where it is mandatory.
func (f fixture) climb(t testing.TB, p *View, height uint64) *View {
	t.Helper()
	for p.Height() < height {
		var extra []transaction.Transaction
		if p.Height()+1 >= block.RulesFor(p.Config()).StakeActivationHeight {
			extra = append(extra, f.stake(must(pos.RequiredStakeFrom(p.Height()+1, 0)).Units().Int64(), 1))
		}
		p = f.next(t, p, extra...)
	}
	return p
}

// dump serializes the metadata, every record and the hash of every header.
func dump(v *View) []byte {
	buf := bytes.NewBuffer(v.Metadata())
	if err := v.Walk(func(r Record) error { return WriteRecord(buf, r) }); err != nil {
		panic(err)
	}
	v.headers.Range("", "\xff", func(k string, r *headerRecord) bool {
		buf.WriteString(k)
		buf.Write(r.hash[:])
		return true
	})
	return buf.Bytes()
}

func expectAccount(t *testing.T, v *View, a Address, available, locked, immature int64) {
	t.Helper()
	if got, want := v.Account(a), (Account{units(available), units(locked), units(immature)}); got != want {
		t.Fatal("account at height", v.Height(), got, want)
	}
}

func TestInitial(t *testing.T) {
	f := setup(t, protocol.BlockRules{})
	v := f.initial
	s := v.Supply()
	if v.Height() != 0 || v.Tip() != v.Config().GenesisBlockHash || v.Work().Sign() != 0 || v.Audit() != nil ||
		s.TotalSupply.Int64() != monetary.GenesisTotalAmount || s.RemainingGenesisSupply.Cmp(s.TotalSupply) != 0 || s.CirculatingSupply.Sign() != 0 {
		t.Fatal("initial state")
	}
	if n, ok := v.Reserve(f.sources[0]); !ok || n != units(monetary.GenesisInitialAmount) {
		t.Fatal("reserve", n, ok)
	}
	if _, err := Initial(v.Config(), nil); err != ErrParent {
		t.Fatal(err)
	}
	if _, err := Initial(v.Config(), f.child(v)); err != ErrParent {
		t.Fatal(err)
	}
}

func TestTransitionPayments(t *testing.T) {
	const subsidy = monetary.InitialBlockSubsidy
	f := setup(t, protocol.BlockRules{})
	second := identity.PublicKey{2}
	b, c, d := identity.DeriveAddress(second), Address{3}, Address{4}

	v1 := f.next(t, f.initial, f.withdraw(0, 1, 50, b, 1_000_000))
	expectAccount(t, v1, b, 1_000_000, 0, 0)
	expectAccount(t, v1, f.address, 0, 0, subsidy)
	if v1.NextFunds(f.address).Int64() != subsidy {
		t.Fatal("next funds")
	}
	if n, ok := v1.Reserve(f.sources[0]); !ok || n != units(monetary.GenesisInitialAmount-1_000_000) {
		t.Fatal("reserve", n)
	}

	batch := must(transaction.NewBatchTransfer(2, 60, second, []transaction.Recipient{{RecipientAddress: c, Amount: units(100_000)}, {RecipientAddress: d, Amount: units(200_000)}}, units(7)))
	v2 := f.next(t, v1, pay(second, 1, 50, c, 300_000, 5), batch, f.stake(400_000_000, 11))
	expectAccount(t, v2, b, 1_000_000-300_000-5-300_000-7, 0, 0)
	expectAccount(t, v2, c, 400_000, 0, 0)
	expectAccount(t, v2, d, 200_000, 0, 0)
	expectAccount(t, v2, f.address, subsidy-400_000_011, 400_000_000, subsidy+23)
	if h, ok := v2.TransferHistory(b); !ok || h != (History{2, 60}) {
		t.Fatal("history", h, ok)
	}
	if fees := must(v2.FeeHistory()); len(fees) != 2 || fees[0] != units(0) || fees[1] != units(23) {
		t.Fatal("fee history", fees)
	}

	v3 := f.next(t, v2)
	expectAccount(t, v3, f.address, 2*subsidy-11+23, 0, subsidy)
	s := v3.Supply()
	if s.TotalSupply.Int64() != monetary.GenesisTotalAmount+3*subsidy || s.LockedSupply.Sign() != 0 || s.ImmatureSupply.Int64() != subsidy ||
		s.CirculatingSupply.Int64() != 3*subsidy+1_000_000 || s.BurnedSupply.Sign() != 0 || v3.Audit() != nil {
		t.Fatal("supply")
	}
	if v3.Work().Cmp(v2.Work()) <= 0 {
		t.Fatal("work did not grow")
	}
}

// A credit in the same block can fund a transfer but not a stake deposit.
func TestSameBlockFunding(t *testing.T) {
	f := setup(t, protocol.BlockRules{})
	credit := f.withdraw(0, 1, 50, f.address, 50_000)
	v := f.next(t, f.initial, pay(f.key, 1, 50, Address{3}, 49_999, 1), credit)
	expectAccount(t, v, f.address, 0, 0, monetary.InitialBlockSubsidy+1)
	if _, err := connect(f.initial, f.child(f.initial, credit, f.stake(10_000, 1))); err != ErrStake {
		t.Fatal(err)
	}
}

func TestStakeRequirement(t *testing.T) {
	f := setup(t, protocol.BlockRules{})
	p := f.climb(t, f.initial, pos.StakeActivationHeight-1)
	required := must(pos.RequiredStakeFrom(pos.StakeActivationHeight, pos.StakeActivationHeight)).Units().Int64()
	if _, err := connect(p, f.child(p, f.stake(required-1, 1))); err != ErrStake {
		t.Fatal("insufficient stake", err)
	}
	// Several deposits of one owner count together.
	for _, parts := range [][]transaction.Transaction{{f.stake(required, 1)}, {f.stake(required-10, 1), f.stake(10, 2)}} {
		v := f.next(t, p, parts...)
		if v.Account(f.address).LockedBalance != units(required) || v.Supply().LockedSupply.Int64() != required {
			t.Fatal("locked balance")
		}
	}
	funds := p.NextFunds(f.address).Int64()
	if _, err := connect(p, f.child(p, f.stake(funds, 1))); err != ErrStake {
		t.Fatal("unfunded stake fee", err)
	}
	f.next(t, p, f.stake(funds-1, 1))
}

func TestRewardChecks(t *testing.T) {
	f := setup(t, protocol.BlockRules{})
	p := f.next(t, f.initial)
	for i, change := range []func(*block.Block){
		func(b *block.Block) {
			b.Body[0].(*transaction.BlockSubsidy).Amount = units(monetary.InitialBlockSubsidy + 1)
		},
		func(b *block.Block) {
			b.Body[0].(*transaction.BlockSubsidy).Amount = units(monetary.InitialBlockSubsidy - 1)
		},
		func(b *block.Block) { b.Body[1].(*transaction.FeePayment).Amount = units(4) },
		func(b *block.Block) { b.Body[1].(*transaction.FeePayment).Amount = units(6) },
	} {
		b := f.child(p, pay(f.key, 1, 50, Address{3}, 10_000, 5))
		change(b)
		if _, err := connect(p, b); err != ErrReward {
			t.Fatal(i, err)
		}
	}
	tr := must(p.Prepare(f.child(p)))
	if _, err := tr.Finish(); err != ErrReward {
		t.Fatal("rewards not checked", err)
	}
	if err := tr.CheckRewards(); err != nil {
		t.Fatal(err)
	}
	must(tr.Finish())
	if _, err := tr.Finish(); err == nil {
		t.Fatal("transition reused")
	}
}

func TestRejectedBlockKeepsParent(t *testing.T) {
	f := setup(t, protocol.BlockRules{})
	first := pay(f.key, 5, 50, Address{3}, 10_000, 1)
	claim := f.withdraw(0, 5, 50, Address{3}, 10_000)
	p := f.next(t, f.next(t, f.initial), first, claim)
	unknown := must(transaction.NewGenesisWithdrawal(6, 50, ID{1}, transaction.Recipient{RecipientAddress: Address{3}, Amount: units(10_000)}))
	funds := p.NextFunds(f.address).Int64()
	before := dump(p)
	for _, tc := range []struct {
		name string
		b    *block.Block
		want error
	}{
		{"nil", nil, ErrParent},
		{"other parent", f.child(f.initial), ErrParent},
		{"repeated transfer", f.child(p, first), ErrHistory},
		{"older transfer", f.child(p, pay(f.key, 4, 50, Address{4}, 10_000, 1)), ErrHistory},
		{"repeated withdrawal", f.child(p, claim), ErrHistory},
		{"unknown reserve", f.child(p, unknown), ErrReserve},
		{"insufficient reserve", f.child(p, f.withdraw(0, 6, 50, Address{3}, monetary.GenesisInitialAmount-9_999)), ErrReserve},
		{"insufficient balance", f.child(p, pay(f.key, 6, 50, Address{3}, funds, 1)), ErrBalance},
		{"insufficient stake", f.child(p, f.stake(funds, 1)), ErrStake},
		{"expired", f.child(p, pay(f.key, 6, p.Height(), Address{3}, 10_000, 1)), transaction.ErrValidity},
	} {
		if _, err := connect(p, tc.b); !errors.Is(err, tc.want) {
			t.Fatal(tc.name, err)
		}
		if tc.b != nil {
			c, err := tc.b.Check(block.RulesFor(p.Config()))
			if err == nil {
				_, err = p.PrepareChecked(c)
			}
			if !errors.Is(err, tc.want) {
				t.Fatal("already checked:", tc.name, err)
			}
		}
		if !bytes.Equal(dump(p), before) {
			t.Fatal("rejected block changed its parent:", tc.name)
		}
	}
	if _, err := p.PrepareChecked(block.Checked{}); err != ErrParent {
		t.Fatal("no block", err)
	}
	// A body checked with the rules of another network proves nothing here.
	other := block.RulesFor(p.Config())
	other.MaxTransactionsPerBlock--
	if _, err := p.PrepareChecked(must(f.child(p).Check(other))); err != ErrContext {
		t.Fatal("other rules", err)
	}
	f.next(t, p, pay(f.key, 6, 50, Address{3}, funds-1, 1), f.withdraw(0, 6, 50, Address{3}, monetary.GenesisInitialAmount-10_000))
}

// The median discount starts once the fee window is full. The same chain
// checks the ancestor window and a complete rollback from a restored view.
func TestFeeWindowAndDeepUndo(t *testing.T) {
	const window = monetary.SubsidyFeeWindow
	f := setup(t, protocol.BlockRules{})
	required := must(pos.RequiredStakeFrom(pos.StakeActivationHeight, pos.StakeActivationHeight)).Units().Int64()
	views := []*View{f.initial}
	var undo [][]byte
	for h := uint64(1); h <= window+3; h++ {
		p := views[len(views)-1]
		extra := []transaction.Transaction{f.withdraw(int(h)%5, h, h+h*7%window, Address{byte(h%3 + 2)}, 10_000)}
		if h > 1 {
			extra = append(extra, pay(f.key, h, h+h*13%window, Address{byte(h%5 + 2)}, 10_000, 1_000))
		}
		if h >= pos.StakeActivationHeight {
			extra = append(extra, f.stake(required, 1_000))
		}
		want := int64(monetary.InitialBlockSubsidy)
		if h > window {
			want -= 1_000 // Half of the median of 2,000 units.
		}
		b := f.child(p, extra...)
		if got := b.Body[0].(*transaction.BlockSubsidy).Amount; got != units(want) {
			t.Fatal("subsidy", h, got)
		}
		v, err := connect(p, b)
		if err != nil {
			t.Fatal(h, err)
		}
		if a := must(v.Ancestors()); uint64(len(a)) != min(h+1, 1000) || a[len(a)-1].Hash != v.Tip() || a[len(a)-1].Height != h {
			t.Fatal("ancestors", h, len(a))
		}
		undo = append(undo, must(v.UndoData(p)))
		views = append(views, v)
	}
	tip := views[len(views)-1]
	if len(must(tip.FeeHistory())) != window || tip.Audit() != nil {
		t.Fatal("fee window")
	}
	v := must(restore(tip))
	for i := len(undo) - 1; i >= 0; i-- {
		var err error
		if v, err = v.Undo(undo[i]); err != nil {
			t.Fatal(i, err)
		}
		if i%100 == 0 || i > window-3 {
			if !bytes.Equal(dump(v), dump(views[i])) {
				t.Fatal("rollback differs at height", i)
			}
		}
	}
}
