// Package transport carries MCP sessions over Nostr. It provides ClientTransport for
// MCP clients and Server for MCP servers. Both work with the official MCP Go SDK
// (github.com/modelcontextprotocol/go-sdk).
//
// Clients and servers know each other by their Nostr public keys, and exchange their
// messages through relays. So a server needs no domain name, no open port and no
// account anywhere.
//
// Messages are encrypted unless the option Encryption says otherwise. The relays still
// see who a message is for, but not what it says or who sent it.
//
// Payments (CEP-8), oversized transfers (CEP-22) and open streams (CEP-41) are not
// built yet.
package transport
