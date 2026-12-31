# galben-state

Manages Galben blockchain state and the application of block state transitions.

This repository is an internal Go module of the Galben node (`galben.org/node/internal/state`).

## Features

- Account balances, payment history and monetary supply
- Stake and reward checks during state transitions
- State persistence, restoration and undo data

## Views

A `View` is the immutable state of one branch at one height. It can be read concurrently. `Initial` creates the first view after verifying the original genesis block against the network configuration.

| Method | Returns |
| --- | --- |
| `Account` | Available, locked and immature balances of an address |
| `NextFunds` | Funds available to an address at the next height |
| `Reserve` | Remaining amount of a genesis issuance |
| `Reserves` | Visits every genesis issuance with its remaining amount, in identifier order. The exhausted ones have zero. |
| `TransferHistory`, `WithdrawalHistory` | Latest unexpired timestamp and expiry height of an address |
| `Supply` | Total, net, circulating, available, locked, immature and undistributed genesis supply |
| `Ancestors` | Activity proof window for a child block |
| `FeeHistory` | Fee totals of up to 2,016 previous ordinary blocks |
| `Work` | Accumulated work |
| `Audit` | Recalculates every monetary category and checks the running totals |

## Transitions

1. `View.Prepare` releases mature funds and evaluates all payments of the block together. Credits in the same block can cover transfers, but not stake deposits or their fees.
2. `Transition.CheckStake` and `Transition.CheckRewards` check the required stake and the exact subsidy and fee payments.
3. `Transition.Finish` schedules deposits and rewards, checks monetary conservation and returns a `ChangeSet`.

`PrepareChecked` does the same with a `block.Checked`, without checking the body again. It returns `ErrContext` if the body was checked with other rules.

`Prepare` does not verify signatures, proof of work or the activity proof. Use `galben-validation` for complete block validation.

Transfer timestamps must increase for each sender, and withdrawal timestamps for each recipient, while the previous entry has not expired.

## Persistence

`Metadata`, `Walk` and `ChangedKeys` expose the data that a store needs. `Restore` rebuilds a view from previously validated records, checks the header chain and audits the balances. `UndoData` records the previous value of every changed key, including its absence, and `Undo` applies it.

`ChangedKeys` and `UndoData` need the view returned by `Finish`. A view from `Restore` or `Undo` does not know which keys its last block changed: its `ChangedKeys` list is empty and `UndoData` returns `ErrContext`. The parent passed to `UndoData` can be any view of the previous height.

## Errors

| Error | Cause |
| --- | --- |
| `ErrContext` | Missing branch data, a body checked with other rules, or undo data requested from a view without change tracking |
| `ErrParent` | Unexpected parent or height |
| `ErrBalance` | Insufficient funds |
| `ErrReserve` | Unknown issuance or insufficient genesis reserve |
| `ErrStake` | Invalid or insufficient stake |
| `ErrReward` | Incorrect subsidy or fee payment |
| `ErrHistory` | Timestamp not later than the active history |
| `ErrDuplicate` | Duplicate transaction |
| `ErrConservation` | Inconsistent monetary totals or records |

## Flow

```text
parent View
  -> Prepare       release mature funds, run every entry, apply net balance changes
  -> CheckStake    deposits against the minimum for the height
  -> CheckRewards  exact subsidy and fee payment
  -> Finish        schedule deposit and rewards, audit totals, add header and work
  -> ChangeSet     Result()
```

Nothing is published until `Finish` returns. If a step fails, the caller drops the transition and the parent view remains valid.

## Ports and adapters

| Port | Direction | Adapter |
| --- | --- | --- |
| `storage.View[V]` from `galben-storage` | Outbound | `memory.New` from `galben-storage-memory`, for records and headers |
| `Restore(cfg, meta, header, scan)` | Outbound, as functions | `galben-storage-disk` passes functions that read headers and records from its database |
| `Record`, `Walk`, `ChangedKeys`, `UndoData` | Inbound | `galben-storage-disk` and `galben-ledger` read the data to persist after each block |

| Consumer | Uses |
| --- | --- |
| `galben-validation` | Runs the transition as part of the full block validation |
| `galben-mempool`, `galben-mining` | Read balances, histories, fees and ancestors of the active view |
| `galben-genesis` | Creates the first view with `Initial` |
| `galben-ledger` | Publishes the active view and reverts blocks |

Keys in storage start with one byte that identifies the record: `b` balance, `g` genesis reserve, `d` deposit, `r` reward, `t` transfer history, `w` withdrawal history, `x` expiry index and `f` block fees.

## Example

This function runs a transition on its own. It does not replace the validation of signatures and proofs:

```go
package state_test

import (
	"galben.org/node/internal/block"
	"galben.org/node/internal/state"
)

func apply(parent *state.View, b *block.Block) (*state.View, error) {
	t, err := parent.Prepare(b)
	if err != nil {
		return nil, err
	}
	if err := t.CheckStake(); err != nil {
		return nil, err
	}
	if err := t.CheckRewards(); err != nil {
		return nil, err
	}
	changes, err := t.Finish()
	if err != nil {
		return nil, err
	}
	return changes.Result(), nil
}
```

## Requirements

- Go 1.27.4 or later, as specified in `go.mod`.
- The Galben module versions pinned in `go.mod`, from the module cache or a configured proxy. To work on several modules together, add their sibling checkouts to a local Go workspace.

## Build

This is a library, so `go build` only checks that it compiles. Build it once for each profile:

```sh
go build ./...
go build -tags=testnet ./...
```

## Testing

Run both build profiles from this repository directory:

```sh
go test ./...
go test -tags=testnet ./...
```

## License

Released into the public domain under the Unlicense. See [LICENSE](LICENSE) for details.
