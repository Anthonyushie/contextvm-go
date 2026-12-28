// An MCP client built with the TypeScript SDK, for the Go interop tests:
//
//   node client.mjs <server npub or hex pubkey>
//
// It lists the tools, calls echo and add, and prints the results as one line of
// JSON, with the relays that it used. It exits with 1 on any error.
//
// It uses the relay in CVM_RELAY. With CVM_DISCOVERY_RELAY instead, it has to find the
// server's relays itself: it asks that relay for the server's relay list (kind 10002).
import { Client } from "@contextvm/mcp-sdk/client";
import { NostrClientTransport } from "@contextvm/sdk/transport";

function requireEnv(name) {
  const value = process.env[name];
  if (!value) throw new Error(`${name} is not set`);
  return value;
}

async function callTool(client, name, args) {
  const result = await client.callTool({ name, arguments: args });
  const text = result.content[0]?.text;
  if (result.isError) throw new Error(`${name} failed: ${text}`);
  return text;
}

const serverPubkey = process.argv[2];
if (!serverPubkey) throw new Error("usage: node client.mjs <server npub or hex pubkey>");

const discoveryRelay = process.env.CVM_DISCOVERY_RELAY;
const relays = discoveryRelay
  ? { discoveryRelayUrls: [discoveryRelay] }
  : { relayHandler: [requireEnv("CVM_RELAY")] };

const client = new Client({ name: "ts-interop-client", version: "1.0.0" });
const transport = new NostrClientTransport({
  signer: requireEnv("CVM_CLIENT_SK"),
  ...relays,
  serverPubkey,
  encryptionMode: process.env.CVM_ENCRYPTION ?? "disabled",
  giftWrapMode: process.env.CVM_GIFTWRAP ?? "optional",
  isStateless: process.env.CVM_STATELESS === "1",
});

try {
  await client.connect(transport);
  const { tools } = await client.listTools();
  const echo = await callTool(client, "echo", { message: "hello from TypeScript" });
  const add = await callTool(client, "add", { a: 2, b: 3 });
  console.log(
    JSON.stringify({
      tools: tools.map((tool) => tool.name),
      echo,
      add,
      relays: transport.getOperationalRelayUrls(),
    }),
  );
} finally {
  await client.close();
}
