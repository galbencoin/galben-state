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

`Prepare` does not verify signatures, proof of work or the activity proof. Use `galben-validation` for complete block validation. `ChangeSet.Revert` restores the parent view.

Transfer timestamps must increase for each sender, and withdrawal timestamps for each recipient, while the previous entry has not expired.

## Persistence

`Metadata`, `Walk` and `ChangedKeys` expose the data that a store needs. `Restore` rebuilds a view from previously validated records, checks the header chain and audits the balances. `UndoData` records the previous value of every changed key, including its absence, and `Undo` applies it.

`ChangedKeys` and `UndoData` need the view returned by `Finish`. A view from `Restore` or `Undo` does not know which keys its last block changed: its `ChangedKeys` list is empty and `UndoData` returns `ErrContext`. The parent passed to `UndoData` can be any view of the previous height.

## Errors

| Error | Cause |
| --- | --- |
| `ErrContext` | Missing branch data, or undo data requested from a view without change tracking |
| `ErrParent` | Unexpected parent or height |
| `ErrBalance` | Insufficient funds |
| `ErrReserve` | Unknown issuance or insufficient genesis reserve |
| `ErrStake` | Invalid or insufficient stake |
| `ErrReward` | Incorrect subsidy or fee payment |
| `ErrHistory` | Timestamp not later than the active history |
| `ErrDuplicate` | Duplicate transaction |
| `ErrConservation` | Inconsistent monetary totals or records |

## Requirements

- Go 1.27.4 or later, as specified in `go.mod`.
- The Galben module versions pinned in `go.mod`, from the module cache or a configured proxy. To work on several modules together, add their sibling checkouts to a local Go workspace.

## Testing

Run both build profiles from this repository directory:

```sh
go test ./...
go test -tags=testnet ./...
```

## License

Released into the public domain under the Unlicense. See [LICENSE](LICENSE) for details.
