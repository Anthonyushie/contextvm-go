// Command cvm-go connects MCP servers and clients over Nostr (ContextVM).
//
// Install it with:
//
//	go install github.com/Anthonyushie/contextvm-go/cmd/cvm-go@latest
//
// Put a local MCP server on Nostr. It prints the server's public key, which clients need:
//
//	cvm-go serve --name "My server" -- npx -y @modelcontextprotocol/server-everything
//
// See what a server offers, or call one of its tools:
//
//	cvm-go call npub1...
//	cvm-go call npub1... echo message=hello
//
// Use a remote server in an MCP client, as if it were a local one over stdin and stdout:
//
//	cvm-go use npub1...
//
// List the public servers on a relay, or create a key pair:
//
//	cvm-go discover
//	cvm-go keygen
//
// "cvm-go <command> -h" shows the flags of a command. The secret key comes from
// CVM_PRIVATE_KEY or --private-key, else each start makes a new one. Set CVM_DEBUG=1 to
// log every raw event sent and received.
package main
