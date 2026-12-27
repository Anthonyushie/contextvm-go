// Wraps or unwraps one event with the TypeScript SDK, for the Go interop tests. It
// reads one JSON object from stdin:
//
//   {"op": "wrap", "inner": <signed event>, "recipient": <hex>, "kind": 1059 or 21059}
//   {"op": "unwrap", "wrap": <event>, "sk": <hex>}
//
// It prints the gift wrap, or the event inside it, as one line of JSON. It exits with
// 1 on any error.
import { json } from "node:stream/consumers";
import { decryptMessage, encryptMessage } from "@contextvm/sdk/core";
import { PrivateKeySigner } from "@contextvm/sdk/signer";

async function run(input) {
  switch (input.op) {
    case "wrap":
      return encryptMessage(JSON.stringify(input.inner), input.recipient, input.kind);
    case "unwrap":
      return JSON.parse(await decryptMessage(input.wrap, new PrivateKeySigner(input.sk)));
    default:
      throw new Error(`unknown op: ${input.op}`);
  }
}

console.log(JSON.stringify(await run(await json(process.stdin))));
