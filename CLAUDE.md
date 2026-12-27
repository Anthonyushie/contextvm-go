# contextvm-go: context for AI assistants

## What we are building
A Go SDK for ContextVM: MCP (Model Context Protocol) carried over Nostr. It must interoperate with the
official TypeScript SDK (@contextvm/sdk 0.14.5), which is the reference implementation, and with the
Rust SDK.
Module path: github.com/Anthonyushie/contextvm-go. The repo may move into the ContextVM GitHub org before
v1.0, so the module path appears only in go.mod and import lines.
Milestones: M1 client transport; M2 server; M3 encryption; M4 discovery; M5 gateway, proxy, CLI and
v0.1.0; M6 CEP-8 payments; M7 Lightning lab and v0.2.0.

## How to work with me
- I am a TypeScript developer still learning Go. Prefer simple, explicit Go over clever code.
- Give COMPLETE file contents every time: never fragments, diffs or "..." placeholders.
- After the code, give a short summary: what changed, the commands to run, and the output to expect.
- Build prompts are for building and testing. Do not teach or quiz me during them; explain only what I
  need to run and verify the step.
- A prompt that starts with "LEARN:" is a learning session. Then ignore the previous rule, explain fully,
  and change no code unless I ask.

## Rules
- Current stable Go. Standard library first; ask before adding any dependency.
- gofmt, go vet clean. No global mutable state. context.Context is the first parameter of anything that blocks.
- Wrap errors: fmt.Errorf("doing x: %w", err). No panics in library code.
- Every goroutine has an owner and an exit path (context cancel or channel close). Protect shared maps
  with sync.Mutex. All tests must pass with -race.
- Never invent APIs. Before using a library symbol, check it with `go doc <package> <Symbol>`
  (for example `go doc github.com/modelcontextprotocol/go-sdk/mcp Connection`) or read the source under
  $(go env GOMODCACHE). If go doc disagrees with this file or your memory, go doc wins: tell me what differed.
- Tests are table-driven and live next to the code. Unit tests use the in-memory relay (package
  relay/memrelay), never the network. Integration tests use build tag `integration`; interop tests use
  build tag `interop`; conformance tests are ordinary tests named TestConformance...
- Protocol constants and rules live in package core. Only packages relay and signer import the Nostr
  library directly; everything else goes through them.
- Logs go to stderr through log/slog. Set CVM_DEBUG=1 to log every raw event sent and received.

## Conformance (ContextVM maintainers' guidance, ContextVM/sdk issue #136)
- The TypeScript SDK's test suite is our conformance spec. A clone lives at ../contextvm-ts-sdk
  (github.com/ContextVM/sdk). Its tests sit beside the code as src/**/*.test.ts and run with Bun.
- For every TypeScript test file a prompt names, list each test case in CONFORMANCE.md and mark it
  `port`, `skip` (TypeScript-internal; give the reason) or `later` (a CEP we have not built yet).
- Port each `port` case to a Go test named TestConformance<Area>_<Case>, with the TypeScript file path
  and case name in a comment above it. Mark it `passing` in CONFORMANCE.md once it passes.
  `make conformance` runs them all.
- When our behaviour differs from a TypeScript test, the TypeScript behaviour wins unless the ContextVM
  spec says otherwise. Record every exception in CONFORMANCE.md.

## Libraries
MCP: github.com/modelcontextprotocol/go-sdk v1.9.1
- A custom transport implements mcp.Transport: Connect(ctx) (mcp.Connection, error).
- mcp.Connection: Read(ctx) (jsonrpc.Message, error); Write(ctx, jsonrpc.Message) error; Close() error;
  SessionID() string. Write may be called concurrently. Close may be called more than once.
  Use one Transport per connection; never reuse a Transport.
- jsonrpc.EncodeMessage and jsonrpc.DecodeMessage convert between bytes and messages
  (a request or a response; check the concrete types with go doc).
- server.Connect(ctx, transport, &mcp.ServerSessionOptions{State: ...}) starts one session.
  mcp.ServerSessionState has InitializeParams, InitializedParams and LogLevel.
- Legacy model (protocol 2025-11-25 and earlier): the server rejects requests until the client has sent
  initialize and notifications/initialized. Stateless model (2026-07-28): no handshake.
