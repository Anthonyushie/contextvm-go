# contextvm-go

[![CI](https://github.com/Anthonyushie/contextvm-go/actions/workflows/ci.yml/badge.svg)](https://github.com/Anthonyushie/contextvm-go/actions/workflows/ci.yml)

A Go SDK for [ContextVM](https://github.com/ContextVM): the Model Context
Protocol (MCP) carried over Nostr.

**Status:** early development. Nothing is usable yet.

## Development

You need the current stable Go, a C compiler (for `go test -race`), Node.js 22
or newer, and GNU Make.

```sh
cp .env.example .env   # then fill in the two keys
make vet
make test
```

`make integration` and `make interop` also need a relay on `ws://localhost:3334`.

[CONFORMANCE.md](CONFORMANCE.md) tracks which TypeScript SDK tests are ported;
`make conformance` runs them.

## License

[MIT](LICENSE)
