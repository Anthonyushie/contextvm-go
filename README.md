# contextvm-go

[![CI](https://github.com/Anthonyushie/contextvm-go/actions/workflows/ci.yml/badge.svg)](https://github.com/Anthonyushie/contextvm-go/actions/workflows/ci.yml)

A Go SDK for [ContextVM](https://github.com/ContextVM): the Model Context
Protocol (MCP) carried over Nostr.

**Status:** early development. You can try it, but there is no release yet and
the API can still change.

- **Works:** client and server transports, encryption, discovery, the gateway,
  the proxy and the `cvm-go` command-line tool. The transports are tested
  against the TypeScript SDK (`@contextvm/sdk` 0.14.5).
- **Not built yet:** payments (CEP-8), oversized transfers (CEP-22) and open
  streams (CEP-41).

## The cvm-go tool

Install it with the current stable Go:

```sh
go install github.com/Anthonyushie/contextvm-go/cmd/cvm-go@latest
```

**Put a local MCP server on Nostr.** This prints the server's public key, which
clients need, and runs until you press Ctrl+C:

```sh
cvm-go serve --name "My server" -- npx -y @modelcontextprotocol/server-everything
```

Everyone who knows the public key can use the server. To limit that, pass the
public keys of your clients with `--allow`.

**See what a server offers, or call one of its tools:**

```sh
cvm-go call npub1...
cvm-go call npub1... echo message=hello
```

**Use a remote server in an MCP client,** as if it were a local one. Add it to
the client's configuration, for example:

```json
{
  "mcpServers": {
    "my-server": { "command": "cvm-go", "args": ["use", "npub1..."] }
  }
}
```

**Find public servers.** To list your own server here, start it with `--public`:

```sh
cvm-go discover
```

Good to know:

- **Keys:** each start makes a new key. To keep the same public key, run
  `cvm-go keygen` once and set `CVM_PRIVATE_KEY` to the secret key.
- **Relays:** the default is `wss://relay.contextvm.org`. Choose others with
  `--relays`, and pass the same ones to `call` and `use`.
- **Encryption:** messages are encrypted by default. Change that with
  `--encryption-mode`.

`cvm-go <command> -h` shows all flags of a command.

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