- Client.Connect first probes server/discover and falls back to the initialize handshake when the server
  does not support it.
- Also used: mcp.NewServer, mcp.AddTool, mcp.NewClient, mcp.NewInMemoryTransports,
  mcp.CommandTransport (spawn a stdio MCP server), mcp.StdioTransport (serve over our own stdin/stdout).

Nostr: fiatjaf.com/nostr (no tagged releases: keep the commit pinned in go.mod; never run go get -u on it)
- nostr.Event{ID, PubKey, CreatedAt, Kind, Tags, Content, Sig}; (*Event).Sign(secretKey);
  Event.VerifySignature(); Event.CheckID(); nostr.Now(); nostr.Generate(); nostr.GetPublicKey(sk);
  nostr.PubKeyFromHex; nostr.SecretKeyFromHex.
- nostr.NewPool(); pool.SubscribeMany(ctx, urls, filter, opts) returns a channel of relay events;
  pool.PublishMany(ctx, urls, evt) returns a channel of publish results.
- nostr.Filter{Kinds, Tags: nostr.TagMap{"p": {...}}, Since}.
- Package nip44: conversation key, Encrypt, Decrypt. Package nip19: npub, nsec, nprofile.
- Package keyer: keyer.New(ctx, pool, input, opts) accepts hex, nsec or a bunker URL;
  keyer.NewPlainKeySigner(sk). A nostr.Keyer has SignEvent, GetPublicKey, Encrypt and Decrypt (NIP-44).
- Do NOT use nip59's GiftWrap for ContextVM: it builds the two-layer seal and wrap. ContextVM uses one layer.

## Protocol facts (ContextVM spec and the @contextvm/sdk 0.14.5 source)
- Kinds: 25910 ContextVM message (ephemeral); 1059 gift wrap; 21059 ephemeral gift wrap;
  11316 server announcement; 11317 tools list; 11318 resources list; 11319 resource templates list;
  11320 prompts list; 10002 relay list; 0 profile; 5 deletion.
- A message is a kind 25910 event whose content is the JSON-RPC message string, unchanged.
  Tags: ["p", <recipient hex pubkey>] on every message; responses also carry ["e", <request event id>].
  The e tag holds the INNER request event id, never a wrap's id. TypeScript clients drop any response
  without an e tag that matches one of their pending requests.
- Subscription filter: kinds [25910, 1059, 21059], "#p": [own pubkey], since: now.
  Never filter by author: wraps are signed by random keys. A client accepts only events whose
  (inner) pubkey is the server's.
- Encryption (CEP-4, CEP-19), one layer: sign the 25910 event with the real key; JSON-serialize it;
  NIP-44 v2 encrypt it with the conversation key of (a fresh random secret key, the recipient pubkey);
  put the ciphertext in the content of a kind 1059 or 21059 event signed by that random key, with tags
  exactly [["p", recipient]] and created_at = now. Do NOT backdate created_at: receivers subscribe with
  since = now. To receive: decrypt with your own key and the wrap's pubkey, parse the inner event,
  check its id and signature, require kind 25910. The inner pubkey is the real sender.
- Encryption modes: disabled (ignore wraps), required (ignore plaintext), optional (accept both).
  In optional mode the TypeScript client encrypts by default. A server answers in the same form as the
  request: plaintext gets plaintext, and the wrap kind is mirrored. Gift-wrap modes: optional, ephemeral
  (always 21059), persistent (always 1059). In optional, prefer 21059 when the peer advertised
  support_encryption_ephemeral.
- Capability tags are single-element tags: ["support_encryption"], ["support_encryption_ephemeral"],
  ["support_oversized_transfer"], ["support_open_stream"]. A client sends its capability tags on its first
  message. A server sends "common tags" on its first message to each client: name, about, website and
  picture tags (for example ["name", "My server"]) plus its capability tags (CEP-35).
  support_encryption is sent when the mode is not disabled; support_encryption_ephemeral when, in
  addition, the gift-wrap mode is not persistent.
- Sessions: initialize, its result, then notifications/initialized. Stateless clients skip the handshake.
  The TypeScript client in stateless mode answers initialize itself with
  {protocolVersion "2025-11-25", serverInfo {name "Emulated-Stateless-Server", version "1.0.0"},
  capabilities {tools {listChanged true}, prompts {listChanged true}, resources {subscribe true, listChanged true}}}
  and swallows notifications/initialized. `cvmi call` is stateless by default.
  The TypeScript SDK speaks MCP protocol versions up to 2025-11-25.
