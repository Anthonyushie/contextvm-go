// An MCP server built with the TypeScript SDK, for the Go interop tests. It prints
// "READY <server hex pubkey>" once it can receive requests, and stops when its
// stdin closes, so it never outlives the test that started it.
//
// With --stdio it is an ordinary local MCP server instead, which speaks MCP over stdin
// and stdout. `cvm-go serve` and `cvmi serve` can put that one on Nostr.
import { McpServer } from "@contextvm/mcp-sdk/server/mcp.js";
import { StdioServerTransport } from "@contextvm/mcp-sdk/server/stdio.js";
import { ApplesauceRelayPool } from "@contextvm/sdk/relay";
import { PrivateKeySigner } from "@contextvm/sdk/signer";
import { NostrServerTransport } from "@contextvm/sdk/transport";
import { z } from "zod";

function requireEnv(name) {
  const value = process.env[name];
  if (!value) throw new Error(`${name} is not set`);
  return value;
}

const text = (value) => ({ content: [{ type: "text", text: String(value) }] });

const server = new McpServer({ name: "ts-interop-server", version: "1.0.0" });
server.registerTool(
  "echo",
  { description: "Returns the message", inputSchema: { message: z.string() } },
  async ({ message }) => text(message),
);
server.registerTool(
  "add",
  { description: "Adds two numbers", inputSchema: { a: z.number(), b: z.number() } },
  async ({ a, b }) => text(a + b),
);

async function serveOnNostr() {
  // The transport does not wait until its subscription is live, and the relay never
  // stores requests, so one sent too early would be lost.
  const live = Promise.withResolvers();
  class RelayPool extends ApplesauceRelayPool {
    subscribe(filters, onEvent) {
      return super.subscribe(filters, onEvent, live.resolve);
    }
  }

  const signer = new PrivateKeySigner(requireEnv("CVM_SERVER_SK"));
  const transport = new NostrServerTransport({
    signer,
    relayHandler: new RelayPool([requireEnv("CVM_RELAY")]),
    encryptionMode: process.env.CVM_ENCRYPTION ?? "disabled",
    giftWrapMode: process.env.CVM_GIFTWRAP ?? "optional",
    serverInfo: { name: "ts-interop-server" },
  });
  await server.connect(transport);
  await live.promise;
  console.log(`READY ${await signer.getPublicKey()}`);

  process.stdin.resume();
  process.stdin.on("end", () => server.close());
}

if (process.argv.includes("--stdio")) {
  await server.connect(new StdioServerTransport());
} else {
  await serveOnNostr();
}
