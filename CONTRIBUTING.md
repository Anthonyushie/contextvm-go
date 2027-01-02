# Contributing

Thank you for helping with contextvm-go. This page says how to propose a change, and what we check before we merge
it.

## Before you start

- **Bugs:** open an issue with the version or commit, what you did, what happened, and what you expected. Logs with
  `CVM_DEBUG=1` help. They contain every raw event, so remove what is private first.
- **Small fixes:** open a pull request directly.
- **New features, new examples and changes in behaviour:** open an issue first, so that nobody writes code that we
  cannot merge. Please also ask before you add a dependency.
- **One subject per issue and per pull request.** Two separate problems are easier to discuss and fix in two issues.

## Set up

You need the Go version in [go.mod](go.mod) or newer, a C compiler (for `go test -race`) and GNU Make. The interop
tests also need Node.js 22 or newer.

```sh
git clone https://github.com/Anthonyushie/contextvm-go
cd contextvm-go
make vet
make test
```

These tests use a relay in memory, so they need no network and no keys. To run the examples against a relay, copy
`.env.example` to `.env` and fill in two throwaway test keys. Never commit `.env`.

## Tests

| Command | What it runs | What it needs |
| --- | --- | --- |
| `make test` | all unit and conformance tests, with the race detector | |
| `make conformance` | only the tests that are ported from the TypeScript SDK | |
| `make integration` | the above, and tests against a real relay | a relay on `ws://localhost:3334` |
| `make interop` | our client and server against the TypeScript SDK | the same relay, and `npm ci` in `interop/ts` |

To start the relay, clone it next to this repository. CI uses the commit in
[ci.yml](.github/workflows/ci.yml):

```sh
git clone https://github.com/ContextVM/contextvm-relay ../contextvm-relay
cd ../contextvm-relay
go run -mod=mod .
```

What we expect from a change:

- A bug fix comes with a test that fails without the fix. A new feature or example comes with tests too.
- Tests are table-driven where that fits, and live next to the code.
- Unit tests never use the network. Use the package `relay/memrelay` as the relay.
- Tests that wait for time to pass use `testing/synctest` instead of real sleeps where possible.

## Conformance

The [TypeScript SDK](https://github.com/ContextVM/sdk) is the reference for this one. When the two behave
differently, the TypeScript behaviour wins, unless the ContextVM specification says otherwise.

- Say in your pull request if a change makes us differ from the TypeScript SDK, and why. If we accept that, record
  it as an exception in [CONFORMANCE.md](CONFORMANCE.md).
- A ported test is named `TestConformance<Area>_<Case>`. The comment above it has the TypeScript file and the name
  of the case.
- After a change in a table of CONFORMANCE.md, update the summaries with
  `go run ./internal/cmd/conformance-report -w`. A test fails while the numbers are wrong. After it updated the
  files, the command also looks for a clone of the TypeScript SDK in `../contextvm-ts-sdk`. Without one, it ends with
  an error that you can ignore.

## Code

- Prefer simple, explicit Go, and the standard library.
- Run `gofmt`. `gofmt -l .` must print nothing.
- `context.Context` is the first parameter of everything that blocks.
- Wrap errors with what you were doing: `fmt.Errorf("doing x: %w", err)`. Library code does not panic.
- There is no global mutable state. Every goroutine has an owner and a way to end.
- Protocol constants and rules belong in the package `core`.
- Logs go to stderr through `log/slog`. In a program that speaks MCP over stdout, nothing else may write there.
- Everything that comes from a relay was written by a stranger. Check it before you use it, and remove control
  characters before you print it in a terminal.
- Never put a secret key in a log or an error, also not when a user passed it by mistake.
- Do not run `go get -u`. The Nostr library has no releases, so its commit stays pinned in `go.mod`.

## Examples

`cvm-go` is the complete command-line tool. An example shows how to use one part of the SDK from Go, so keep it
short, and leave out options that do not help to explain that part. Add a test, and a link in the
[README](README.md).

## Pull requests

1. Make a branch for the change, also in your fork.
2. Run `gofmt -l .`, `make vet` and `make test`. If you changed what we send or accept, run `make interop` too.
3. Write commit messages and the title like the ones in the history: they say what the commit does, for example
   `Add gift wrap encryption`.
4. Describe what changes and why, and how you tested it. Link the issue with `Fixes #<number>`.
5. If users will notice the change, add it to [CHANGELOG.md](CHANGELOG.md) under `## [Unreleased]`.

CI runs two jobs, `test` and `interop`, and both have to pass. For your first pull request, a maintainer has to start
them.

You may use AI tools. You are still the author: read and understand every line, run the tests, and answer the review
yourself. [AGENTS.md](AGENTS.md) has the context and the rules for these tools.

By contributing, you agree that your work is released under the [MIT license](LICENSE).
