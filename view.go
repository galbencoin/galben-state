// Package state holds branch-local views. Published views are immutable.
// A ChangeSet retains the previous root, including absent and expired keys.
package state

import (
	"encoding/binary"
	"errors"
	"math/big"
	"unique"

	"galben.org/node/internal/block"
	"galben.org/node/internal/identity"
	"galben.org/node/internal/monetary"
	"galben.org/node/internal/poas/asr"
	"galben.org/node/internal/protocol"
	"galben.org/node/internal/storage"
	"galben.org/node/internal/storage/memory"
	"galben.org/node/internal/transaction"
)

// Shorter names for the types used in keys and records.
type Address = identity.Address
type Amount = monetary.Amount
type Hash = [block.HashSize]byte
type ID = [transaction.HashSize]byte

// Errors that classify a rejected block or transaction.
var (
	ErrContext      = errors.New("missing branch context")
	ErrParent       = errors.New("unexpected parent or height")
	ErrConservation = errors.New("monetary conservation failed")
	ErrHistory      = errors.New("non-increasing timestamp")
	ErrBalance      = errors.New("insufficient funds")
	ErrReserve      = errors.New("unknown or insufficient genesis reserve")
	ErrStake        = errors.New("invalid stake")
	ErrReward       = errors.New("incorrect fee payment or subsidy")
	ErrDuplicate    = errors.New("duplicate transaction")
)

// One-byte key prefixes. They separate the record types and keep each type
// contiguous for range scans.
const (
	balance    = "b"
	reserve    = "g"
	deposit    = "d"
	reward     = "r"
	transfer   = "t"
	withdrawal = "w"
	expiry     = "x"
	fee        = "f"
)

// Heights are encoded in big-endian order so that keys sort numerically.
func heightKey(h uint64) string                  { return string(binary.BigEndian.AppendUint64(nil, h)) }
func accountKey(prefix string, a Address) string { return prefix + string(a[:]) }

// headerRecord keeps a complete header in memory. The producer key takes most
// of its size, so all the headers with the same key share a single copy.
type headerRecord struct {
	publicKey           unique.Handle[identity.PublicKey]
	version             uint8
	transactionCount    uint32
	height              uint64
	timestamp           uint64
	activationTimestamp uint64
	previousBlockHash   Hash
	firstBlockHash      Hash
	activityProof       [asr.ActivityProofSize]byte
	merkleRoot          [block.MerkleRootSize]byte
	powTarget           [block.TargetSize]byte
	nonce               [block.NonceSize]byte
	hash                Hash
}

// newHeaderRecord copies a header into its compact form.
func newHeaderRecord(h *block.Header, hash Hash) *headerRecord {
	return &headerRecord{
		publicKey: unique.Make(h.PublicKey), version: h.Version, transactionCount: h.TransactionCount,
		height: h.Height, timestamp: h.Timestamp, activationTimestamp: h.ActivationTimestamp,
		previousBlockHash: h.PreviousBlockHash, firstBlockHash: h.FirstBlockHash, activityProof: h.ActivityProof,
		merkleRoot: h.MerkleRoot, powTarget: h.PowTarget, nonce: h.Nonce, hash: hash,
	}
}

// header rebuilds the original header.
func (r *headerRecord) header() block.Header {
	return block.Header{
		PublicKey: r.publicKey.Value(), Version: r.version, TransactionCount: r.transactionCount,
		Height: r.height, Timestamp: r.timestamp, ActivationTimestamp: r.activationTimestamp,
		PreviousBlockHash: r.previousBlockHash, FirstBlockHash: r.firstBlockHash, ActivityProof: r.activityProof,
		MerkleRoot: r.merkleRoot, PowTarget: r.powTarget, Nonce: r.nonce,
	}
}

// View is the complete state of one branch at one height. It is immutable
// once published, and children share its trees.
type View struct {
	changed map[string]struct{}
	config  protocol.NetworkConfig
	height  uint64
	tip     Hash
	work    *big.Int
	records storage.View[Amount]
	headers storage.View[*headerRecord]
	totals  totals
}

// Height, Tip, Config and Work return the position of the view. Work returns
// a copy that the caller can modify.
func (v *View) Height() uint64                 { return v.height }
func (v *View) Tip() Hash                      { return v.tip }
func (v *View) Config() protocol.NetworkConfig { return v.config }
func (v *View) Work() *big.Int                 { return new(big.Int).Set(v.work) }

// Header returns the header of this branch at the given height.
func (v *View) Header(height uint64) (block.Header, bool) {
	r, ok := v.headers.Get(heightKey(height))
	if !ok {
		return block.Header{}, false
	}
	return r.header(), true
}