- Authorization: an optional allowlist of client pubkeys. Requests from others are ignored, except on
  announced (public) servers, which reply with JSON-RPC error -32000 "Unauthorized".
- Discovery (CEP-6): replaceable events signed by the server key. 11316: content = JSON of the initialize
  result, tags = common tags (plus pricing tags). 11317 to 11320: content = JSON of the tools/list,
  resources/list, resources/templates/list and prompts/list results. Delete them with a kind 5 event
  (["e", <id>] tags) on shutdown. CEP-17: kind 10002 with ["r", <url>] tags lists the server's relays.
  CEP-23: kind 0 profile metadata.
- TypeScript clients choose relays in this order: configured relays, nprofile hints, the server's kind 10002
  list (fetched from discovery relays), then fallback relays.
- Payments (CEP-8): pricing tags ["cap", "tool:<name>", "<amount>" or "<min>-<max>", "<unit>"]
  (also "prompt:<name>" and "resource:<uri>"); payment method tag ["pmi", "bitcoin-lightning-bolt11"];
  a client may send ["payment_interaction", "transparent" | "explicit_gating"]. Notifications:
  notifications/payment_required, notifications/payment_accepted, notifications/payment_rejected.
  Errors: -32042 payment required (explicit gating), -32043 payment pending, -32000 capacity reached.
  Default payment TTL: 300 s.
- Oversized payloads (CEP-22): messages over 48,000 bytes are split into 48,000-byte chunks inside
  notifications/progress frames with a "sha256:" digest. Open streams (CEP-41) use the same framing.
  Neither is in v0.1.0 or v0.2.0.
- TypeScript defaults worth copying: 1,000 server sessions (LRU), 30 s timeouts.
- Duplicate messages: always remember the last 40,000, and up to 100,000 while they are newer than 35 minutes.
  This is stricter than TypeScript on purpose: see exception 2 of M1 in CONFORMANCE.md.

## Packages
core, giftwrap, relay (Pool interface and fiatjaf adapter), relay/memrelay (in-memory fake), signer,
transport (ClientTransport, Server), discovery, gateway, proxy, payments, cmd/cvm-go, examples/,
internal/testutil, interop/ (Go interop tests), interop/ts (TypeScript harness), CONFORMANCE.md.

## Design rules
1. transport.Server keeps one relay subscription. A dispatcher goroutine unwraps, verifies, dedupes,
   authorizes and routes each event by sender pubkey. Each client pubkey gets its own connection and its
   own MCP session: a new Transport per client, passed to server.Connect.
2. Per-connection state: JSON-RPC request id to request event id (for e tags); whether the client encrypts
   and with which wrap kind; the peer's capability flags; whether the common tags have been sent.
3. If a new client's first message is not initialize, connect it with ServerSessionOptions.State filled in,
   so the session counts as initialized.
4. Publishing succeeds when at least one relay accepts the event.
5. Evicting a client (session cap or idle timeout) closes its connection, which ends its MCP session.

## Local test setup
- Relay: in ../contextvm-relay run `go run .`, which listens on ws://localhost:3334.
- Keys: these load CVM_SERVER_SK, CVM_CLIENT_SK and CVM_RELAY from .env.
  Git Bash: `set -a; source .env; set +a`
  PowerShell: `Get-Content .env | Where-Object { $_ -match '^\w+=' } | ForEach-Object { $k, $v = $_ -split '=', 2; Set-Item "env:$k" $v }`
- TypeScript server: npx -y cvmi@0.4.1 serve --relays ws://localhost:3334 --private-key $CVM_SERVER_SK
  -- npx -y @modelcontextprotocol/server-everything
- TypeScript client: npx -y cvmi@0.4.1 call <server npub or hex> echo message=hi --relays ws://localhost:3334
  --private-key $CVM_CLIENT_SK   (add --stateful to force the handshake)
- cvmi and the examples encrypt by default. To test another mode, pass --encryption-mode required or
  --encryption-mode disabled to cvmi. examples/server answers both forms; examples/client always encrypts.