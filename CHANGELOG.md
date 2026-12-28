# Changelog

This file lists what changed in each release. The format follows
[Keep a Changelog](https://keepachangelog.com/en/1.1.0/), and the versions follow
[Semantic Versioning](https://semver.org/). Before v1.0, a minor version can break the API.

## [0.1.0] - 2026-12-28

The first release.

### Added

- **transport:** `ClientTransport` connects a client of the official MCP Go SDK to a ContextVM server.
  `Server` serves an MCP server to many clients, each with its own session. Both can skip the MCP handshake
  (stateless), and support MCP versions up to 2026-07-28.
- **Encryption:** gift wraps of the kinds 1059 (CEP-4) and 21059 (CEP-19), with the modes optional, required and
  disabled.
- **Discovery:** announcements (CEP-6), relay lists (CEP-17), profiles (CEP-23) and capability tags (CEP-35).
  `ResolveRelays` finds the relays of a server.
- **Access and limits:** an optional list of the clients that may use a server. A server keeps up to 1,000
  sessions, and ignores events with more than 1 MiB of content.
- **gateway:** puts an MCP server that speaks over stdin and stdout on Nostr, with a process for each client.
- **proxy:** makes a remote server look like a local one.
- **cvm-go:** a command-line tool with `keygen`, `serve`, `use`, `call` and `discover`.
- **relay/memrelay:** a relay in memory, for tests.
- **Tests:** interop tests against `@contextvm/sdk` 0.14.5 and `cvmi` 0.4.1 in both directions, and the
  TypeScript test cases listed in [CONFORMANCE.md](CONFORMANCE.md).

### Not included yet

- Payments (CEP-8), oversized transfers (CEP-22) and open streams (CEP-41).

[0.1.0]: https://github.com/Anthonyushie/contextvm-go/releases/tag/v0.1.0