// Balance returns the spendable balance. Reserve returns the units left in a
// genesis issuance.
func (v *View) Balance(a Address) Amount     { n, _ := v.records.Get(accountKey(balance, a)); return n }
func (v *View) Reserve(id ID) (Amount, bool) { return v.records.Get(reserve + string(id[:])) }

// set stores a balance and removes the entry when it reaches zero.
func (v *View) set(k string, n Amount) {
	if n == (Amount{}) {
		v.records = v.records.Delete(k)
	} else {
		v.records = v.records.Put(k, n)
	}
}

// Ancestors returns exactly the challenges for a child of this view.
func (v *View) Ancestors() ([]asr.Ancestor, error) {
	start, count := asr.WindowSize(block.RulesFor(v.config).ASRWindow).Window(v.height + 1)
	out := make([]asr.Ancestor, count)
	for i := range out {
		h := start + uint64(i)
		r, ok := v.headers.Get(heightKey(h))
		if !ok {
			return nil, ErrContext
		}
		out[i] = asr.Ancestor{Height: h, Hash: r.hash, PreviousBlockHash: r.previousBlockHash}
	}
	return out, nil
}

// feeKey maps a height to a slot in a circular window, so old fee totals are
// overwritten without a separate deletion.
func feeKey(h uint64) string { return fee + heightKey(h%monetary.SubsidyFeeWindow) }

// FeeHistory returns the fee totals of the last blocks in ascending height
// order. The list is shorter than the window near genesis.
func (v *View) FeeHistory() ([]Amount, error) {
	count := min(v.height, uint64(monetary.SubsidyFeeWindow))
	out := make([]Amount, count)
	for i := range out {
		h := v.height - count + 1 + uint64(i)
		n, ok := v.records.Get(feeKey(h))
		if !ok {
			return nil, ErrContext
		}
		out[i] = n
	}
	return out, nil
}

// Initial is called only after verifying the configured original genesis.
func Initial(cfg protocol.NetworkConfig, b *block.Block) (*View, error) {
	if b == nil || b.Hash != cfg.GenesisBlockHash || b.Header.Height != 0 {
		return nil, ErrParent
	}
	if err := block.ValidateRules(block.RulesFor(cfg)); err != nil {
		return nil, err
	}
	if err := cfg.Validate(); err != nil {
		return nil, err
	}
	h := b.Header
	// Genesis has no parent, activity proof or proof of work.
	if h.PreviousBlockHash != (Hash{}) || h.FirstBlockHash != (Hash{}) || h.ActivityProof != ([asr.ActivityProofSize]byte{}) || h.PowTarget != ([block.TargetSize]byte{}) || h.Nonce != ([block.NonceSize]byte{}) {
		return nil, block.ErrFormat
	}
	if err := protocol.BlockInterval(block.MinimumBlockInterval).CheckGenesis(h.Timestamp, h.ActivationTimestamp); err != nil {
		return nil, err
	}
	if err := b.Verify(cfg.ChainID); err != nil {
		return nil, err
	}
	v := &View{config: cfg, tip: b.Hash, work: new(big.Int), records: memory.New[Amount](), headers: memory.New[*headerRecord](), totals: newTotals()}
	v.headers = v.headers.Put(heightKey(0), newHeaderRecord(&b.Header, b.Hash))
	// Each issuance becomes a reserve that withdrawals can spend.
	ctx := b.Header.Context(cfg.ChainID)
	for _, tx := range b.Body {
		id, err := ctx.Hash(tx)
		if err != nil {
			return nil, err
		}
		if _, ok := v.Reserve(id); ok {
			return nil, ErrDuplicate
		}
		amount := tx.(*transaction.GenesisIssuance).Amount
		v.records = v.records.Put(reserve+string(id[:]), amount)
		v.totals.reserved.Add(v.totals.reserved, amount.Units())
	}
	v.totals.issued.SetInt64(monetary.GenesisTotalAmount)
	if err := v.Audit(); err != nil {
		return nil, err
	}
	return v, nil
}

// ChangeSet links a validated block's parent view with the resulting view.
type ChangeSet struct{ before, after *View }

// Parent returns the view before the block and Result the view after it.
func (c *ChangeSet) Parent() *View { return c.before }
func (c *ChangeSet) Result() *View { return c.after }

// Revert returns the parent view if current is the result of this change.
func (c *ChangeSet) Revert(current *View) (*View, error) {
	if c.after == nil || c.after != current {
		return nil, ErrParent
	}
	return c.before, nil
}

// prefixEnd returns the exclusive upper bound of a one-byte prefix.
func prefixEnd(prefix string) string { return string([]byte{prefix[0] + 1}) }
