# contextvm-go

[![CI](https://github.com/Anthonyushie/contextvm-go/actions/workflows/ci.yml/badge.svg)](https://github.com/Anthonyushie/contextvm-go/actions/workflows/ci.yml)
[![Go Reference](https://pkg.go.dev/badge/github.com/Anthonyushie/contextvm-go.svg)](https://pkg.go.dev/github.com/Anthonyushie/contextvm-go)

A Go SDK for [ContextVM](https://contextvm.org): the Model Context Protocol (MCP) carried over Nostr.

An MCP server usually runs on your own computer, or behind a URL with a domain, an open port and accounts. With
ContextVM it only needs a key pair:

- **Reachable from anywhere.** Servers and clients connect to Nostr relays, so a server also works behind a
  home router.
- **Known by a public key.** The key identifies a server and its clients, and every message is signed.
- **Encrypted by default.** Relays see who a message is for, but not what it says or who sent it.
- **Easy to find.** A server can announce its tools on the relays.

This SDK plugs into the [official MCP Go SDK](https://github.com/modelcontextprotocol/go-sdk): you keep your MCP
code and change the transport. It works together with the TypeScript SDK
([`@contextvm/sdk`](https://github.com/ContextVM/sdk)), the reference implementation.

It has a client and a server transport, a gateway for existing MCP servers, a proxy for existing MCP clients,
and `cvm-go`, a command-line tool.

## Install

You need Go 1.27.5 or newer.

```sh
go get github.com/Anthonyushie/contextvm-go@v0.1.0                     # the SDK, in your module
go install github.com/Anthonyushie/contextvm-go/cmd/cvm-go@v0.1.0      # the command-line tool
```

## Quickstart

This makes a server with one tool, and calls it in two ways. It uses the public relay
`wss://relay.contextvm.org`.

```sh
mkdir hello-contextvm
cd hello-contextvm
go mod init example.com/hello-contextvm
go get github.com/Anthonyushie/contextvm-go@v0.1.0
mkdir server
mkdir client
```

### 1. A server

Save this as `server/main.go`:

<!-- quickstart: server/main.go -->
```go
package main

import (
	"context"
	"fmt"
	"log"
	"os"
	"os/signal"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/Anthonyushie/contextvm-go/relay"
	"github.com/Anthonyushie/contextvm-go/signer"
	"github.com/Anthonyushie/contextvm-go/transport"
)

type greetInput struct {
	Name string `json:"name" jsonschema:"who to greet"`
}

func greet(_ context.Context, _ *mcp.CallToolRequest, in greetInput) (*mcp.CallToolResult, any, error) {
	text := "Hello, " + in.Name + "!"
	return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: text}}}, nil, nil
}

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()

	// This part is the same for every MCP server in Go.
	mcpServer := mcp.NewServer(&mcp.Implementation{Name: "greeter", Version: "1.0.0"}, nil)
	mcp.AddTool(mcpServer, &mcp.Tool{Name: "greet", Description: "Greets someone"}, greet)

	// This part puts it on Nostr.
	keys := signer.Generate() // a new key at each start; use signer.FromEnv to keep one
	key, err := signer.New(ctx, keys.SecretHex, nil)
	if err != nil {
		log.Fatal(err)
	}
	pool := relay.NewNostrPool()
	defer pool.Close()
	server, err := transport.NewServer(transport.ServerOptions{
		Signer:    key,
		Pool:      pool,
		Relays:    []string{"wss://relay.contextvm.org"},
		MCPServer: mcpServer,
		Info:      transport.ServerInfo{Name: "Greeter"},
	})
	if err != nil {
		log.Fatal(err)
	}
	fmt.Println("server:", keys.Npub)
	if err := server.Run(ctx); err != nil { // until you press Ctrl+C
		log.Fatal(err)
	}
}
```

### 2. A client

Save this as `client/main.go`:

<!-- quickstart: client/main.go -->
```go
package main

import (
	"context"
	"fmt"
	"log"
	"os"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/Anthonyushie/contextvm-go/relay"
	"github.com/Anthonyushie/contextvm-go/signer"
	"github.com/Anthonyushie/contextvm-go/transport"
)

func main() {
	if len(os.Args) != 2 {
		log.Fatal("usage: client <npub of the server>")
	}
	ctx := context.Background()
	key, err := signer.New(ctx, signer.Generate().SecretHex, nil)
	if err != nil {
		log.Fatal(err)
	}
	pool := relay.NewNostrPool()
	defer pool.Close()
	relays, server, err := transport.ResolveRelays(ctx, pool, os.Args[1], []string{"wss://relay.contextvm.org"}, nil, nil)
	if err != nil {
		log.Fatal(err)
	}
	clientTransport, err := transport.NewClientTransport(transport.ClientOptions{
		Signer:       key,
		Pool:         pool,
		Relays:       relays,
		ServerPubKey: server,
	})
	if err != nil {
		log.Fatal(err)
	}

	// From here on, it is the same as with any other MCP server.
	client := mcp.NewClient(&mcp.Implementation{Name: "my-client", Version: "1.0.0"}, nil)
	session, err := client.Connect(ctx, clientTransport, nil)
	if err != nil {
		log.Fatal(err)
	}
	defer session.Close()
	result, err := session.CallTool(ctx, &mcp.CallToolParams{Name: "greet", Arguments: map[string]any{"name": "Ada"}})
	if err != nil {
		log.Fatal(err)
	}
	fmt.Println(result.Content[0].(*mcp.TextContent).Text)
}
```

Start the server. It prints its public key, an `npub`:

```sh
go mod tidy
go run ./server
```

Call it from a second terminal, with that `npub`:

```sh
go run ./client npub1...
```

```text
Hello, Ada!
```

### 3. The command-line tool

`cvm-go` can call the same server, without any code:

```sh
cvm-go call npub1...                    # what does the server offer?
cvm-go call npub1... greet name=Ada     # call its tool
```

More complete programs are in [examples/server](examples/server/main.go) and
[examples/client](examples/client/main.go).

## The cvm-go tool

**Put any local MCP server on Nostr,** whatever language it is written in. This prints the server's public key
and runs until you press Ctrl+C:

```sh
cvm-go serve --name "My server" -- npx -y @modelcontextprotocol/server-everything
```

Everyone who knows the public key can use the server. To limit that, pass the public keys of your clients with
`--allow`.

**Use a remote server in an MCP client,** as if it were a local one. Add it to the client's configuration, for
example:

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

- **Keys:** each start makes a new key. To keep the same public key, run `cvm-go keygen` once and set
  `CVM_PRIVATE_KEY` to the secret key.
- **Relays:** the default is `wss://relay.contextvm.org`. Choose others with `--relays`, and pass the same ones
  to `call` and `use`.
- **Clock:** many relays refuse messages that are more than a minute old. If you see `ephemeral event expired`, the
  clock of your computer is slow.

`cvm-go <command> -h` shows all flags of a command. In your own programs, the packages
[gateway](https://pkg.go.dev/github.com/Anthonyushie/contextvm-go/gateway) and
[proxy](https://pkg.go.dev/github.com/Anthonyushie/contextvm-go/proxy) do the same as `serve` and `use`.

## Encryption

Set `Encryption` in the options of a client or server, or `--encryption-mode`:

| Go | Flag | A client sends | Both accept |
| --- | --- | --- | --- |
| `core.EncryptionOptional` (default) | `optional` | encrypted | encrypted and plaintext |
| `core.EncryptionRequired` | `required` | encrypted | only encrypted |
| `core.EncryptionDisabled` | `disabled` | plaintext | only plaintext |

A server answers in the form in which it was asked. Encrypted messages are gift wraps (CEP-4), and `GiftWrap`, or
the flag `--gift-wrap-mode` of `serve`, chooses their kind:

| Go | Flag | Kind |
| --- | --- | --- |
| `core.GiftWrapOptional` (default) | `optional` | a client starts with 1059 and changes to 21059 when it knows that the server supports it; a server uses the same kind as the client |
| `core.GiftWrapEphemeral` | `ephemeral` | always 21059, which relays do not store (CEP-19) |
| `core.GiftWrapPersistent` | `persistent` | always 1059, which relays can store |

## Discovery

What a server publishes, with the fields of `transport.ServerOptions`:

| Field | Flag of `serve` | Effect |
| --- | --- | --- |
| `Announced` | `--public` | Announces the server with its tools, resources and prompts (CEP-6), until it stops. Off by default. |
| `NoRelayList` | | The server publishes the list of its relays (CEP-17), so that clients find it by its public key alone. This turns that off. |
| `Profile` | | A profile for Nostr apps (CEP-23). |
| `Bootstrap` | | More relays that get all of the above. |
| `Info` | `--name`, `--about`, `--website`, `--picture` | Describes the server to its clients and in the announcement. |
| `Allowed` | `--allow` | The public keys of the clients that may use the server. Everyone by default. |

A client finds the relays of a server with
[`transport.ResolveRelays`](https://pkg.go.dev/github.com/Anthonyushie/contextvm-go/transport#ResolveRelays). It
takes the first of these that has any: the relays you pass, the ones in an `nprofile`, the server's own relay
list, and your fallback relays.

## Interop

CI runs this matrix on every push, against `@contextvm/sdk` 0.14.5 and `cvmi` 0.4.1:

| | Go client, TypeScript server | TypeScript client, Go server |
| --- | --- | --- |
| Plaintext, with handshake | passes | passes |
| Plaintext, stateless | passes | passes |
| Encrypted, kind 1059 | passes | passes |
| Encrypted, kind 21059 | passes | passes |
| Command line | `cvm-go call` to `cvmi serve`: passes | `cvmi call` to `cvm-go serve`: passes |

The Rust SDK is not tested yet.

## Conformance

The TypeScript SDK's test suite is the reference for this SDK. We list its cases one by one and port them to Go:

<!-- Written by: go run ./internal/cmd/conformance-report -w -->

| Milestone                          | Cases | Passing | Skipped | Later | To port |
| ---------------------------------- | ----: | ------: | ------: | ----: | ------: |
| M1: client transport               |   157 |     110 |      28 |    19 |       0 |
| M2: server                         |   159 |      77 |      53 |    29 |       0 |
| M3: encryption                     |    15 |      15 |       0 |     0 |       0 |
| M4: discovery                      |    37 |      20 |       1 |    16 |       0 |
| M5: gateway, proxy, CLI and v0.1.0 |    18 |      17 |       1 |     0 |       0 |
| M6: CEP-8 payments                 |     9 |       0 |       9 |     0 |       0 |
| Total                              |   395 |     239 |      92 |    64 |       0 |

<!-- End of the summary -->

"Skipped" cases test TypeScript internals or options that we do not offer. "Later" cases belong to features that
are not built yet. [CONFORMANCE.md](CONFORMANCE.md) has every case, and each place where we differ on purpose.

## Limitations

- **No payments (CEP-8):** a server cannot charge for its tools, and a client cannot pay.
- **No oversized transfers (CEP-22):** a message has to fit into one Nostr event. Relays limit the size of an
  event, so a very large result may not arrive. We ignore events with more than 1 MiB of content.
- **No open streams (CEP-41).**
- **The API can still change** before v1.0. [CHANGELOG.md](CHANGELOG.md) says what changed.
- **The module path can change too:** this repository may move to the
  [ContextVM organization](https://github.com/ContextVM) before v1.0.
- **Update dependencies one by one.** The Nostr library has no releases yet, so `go get -u` can bring in a version
  that does not fit.

## Links

- [ContextVM documentation](https://docs.contextvm.org/) and
  [specification](https://docs.contextvm.org/reference/spec/ctxvm-draft-spec/)
- The CEPs that this SDK implements: [CEP-4](https://docs.contextvm.org/reference/ceps/cep-4/) (encryption),
  [CEP-6](https://docs.contextvm.org/reference/ceps/cep-6/) (announcements),
  [CEP-17](https://docs.contextvm.org/reference/ceps/cep-17/) (relay lists),
  [CEP-19](https://docs.contextvm.org/reference/ceps/cep-19/) (ephemeral gift wraps),
  [CEP-23](https://docs.contextvm.org/reference/ceps/cep-23/) (profiles) and
  [CEP-35](https://docs.contextvm.org/reference/ceps/informational/cep-35/) (capabilities)
- Not yet: [CEP-8](https://docs.contextvm.org/reference/ceps/cep-8/),
  [CEP-22](https://docs.contextvm.org/reference/ceps/cep-22/) and
  [CEP-41](https://docs.contextvm.org/reference/ceps/cep-41/)
- [API reference](https://pkg.go.dev/github.com/Anthonyushie/contextvm-go)

## Development

You need the current stable Go, a C compiler (for `go test -race`), Node.js 22 or newer, and GNU Make.

```sh
cp .env.example .env   # then fill in the two keys
make vet
make test
```

`make integration` and `make interop` also need a relay on `ws://localhost:3334`. `make conformance` runs only the
tests that are ported from the TypeScript SDK.

## License

[MIT](LICENSE)
