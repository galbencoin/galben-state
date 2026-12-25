# galben-state

Manages Galben blockchain state and the application of block state transitions.

This repository is an internal Go module of the Galben node (`galben.org/node/internal/state`).

## Features

- Account balances, payment history and monetary supply
- Stake and reward checks during state transitions
- State persistence, restoration and undo data

## Requirements

- Go 1.27.4 or later, as specified in `go.mod`.
- The related Galben modules in sibling directories, using the shared Go workspace.

## Testing

Run from this repository directory:

```sh
go test ./...
```

## License

Released into the public domain under the Unlicense. See [LICENSE](LICENSE) for details.
