# Conformance

## Summary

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

"To port" counts the cases with the status `port`. After a change in a table, run `go run ./internal/cmd/conformance-report -w`. It updates the numbers and lists the TypeScript test files that this file does not mention yet. A test fails while the numbers are wrong.

## Reference

- SDK: [ContextVM/sdk](https://github.com/ContextVM/sdk), package `@contextvm/sdk` 0.14.5
- Tag: `v0.14.5`
- Commit: `ae12626c86f93e27aa813feb552eb960aa78830a`
- Local clone: `../contextvm-ts-sdk`

## Rules

1. The TypeScript test suite is the spec: list every case of each named test file as `port`, `skip` (give the reason) or `later` (a CEP not built yet), and mark a ported case `passing` once its `TestConformance<Area>_<Case>` test passes.
2. When our behaviour differs, the TypeScript behaviour wins unless the ContextVM spec says otherwise; record every exception under Notes.

## Table format

Each milestone section below gets a table with these columns.

| TypeScript file | Case | Status | Go test | Notes |
| --- | --- | --- | --- | --- |

## M1: client transport

File paths start in `src/`.

Exceptions:

1. `ClientOptions.ServerPubKey` is a `nostr.PubKey`, so programs read npub, nprofile and hex themselves, as `examples/client` does. Its error does not repeat the input, because that can be a secret key.
2. TypeScript forgets a message once it is 30 minutes older than the newest one. If someone sends that message again later, it is handled again. We always remember the last 40,000 messages, and forget by age only beyond that. The age limit is 35 minutes, because clocks differ and a message is a little older than its gift wrap. Both remember at most 100,000 messages. In TypeScript, messages with a time in the future stay until that time, so many of them can fill the cache and switch it off. We count them as sent when they arrive.
3. TypeScript limits how many requests can wait and drops the oldest without an answer. Ours have no such limit: each one ends with an error response after `ClientOptions.Timeout`.
4. TypeScript makes a random key when the private key is missing. `signer.New` returns an error, so a missing setting is noticed. `signer.Generate` makes a random key.
5. TypeScript tries to publish forever while no relay answers. `ClientTransport` gives up after `ClientOptions.Timeout`, or when the response arrives without a confirmation from the relay.
6. TypeScript keeps the first event with the server's tags, so a program can also read custom tags. `ServerInfo` returns only the tags that we know: name, about, website, picture and the capabilities.
7. The TypeScript client chooses its relays when it connects. With us, a program calls `ResolveRelays` first and passes the result on. Without discovery relays, TypeScript asks six public relays that are built in. We only ever contact relays that the program names.
8. `ClientTransport` adds a tag `["nonce", <random text>]` to every message. The ContextVM spec does not have this tag, and servers ignore it. An event id depends only on the key, the time in seconds, the tags and the content. So without the tag, two programs with the same key that send the same request in the same second send the same event, and the server ignores the second one as a duplicate. With the TypeScript client, this can still happen.
9. TypeScript handles five messages at a time, lets 100 more wait, and drops the rest without a word. We handle one at a time, let 1,000 wait, and log what we drop. Relays pass messages on faster than we can decrypt them, so with 100 places we would lose messages when about 170 clients write at the same moment. With 1,000 places, that takes about 1,700. A server has at most 1,000 sessions by default.

| TypeScript file | Case | Status | Go test | Notes |
| --- | --- | --- | --- | --- |
| `transport/base-nostr-transport.test.ts` | NostrServerTransport accepts a hex string signer | passing | `TestConformanceBaseTransport_ServerSigner` | `signer.New` reads the hex key |
| `transport/base-nostr-transport.test.ts` | NostrServerTransport accepts a NostrSigner instance | passing | `TestConformanceBaseTransport_ServerSigner` | Any `nostr.Keyer` |
| `transport/base-nostr-transport.test.ts` | NostrClientTransport accepts a hex string signer | passing | `TestConformanceBaseTransport_Signer` | `signer.New` reads the hex key |
| `transport/base-nostr-transport.test.ts` | NostrClientTransport accepts a NostrSigner instance | passing | `TestConformanceBaseTransport_Signer` | Any `nostr.Keyer` |
| `transport/base-nostr-transport.test.ts` | hex string signer produces correct public key | passing | `TestConformanceBaseTransport_Signer` |  |
| `transport/base-nostr-transport.test.ts` | matches the real signed and gift-wrapped event size without signing | later |  | CEP-22: oversized payloads |
| `transport/base-nostr-transport.test.ts` | matches the real signed event size on the unencrypted path | later |  | CEP-22: oversized payloads |
| `transport/base-nostr-transport.test.ts` | resolveSafeOversizedChunkSize binary search never touches the signer | later |  | CEP-22: oversized payloads |
| `transport/nostr-client-transport.test.ts` | measures final published event size above logical JSON-RPC size | later |  | CEP-22: oversized payloads |
| `transport/nostr-client-transport.test.ts` | derives a chunk size that fits within the published event threshold | later |  | CEP-22: oversized payloads |
| `transport/nostr-client-transport.test.ts` | should connect and list tools in stateless mode | passing | `TestConformanceStateless_FirstRequest` |  |
| `transport/nostr-client-transport.test.ts` | should handle server restart and continue processing requests | passing | `TestConformanceClient_ServerRestart` |  |
| `transport/nostr-client-transport.test.ts` | should expose minimal initialize event convenience accessors | later |  | CEP-35: reading the server's common tags |
| `transport/nostr-client-transport.test.ts` | should drop correlated notifications (with e tag) when e is unknown | passing | `TestConformanceClient_Notifications` |  |
| `transport/nostr-client-transport.test.ts` | should route correlated notifications (with e tag) when e matches a pending request | passing | `TestConformanceClient_Notifications` |  |
| `transport/nostr-client-transport.test.ts` | forwards open-stream progress notifications to the upstream transport handlers | passing | `TestConformanceClient_Notifications` | Content only: `mcp.Connection` has no way to pass on event ids |
| `transport/nostr-client-transport.test.ts` | should route uncorrelated notifications (without e tag) as notifications | passing | `TestConformanceClient_Notifications` |  |
| `transport/nostr-client-transport.test.ts` | captures tools/list response envelope so consumers can access cap tags | later |  | CEP-8: price tags |
| `transport/nostr-client-transport.test.ts` | keeps later tools/list cap tags out of the learned baseline event | later |  | CEP-8 and CEP-35 |
| `transport/nostr-client-transport.test.ts` | preserves initialize baseline metadata after later tools/list responses | later |  | CEP-8 and CEP-35 |
| `transport/nostr-client-transport.test.ts` | learns discovery tags from first stateless server response | passing | `TestConformanceStateless_FirstRequest` | Without custom tags: exception 6. CEP-22 is not built |
| `transport/nostr-client-transport.test.ts` | learns discovery tags from first stateless response with progress token | passing | `TestConformanceStateless_FirstRequest` |  |
| `transport/nostr-client-transport.test.ts` | onmessageWithContext is an own instance property (regression: ES2018 field without initialiser is not an own property) | skip |  | About JavaScript class fields |
| `transport/nostr-client-transport.test.ts` | accepts npub as serverPubkey input and normalizes it to hex | passing | `TestConformanceClient_ServerPubKey` | In `examples/client`: exception 1 |
| `transport/nostr-client-transport.test.ts` | accepts nprofile as serverPubkey input and normalizes it to hex | passing | `TestConformanceClient_ServerPubKey` | In `examples/client`: exception 1 |
| `transport/nostr-client-transport.test.ts` | stateless emulated initialize fires both onmessage and onmessageWithContext (regression: withClientPayments drops stateless init) | skip |  | TypeScript-internal: it has two callbacks for messages. `TestConformanceStateless_Handshake` covers the answer |
| `transport/nostr-client-transport.test.ts` | throws a clear error for unsupported serverPubkey formats | passing | `TestConformanceClient_ServerPubKey` | In `examples/client`: exception 1 |
| `transport/nostr-client-transport.test.ts` | uses nprofile relay hints when no operational relays are configured | passing | `TestConformanceRelays_Order` |  |
| `transport/nostr-client-transport.test.ts` | getOperationalRelayUrls returns configured URLs before start and resolved hints after | passing | `TestConformanceRelays_Order` | The result of `ResolveRelays`: exception 7 |
| `transport/nostr-client-transport.test.ts` | getOperationalRelayUrls returns resolved URLs after resolution swaps the handler | passing | `TestConformanceRelays_Order` | The result of `ResolveRelays`: exception 7 |
| `transport/nostr-client-transport.test.ts` | uses bootstrap discovery relays by default when none are provided | skip |  | No default discovery relays: exception 7 |
| `transport/nostr-client-transport.test.ts` | explicit discovery relays override bootstrap discovery relays | passing | `TestConformanceRelays_Order` |  |
| `transport/nostr-client-transport.test.ts` | stores configured fallback operational relays separately from discovery relays | passing | `TestConformanceRelays_Order` |  |
| `transport/nostr-client-transport.test.ts` | allows omitting relayHandler when using discovery-based resolution | skip |  | No default discovery relays: exception 7 |
| `transport/nostr-client-transport.test.ts` | resolves relay-list metadata from discovery relays when no operational relays are configured | passing | `TestConformanceRelays_Order` |  |
| `transport/nostr-client-transport.test.ts` | uses fallback operational relays when discovery does not resolve a usable relay list | passing | `TestConformanceRelays_Order` |  |
| `transport/nostr-client-transport.test.ts` | prefers discovery relays over fallback relays when discovery resolves first | passing | `TestConformanceRelays_Order` |  |
| `transport/nostr-client-transport.test.ts` | uses fallback relays when CEP-17 discovery returns no operational relays | passing | `TestConformanceRelays_Order` |  |
| `transport/nostr-client-transport.test.ts` | uses CEP-17 discovered relays even when fallback relays connect first | passing | `TestConformanceRelays_Order` |  |
| `transport/nostr-transport-deduplication.test.ts` | client: decrypts only once for duplicate gift-wrap deliveries | passing | `TestConformanceDeduplication_GiftWraps` |  |
| `transport/nostr-transport-deduplication.test.ts` | client: decrypts ephemeral gift wrap kind as well | passing | `TestConformanceDeduplication_GiftWraps` |  |
| `transport/nostr-transport-deduplication.test.ts` | client: drops duplicate plain inbound deliveries before dispatch | passing | `TestConformanceDeduplication_Client` |  |
| `transport/nostr-transport-deduplication.test.ts` | client: does not let a bad-signature copy suppress the genuine plain event | passing | `TestConformanceDeduplication_BadSignatureCopy` | In `relay`: our `Pool` checks signatures |
| `transport/nostr-transport-deduplication.test.ts` | client: processes a decrypted inner event only once even if delivered in multiple gift-wrap envelopes | passing | `TestConformanceDeduplication_GiftWraps` |  |
| `transport/nostr-transport-deduplication.test.ts` | server: decrypts only once for duplicate gift-wrap deliveries | passing | `TestConformanceDeduplication_GiftWraps` |  |
| `transport/nostr-transport-deduplication.test.ts` | server: decrypts ephemeral gift wrap kind as well | passing | `TestConformanceDeduplication_GiftWraps` |  |
| `transport/nostr-transport-deduplication.test.ts` | server: retains earliest inner event across >20,000 events within 30-minute window even after outer LRU eviction | passing | `TestConformanceDeduplication_ManyMessages` |  |
| `transport/nostr-transport-deduplication.test.ts` | server & client: quiet-period wall-clock advance (>2 hours) does not expire retained events | passing | `TestConformanceDeduplication_Client`, `TestConformanceDeduplication_Server` |  |
| `transport/nostr-transport-deduplication.test.ts` | server: watermark advance evicts entries older than RESUBSCRIBE_SINCE_GUARD_SECONDS | passing | `TestConformanceDedupCache_Remembers` | Only when we remember more than 40,000: exception 2 |
| `transport/nostr-transport-deduplication.test.ts` | server: NIP-59 randomized outer timestamps do not control inner event retention | passing | `TestConformanceDeduplication_WrapTimestamps` |  |
| `transport/nostr-transport-deduplication.test.ts` | server & client: skewed-clock events (>30 minutes behind watermark) are still accepted | passing | `TestConformanceDeduplication_Client`, `TestConformanceDeduplication_Server` |  |
| `transport/nostr-transport-deduplication.test.ts` | server & client: invalid-signature events neither advance watermark nor enter dedup cache | passing | `TestConformanceRelayPool_ResumePoint`, `TestConformanceDeduplication_BadSignatureCopy`, `TestConformanceDeduplication_Server`, `TestConformanceInnerEvent_Signature` | The client half is in `relay` |
| `transport/nostr-transport-deduplication.test.ts` | server: a valid future-dated event keeps earlier IDs remembered and replays suppressed | passing | `TestConformanceDeduplication_Server` |  |
| `transport/event-dedup-cache.test.ts` | validates maxAgeSeconds and maxEntries in constructor | skip |  | Our limits are constants |
| `transport/event-dedup-cache.test.ts` | enforces maxEntries DoS backstop by evicting oldest entries first within the age window | passing | `TestConformanceDedupCache_Remembers` |  |
| `transport/event-dedup-cache.test.ts` | retains >20,000 events within the 30-minute window without count-based eviction | passing | `TestConformanceDedupCache_ManyMessages` |  |
| `transport/event-dedup-cache.test.ts` | does not expire retained IDs when wall clock advances during quiet periods | passing | `TestConformanceDedupCache_Remembers` |  |
| `transport/event-dedup-cache.test.ts` | prunes entries once newestVerifiedCreatedAt advances past createdAt + maxAgeSeconds | passing | `TestConformanceDedupCache_Remembers` | Only when we remember more than 40,000: exception 2 |
| `transport/event-dedup-cache.test.ts` | prunes out-of-order timestamps in exact chronological order | passing | `TestConformanceDedupCache_Remembers` |  |
| `transport/event-dedup-cache.test.ts` | does not retain already-expired skewed-clock events or regress watermark | passing | `TestConformanceDedupCache_Remembers` | Only when we remember more than 40,000: exception 2 |
| `transport/event-dedup-cache.test.ts` | ignores duplicate adds and non-finite timestamps | passing | `TestConformanceDedupCache_Remembers` | A `nostr.Timestamp` is always a whole number |
| `transport/event-dedup-cache.test.ts` | clear() empties entries and resets newestCreatedAt | skip |  | Every server and connection has its own log, which is never cleared |
| `transport/event-dedup-cache.test.ts` | a future-dated event does not advance the watermark or disable dedup | passing | `TestConformanceDedupCache_Remembers` |  |
| `transport/nostr-client/correlation-store.test.ts` | stores request with eventId | passing | `TestConformanceCorrelation_Response` |  |
| `transport/nostr-client/correlation-store.test.ts` | stores initialize request flag | passing | `TestConformanceCorrelation_Response` |  |
| `transport/nostr-client/correlation-store.test.ts` | restores original request id | passing | `TestConformanceCorrelation_Response` |  |
| `transport/nostr-client/correlation-store.test.ts` | returns false for unknown eventId | passing | `TestConformanceCorrelation_Response` |  |
| `transport/nostr-client/correlation-store.test.ts` | removes request after resolution | passing | `TestConformanceCorrelation_Response` |  |
| `transport/nostr-client/correlation-store.test.ts` | removes existing request | passing | `TestConformanceCorrelation_ForgetsRequest` | After a failed publish or a timeout |
| `transport/nostr-client/correlation-store.test.ts` | returns false for unknown request | skip |  | Return value of a private method |
| `transport/nostr-client/correlation-store.test.ts` | removes all pending requests | passing | `TestConformanceCorrelation_ForgetsRequest` | When the connection closes |
| `transport/nostr-client/correlation-store.test.ts` | triggers onRequestEvicted when limit reached | passing | `TestConformanceCorrelation_ForgetsRequest` | By time, not by count: exception 3 |
| `transport/nostr-client/inbound-notification-dispatcher.test.ts` | forwards every oversized progress frame as a notification and routes the reassembled response to handleResponse | later |  | CEP-22: oversized payloads |
| `transport/nostr-client/inbound-notification-dispatcher.test.ts` | routes open-stream progress frames through the open-stream receiver and lets them fall through | later |  | CEP-41: open streams |
| `transport/nostr-client/inbound-notification-dispatcher.test.ts` | routes a reassembled notification payload back through handleNotification (not handleResponse) | later |  | CEP-22: oversized payloads |
| `transport/nostr-client/inbound-notification-dispatcher.test.ts` | warns and skips handleResponse when an oversized response completes without a correlation id | later |  | CEP-22: oversized payloads |
| `transport/nostr-client/inbound-notification-dispatcher.test.ts` | does not intercept notifications that do not carry a progress frame | passing | `TestConformanceClient_Notifications` |  |
| `transport/nostr-client/outbound-sender.test.ts` | binds a tools/call progress token synchronously, before the publish callback | later |  | CEP-41: open streams |
| `transport/nostr-client/outbound-sender.test.ts` | does not bind when the tools/call carries no progress token | later |  | CEP-41: open streams |
| `transport/nostr-client/outbound-sender.test.ts` | does not bind for non-tools/call requests even with a progress token | later |  | CEP-41: open streams |
| `transport/nostr-client/outbound-sender.test.ts` | binds before the oversized path even runs (oversized streaming requests) | later |  | CEP-22 and CEP-41 |
| `signer/private-key-signer.test.ts` | constructor correctly initializes privateKey and publicKey | passing | `TestConformanceSigner_PublicKey` |  |
| `signer/private-key-signer.test.ts` | constructor correctly initializes privateKey and publicKey from undefined privateKey | passing | `TestConformanceSigner_GeneratedKey` | `New` refuses an empty key: exception 4 |
| `signer/private-key-signer.test.ts` | nip44 encrypt and decrypt work correctly | passing | `TestConformanceSigner_NIP44` |  |
| `signer/private-key-signer.test.ts` | getPublicKey() returns the correct public key | passing | `TestConformanceSigner_PublicKey` |  |
| `signer/private-key-signer.test.ts` | signEvent() correctly signs an UnsignedEvent | passing | `TestConformanceSigner_SignEvent` |  |
| `relay/applesauce-relay-pool.test.ts` | should connect, publish, and subscribe to a mock relay | passing | `TestConformanceRelayPool_ConnectPublishSubscribe` |  |
| `relay/applesauce-relay-pool.test.ts` | should handle EOSE (End of Stored Events) correctly | passing | `TestConformanceRelayPool_EOSE` | `Subscribe` returns at the EOSE |
| `relay/applesauce-relay-pool.test.ts` | should unsubscribe correctly | passing | `TestConformanceRelayPool_Unsubscribe` | End the context |
| `relay/applesauce-relay-pool.test.ts` | should handle multiple relays | passing | `TestConformanceRelayPool_MultipleRelays` |  |
| `relay/applesauce-relay-pool.test.ts` | should handle offline relays in the pool | passing | `TestConformanceRelayPool_OfflineRelay` |  |
| `relay/applesauce-relay-pool.test.ts` | should eventually publish after a relay outage and recovery | passing | `TestConformanceRelayPool_PublishAfterOutage` |  |
| `relay/applesauce-relay-pool.test.ts` | should rebuild on liveness timeout (unresponsive relay) | passing | `TestConformanceRelayPool_ReconnectsToUnresponsiveRelay` |  |
| `relay/applesauce-relay-pool.test.ts` | should handle rebuild triggers without crashing (graceful degradation) | passing | `TestConformanceRelayPool_ReconnectsToUnresponsiveRelay` |  |
| `relay/applesauce-relay-pool.test.ts` | should cleanup subscription descriptors on unsubscribe | skip |  | Checks a private map |
| `relay/applesauce-relay-pool.test.ts` | should handle disconnect during rebuild gracefully | passing | `TestConformanceRelayPool_CloseStopsReconnecting` |  |
| `relay/applesauce-relay-pool.test.ts` | should restore subscription delivery after relay disconnect/reconnect | passing | `TestConformanceRelayPool_RestoresSubscription` |  |
| `relay/applesauce-relay-pool.test.ts` | should restore subscription via rebuild when applesauce auto-recovery is disabled | skip |  | Turns off one of two recovery layers, and we have only one |
| `relay/applesauce-relay-pool.test.ts` | should trigger rebuild when no relays can connect (non-existent relay URL) | passing | `TestConformanceRelayPool_KeepsTryingToConnect` |  |
| `relay/applesauce-relay-pool.test.ts` | should detect half-open connection, rebuild, and recover when relay becomes responsive | passing | `TestConformanceRelayPool_RecoversFromUnresponsiveRelay` |  |
| `relay/applesauce-relay-pool.test.ts` | should detect relay becoming unresponsive and trigger rebuild | passing | `TestConformanceRelayPool_ReconnectsToUnresponsiveRelay` |  |
| `relay/applesauce-relay-pool.test.ts` | passes supported relayOptions through to underlying Relay instances | skip |  | Passes options to the applesauce library |
| `relay/applesauce-relay-pool.test.ts` | late liveness-probe timeout after disconnect() does not resurrect the pool | passing | `TestConformanceRelayPool_CloseStopsReconnecting` |  |
| `relay/applesauce-relay-pool.test.ts` | resolves true and sends no rebuild when all connected relays answer | skip |  | `probe()` is a method we do not have; our pool checks by itself |
| `relay/applesauce-relay-pool.test.ts` | resolves false and awaits the triggered rebuild on timeout | skip |  | `probe()` is a method we do not have; our pool checks by itself |
| `relay/applesauce-relay-pool.test.ts` | resolves true without probing when there are no active subscriptions | skip |  | `probe()` is a method we do not have; our pool checks by itself |
| `relay/applesauce-relay-pool.test.ts` | resolves false after disconnect() and never resurrects | skip |  | `probe()` is a method we do not have; our pool checks by itself |
| `relay/applesauce-relay-pool.test.ts` | concurrent probes share a single in-flight probe | skip |  | `probe()` is a method we do not have; our pool checks by itself |
| `relay/applesauce-relay-pool.test.ts` | probe() detects a half-open relay, triggers rebuild, and recovers | skip |  | `probe()` is a method we do not have; our pool checks by itself |
| `relay/applesauce-relay-pool.test.ts` | a failing rebuild is logged, not surfaced as an unhandled rejection | skip |  | About unhandled JavaScript promise rejections |
| `relay/applesauce-relay-pool.test.ts` | restored subscriptions re-request only the guard window instead of the whole session | passing | `TestConformanceRelayPool_ResumePoint` |  |
| `relay/applesauce-relay-pool.test.ts` | automatic recovery after a connection drop re-requests only the guard window | passing | `TestConformanceRelayPool_ResumePoint` |  |
| `relay/applesauce-relay-pool.test.ts` | a near-future envelope cannot push the restore point past unseen requests | passing | `TestConformanceRelayPool_ResumePoint` |  |
| `relay/applesauce-relay-pool.test.ts` | history-seeking filters without since are restored unchanged | passing | `TestConformanceRelayPool_ResumePoint` | The request is the same, but our pool delivers each event once |
| `relay/applesauce-relay-pool.publish-abort.test.ts` | publish() forwards configured publishOptions to each relay.publish() | skip |  | Passes options to the applesauce library |
| `relay/applesauce-relay-pool.publish-abort.test.ts` | publish() rejects an oversized EVENT frame without retrying | passing | `TestConformancePublish_OversizedEvent` | The limit is fixed at the TypeScript default, 128 KiB |
| `relay/applesauce-relay-pool.publish-abort.test.ts` | publish() stops retrying after abortSignal is aborted (prevents zombie loops) | passing | `TestConformancePublish_StopsRetrying` |  |
| `relay/applesauce-relay-pool.publish-abort.test.ts` | disconnect() cancels in-flight publish retries (lifecycle abort) | passing | `TestConformancePublish_StopsRetrying` |  |
| `relay/applesauce-relay-pool.publish-abort.test.ts` | publish() treats zero acknowledgements during rebuild as ambiguous and retries | passing | `TestConformancePublish_RetriesWithoutAnswer` |  |
| `relay/applesauce-relay-pool.publish-abort.test.ts` | publish() does not retry duplicate relay responses once a relay answered | passing | `TestConformancePublish_DoesNotRetryRefusal` |  |
| `relay/applesauce-relay-pool.publish-abort.test.ts` | publish() does not retry terminal relay rejections like mute | passing | `TestConformancePublish_DoesNotRetryRefusal` |  |
| `relay/applesauce-relay-pool.publish-abort.test.ts` | publish() does not retry unknown negative responses once a connected relay answered | passing | `TestConformancePublish_DoesNotRetryRefusal` |  |
| `relay/applesauce-relay-pool.publish-abort.test.ts` | publish() retries when acknowledgements are missing and no relay answered | passing | `TestConformancePublish_RetriesWithoutAnswer` | An attempt lasts up to 7 s, not 10 s |
| `relay/applesauce-relay-pool.publish-abort.test.ts` | first-ack (default) resolves on the first accepted OK without waiting for stragglers | passing | `TestConformancePublish_FirstAcceptWins` |  |
| `relay/applesauce-relay-pool.publish-abort.test.ts` | ackMode 'all' waits for every relay ladder to settle | skip |  | An option we do not offer |
| `relay/applesauce-relay-pool.publish-abort.test.ts` | a zombie-only pool retries without misreporting relay rejection | passing | `TestConformancePublish_SilenceIsNotRefusal` |  |
| `relay/applesauce-relay-pool.publish-abort.test.ts` | explicit rejection from one relay is terminal even when the other relay never answered | passing | `TestConformancePublish_RefusalWinsOverSilence` |  |
| `relay/applesauce-relay-pool.publish-abort.test.ts` | non-timeout errors on a connected relay are terminal rejections | passing | `TestConformancePublish_DoesNotRetryRefusal` |  |
| `relay/applesauce-relay-pool.publish-abort.test.ts` | non-timeout errors on a disconnected relay are retried, not terminal | passing | `TestConformancePublish_RetriesWithoutAnswer` |  |
| `relay/applesauce-relay-pool.publish-abort.test.ts` | an empty relay set is retried as no-answer rather than hanging | skip |  | Relays are an argument of `Publish`, and an empty list is an error |
| `relay/applesauce-relay-pool.publish-abort.test.ts` | a RelayEventTimeoutError on a connected relay is retried, not a terminal rejection | skip |  | Error types of the applesauce library; `RetriesWithoutAnswer` covers a missing answer |
| `relay/applesauce-relay-pool.publish-abort.test.ts` | a bare suspendable-timeout error on a connected relay is retried, not a terminal rejection | skip |  | Error types of the applesauce library; `RetriesWithoutAnswer` covers a missing answer |
| `relay/applesauce-relay-pool.publish-abort.test.ts` | an attempt does not retry inside applesauce (the pool owns the retry loop) | skip |  | An option of the applesauce library |
| `transport/inbound-limits.test.ts` | drops oversized ASCII and UTF-8 payloads before invoking event processing | passing | `TestConformanceInbound_ContentSize` | The limit is 1 MiB. The server and the client both have it |
| `core/utils/task-queue.test.ts` | bounds waiting work while preserving concurrency and recovering capacity | passing | `TestConformanceInbound_WaitingEvents` | With other numbers: exception 9 |
| `transport/nostr-client/server-identity.test.ts` | accepts a valid 64-character lowercase hex pubkey | passing | `TestConformanceServerIdentity_Parse` | Not if no private key can belong to it: `fiatjaf.com/nostr` checks that |
| `transport/nostr-client/server-identity.test.ts` | accepts uppercase and mixed-case hex pubkeys | passing | `TestConformanceServerIdentity_Parse` |  |
| `transport/nostr-client/server-identity.test.ts` | accepts a valid npub and returns the underlying pubkey | passing | `TestConformanceServerIdentity_Parse` |  |
| `transport/nostr-client/server-identity.test.ts` | accepts an nprofile with relay hints | passing | `TestConformanceServerIdentity_Parse` |  |
| `transport/nostr-client/server-identity.test.ts` | accepts an nprofile without relay hints | passing | `TestConformanceServerIdentity_Parse` |  |
| `transport/nostr-client/server-identity.test.ts` | throws the stable transport-facing error for malformed input | passing | `TestConformanceServerIdentity_Parse` | The error does not repeat the input: exception 1 |
| `transport/nostr-client/server-identity.test.ts` | throws for unsupported nip19 identifiers (e.g. nsec) | passing | `TestConformanceServerIdentity_Parse` | The error does not repeat the input: exception 1 |
| `transport/nostr-client/server-identity.test.ts` | throws for empty input | passing | `TestConformanceServerIdentity_Parse` |  |
| `transport/nostr-client/server-identity.test.ts` | throws for hex input that is too short or too long | passing | `TestConformanceServerIdentity_Parse` |  |
| `transport/nostr-client/server-identity.test.ts` | throws for non-hex characters of the right length | passing | `TestConformanceServerIdentity_Parse` |  |
| `transport/nostr-client/server-metadata-store.test.ts` | starts with default | passing | `TestConformanceServerMetadata_Tags` |  |
| `transport/nostr-client/server-metadata-store.test.ts` | stores, replaces and retrieves the initialize event | skip |  | We keep the tags that we know, not the event: exception 6 |
| `transport/nostr-client/server-metadata-store.test.ts` | parses a valid initialize result from the event envelope | skip |  | The MCP client of the Go SDK reads the initialize result |
| `transport/nostr-client/server-metadata-store.test.ts` | returns undefined for %s without retaining a previous result | skip |  | The MCP client of the Go SDK reads the initialize result. The TypeScript test runs twice, with malformed JSON and with null |
| `transport/nostr-client/server-metadata-store.test.ts` | stores list envelopes independently and replaces only the selected list | later |  | CEP-8: price tags |
| `transport/nostr-client/server-metadata-store.test.ts` | oversized-transfer support stays enabled after false updates | passing | `TestConformanceServerMetadata_Tags` | Only the flag. The transfers are CEP-22 |
| `transport/nostr-client/server-metadata-store.test.ts` | open-stream support stays enabled after false updates | passing | `TestConformanceServerMetadata_Tags` | Only the flag. The streams are CEP-41 |
| `transport/nostr-client/server-metadata-store.test.ts` | stores and replaces the payment-interaction mode | later |  | M6, CEP-8: payment interaction |
| `transport/nostr-client/server-metadata-store.test.ts` | reads descriptive tags from the initialize event and uses the first match | passing | `TestConformanceServerMetadata_Tags` | With `ServerInfo` |
| `transport/nostr-client/server-metadata-store.test.ts` | encryption support requires one-element flag tags | passing | `TestConformanceServerMetadata_Tags` |  |
| `transport/nostr-client/server-metadata-store.test.ts` | clear restores all default values | skip |  | Every connection starts empty, so there is nothing to clear |
| `transport/nostr-client/server-metadata-store.test.ts` | clear is safe on an empty store | skip |  | Every connection starts empty, so there is nothing to clear |

## M2: server

File paths start in `src/`. The server cases of `transport/base-nostr-transport.test.ts` and `transport/nostr-transport-deduplication.test.ts` are in the M1 table.

Exceptions:

1. TypeScript keeps at most 10,000 open requests of all clients together, and forgets the oldest without an answer. We have no such limit: a request is open until it is answered or cancelled, or until its session closes.
2. TypeScript drops progress when its token belongs to no open request. We send it with only the `p` tag, because each client has its own session and we know who it is for.
3. We do not offer the options `isPubkeyAllowed`, `excludedCapabilities`, `isCapabilityExcluded`, `injectClientPubkey`, `injectRequestEventId`, `inboundMiddleware` and `matchesSubResource`. `ServerOptions.Allowed` is a fixed list, and it covers every message. A client that subscribed to a resource gets the updates of exactly that URI.
4. In TypeScript, the transport remembers who subscribed to a resource, because the clients share one MCP session. With us, each client has its own MCP session, so the MCP server knows it. `MCPServer` sends `notifications/resources/updated` only to subscribers. With `OnSession` and in the gateway, we pass on every update that the MCP server sends to this client. TypeScript drops those for a resource that the client did not subscribe to. MCP allows them: the URI can belong to a part of the resource that the client subscribed to.
5. When a client sends `initialize` again, its open requests still get their answers, as in TypeScript. If the server is full, they do not: the old session then makes room for the new one, so that no other client loses its session.

| TypeScript file | Case | Status | Go test | Notes |
| --- | --- | --- | --- | --- |
| `transport/nostr-server-transport.test.ts` | should publish a server announcement event when isPublicServer is true | passing | `TestConformanceServer_Announcement` |  |
| `transport/nostr-server-transport.test.ts` | should include server PMI and cap tags in announcement and tools list events when payments are configured | later |  | M6, CEP-8: price tags |
| `transport/nostr-server-transport.test.ts` | should publish relay list metadata by default for public servers | passing | `TestConformanceServer_Metadata` |  |
| `transport/nostr-server-transport.test.ts` | should publish relay list metadata by default for private servers | passing | `TestConformanceServer_Metadata` |  |
| `transport/nostr-server-transport.test.ts` | should publish profile metadata when configured even if server is not announced | passing | `TestConformanceServer_Metadata` |  |
| `transport/nostr-server-transport.test.ts` | should not publish relay list metadata when publishRelayList is false | passing | `TestConformanceServer_Metadata` |  |
| `transport/nostr-server-transport.test.ts` | should publish discoverability metadata to bootstrap relays without advertising them in kind 10002 | passing | `TestConformanceServer_Metadata` |  |
| `transport/nostr-server-transport.test.ts` | should allow connection for allowed public keys | passing | `TestConformanceServer_Allowed` |  |
| `transport/nostr-server-transport.test.ts` | should allow connection for disallowed public keys | skip |  | `excludedCapabilities` is an option we do not offer: exception 3 |
| `transport/nostr-server-transport.test.ts` | should return -32602 if client requests explicit_gating but server does not support it | later |  | M6, CEP-8: payment interaction |
| `transport/nostr-server-transport.test.ts` | should allow call excluded capabilities for disallowed public keys | skip |  | `excludedCapabilities` is an option we do not offer: exception 3 |
| `transport/nostr-server-transport.test.ts` | should include all server metadata tags in announcement events | passing | `TestConformanceServer_Announcement` |  |
| `transport/nostr-server-transport.test.ts` | should include only name tag when serverInfo is minimal and encryption disabled | passing | `TestConformanceServer_Announcement` |  |
| `transport/nostr-server-transport.test.ts` | should store server initialize event after receiving it | later |  | CEP-35: reading the server's common tags |
| `transport/nostr-server-transport.test.ts` | should inject client public key into _meta field when injectClientPubkey is enabled | skip |  | `injectClientPubkey` is an option we do not offer: a tool reads the client's key from `req.Session.ID()` |
| `transport/nostr-server-transport.test.ts` | should preserve existing _meta when injecting client public key | skip |  | `injectClientPubkey` is an option we do not offer: a tool reads the client's key from `req.Session.ID()` |
| `transport/nostr-server-transport.test.ts` | should handle messages without params | skip |  | `injectClientPubkey` is an option we do not offer: a tool reads the client's key from `req.Session.ID()` |
| `transport/nostr-server-transport.test.ts` | should inject request event id into _meta field | skip |  | `injectRequestEventId` is an option we do not offer: exception 3 |
| `transport/nostr-server-transport.test.ts` | should preserve existing _meta when injecting request event id | skip |  | `injectRequestEventId` is an option we do not offer: exception 3 |
| `transport/nostr-server-transport.test.ts` | should expose inbound request event by requestEventId during inbound processing and clean it up after response when injection is enabled | skip |  | `injectRequestEventId` is an option we do not offer: exception 3 |
| `transport/nostr-server-transport.test.ts` | should expose inbound request event to tool handler via _meta.requestEventId when injectRequestEventId is enabled | skip |  | `injectRequestEventId` is an option we do not offer: exception 3 |
| `transport/nostr-server-transport.test.ts` | should not inject request event id when request event injection is disabled | passing | `TestConformanceServer_NothingInjected` |  |
| `transport/nostr-server-transport.test.ts` | should clean up dropped inbound request routes immediately when middleware does not forward | skip |  | `inboundMiddleware` is an option we do not offer: exception 3 |
| `transport/nostr-server-transport.test.ts` | should include common tags in initialize response | passing | `TestConformanceServer_CommonTags` |  |
| `transport/nostr-server-transport.test.ts` | should include support_encryption_ephemeral tag in initialize response when giftWrapMode is EPHEMERAL | passing | `TestConformanceServer_CommonTags` |  |
| `transport/nostr-server-transport.test.ts` | should delete announcements per-kind without cross-kind accumulation | passing | `TestConformanceAnnouncement_Delete` | In package `discovery` |
| `transport/nostr-server-transport.test.ts` | should send correlated notifications (with e tag) via sendNotification() | passing | `TestConformanceServer_CorrelatedNotification` | With progress. Payment notifications: M6 |
| `transport/nostr-server-transport.test.ts` | removes the client session after an open-stream probe timeout abort | later |  | CEP-41: open streams |
| `transport/nostr-server-transport.test.ts` | flushes pending open-stream responses after probe-timeout session eviction | later |  | CEP-41: open streams |
| `transport/nostr-server-transport.test.ts` | flushes pending open-stream responses after abort frame publication completes | later |  | CEP-41: open streams |
| `transport/nostr-server-transport.test.ts` | withCommonToolSchemas injects schema hashes into direct and announced tools/list payloads | later |  | CEP-15: common tool schemas |
| `transport/nostr-server-transport.test.ts` | withCommonToolSchemas includes configured CEP-15 category tags on announced tools/list events | later |  | CEP-15: common tool schemas |
| `transport/nostr-server-transport.auth.test.ts` | should reject method calls from disallowed public keys | passing | `TestConformanceServer_Allowed` |  |
| `transport/nostr-server-transport.auth.test.ts` | should receive error from public server if unauthorized | passing | `TestConformanceServer_Allowed` |  |
| `transport/nostr-server-transport.auth.test.ts` | should create session for authorized client on first message | passing | `TestConformanceServer_Allowed` |  |
| `transport/nostr-server-transport.auth.test.ts` | should require both static and dynamic pubkey authorization when both are configured | skip |  | `isPubkeyAllowed` is an option we do not offer: exception 3 |
| `transport/nostr-server-transport.auth.test.ts` | should allow a client when dynamic pubkey authorization approves it without a static allowlist | skip |  | `isPubkeyAllowed` is an option we do not offer: exception 3 |
| `transport/nostr-server-transport.auth.test.ts` | should allow capability exclusion when dynamic exclusion callback matches | skip |  | `isCapabilityExcluded` is an option we do not offer: exception 3 |
| `transport/nostr-server-transport.dedup-response.test.ts` | publishes at most once when send() is called concurrently with the same response id | passing | `TestConformanceResponses_SentOnce` |  |
| `transport/nostr-server-transport.dedup-response.test.ts` | re-registers the route when response publish fails so a retry can succeed | passing | `TestConformanceResponses_RetryAfterFailure` |  |
| `transport/nostr-server-transport.dedup-response.test.ts` | processes a decrypted inner request only once even if delivered in multiple gift-wrap envelopes | passing | `TestConformanceDeduplication_GiftWraps` |  |
| `transport/nostr-server-transport.dedup-response.test.ts` | processes an unencrypted request only once when several relays deliver it | passing | `TestConformanceDeduplication_Server` |  |
| `transport/nostr-server-transport.dedup-response.test.ts` | does not let a bad-signature copy suppress the genuine unencrypted request | passing | `TestConformanceDeduplication_Server` |  |
| `transport/nostr-server-transport.dedup-response.test.ts` | still processes distinct unencrypted requests with identical payloads | passing | `TestConformanceDeduplication_Server` |  |
| `transport/nostr-server-transport.dedup-response.test.ts` | accepts ephemeral gift wrap envelopes (21059) when encryption is required | passing | `TestConformanceInnerEvent_Signature` |  |
| `transport/nostr-server-transport.dedup-response.test.ts` | sends common discovery tags only on the first oversized response frame | later |  | CEP-22: oversized payloads |
| `transport/nostr-server-transport.dedup-response.test.ts` | proactively switches to oversized transfer based on final published event size | later |  | CEP-22: oversized payloads |
| `transport/nostr-transport-reconnection.test.ts` | should handle relay restart and continue processing requests | passing | `TestConformanceReconnection_RelayOutage` | In `relay`, which has the fake relay |
| `transport/nostr-transport-reconnection.test.ts` | should handle multiple relay restarts | passing | `TestConformanceReconnection_RelayOutage` | In `relay`, which has the fake relay |
| `transport/nostr-transport-reconnection.test.ts` | should handle relay being offline for extended period (10 seconds) | passing | `TestConformanceReconnection_RelayOutage` | In `relay`, which has the fake relay |
| `transport/nostr-transport-reconnection.test.ts` | should handle one relay dropping in multi-relay setup | passing | `TestConformanceReconnection_RelayOutage` | In `relay`, which has the fake relay |
| `transport/nostr-server/session-store.test.ts` | should create and retrieve sessions | passing | `TestConformanceSessions_Lifecycle` |  |
| `transport/nostr-server/session-store.test.ts` | should mark sessions as initialized | passing | `TestConformanceSessions_Lifecycle` |  |
| `transport/nostr-server/session-store.test.ts` | should remove sessions | passing | `TestConformanceSessions_Lifecycle` | When it was idle for too long |
| `transport/nostr-server/session-store.test.ts` | should clear all sessions | passing | `TestConformanceServerCorrelation_ClosedSession` | When the server stops |
| `transport/nostr-server/session-store.test.ts` | should iterate over all sessions | passing | `TestConformanceSessions_NotifiesEveryClient` | What TypeScript uses it for |
| `transport/nostr-server/correlation-store.test.ts` | registers a route with all fields | passing | `TestConformanceServerCorrelation_Routes` |  |
| `transport/nostr-server/correlation-store.test.ts` | registers a route without progress token | passing | `TestConformanceServerCorrelation_Routes` |  |
| `transport/nostr-server/correlation-store.test.ts` | registers a route with numeric request id | skip |  | Rewriting ids: each client has its own MCP session, so its ids stay as they are |
| `transport/nostr-server/correlation-store.test.ts` | updates client index when registering routes | skip |  | Reads the private store; `TestConformanceServerCorrelation_Routes` and `_ClosedSession` cover what it decides |
| `transport/nostr-server/correlation-store.test.ts` | registers progress token mapping | passing | `TestConformanceServerCorrelation_Routes` |  |
| `transport/nostr-server/correlation-store.test.ts` | scopes identical progress tokens by client pubkey | passing | `TestConformanceServerCorrelation_Routes` |  |
| `transport/nostr-server/correlation-store.test.ts` | registers the inbound request event when provided | skip |  | Keeps the request event for `injectRequestEventId`, an option we do not offer: exception 3 |
| `transport/nostr-server/correlation-store.test.ts` | getEventRoute: returns undefined for unknown event id | passing | `TestConformanceServerCorrelation_AnswersOnce` |  |
| `transport/nostr-server/correlation-store.test.ts` | updates LRU order on access | skip |  | A limit on open requests that we do not have: exception 1 |
| `transport/nostr-server/correlation-store.test.ts` | returns and removes the route atomically | passing | `TestConformanceServerCorrelation_AnswersOnce` |  |
| `transport/nostr-server/correlation-store.test.ts` | returns undefined for unknown token | passing | `TestConformanceServerCorrelation_AnswersOnce` | We send it without an e tag: exception 2 |
| `transport/nostr-server/correlation-store.test.ts` | returns correct event id for token | passing | `TestConformanceServerCorrelation_Routes` |  |
| `transport/nostr-server/correlation-store.test.ts` | getRequestEvent: returns undefined for unknown event id | skip |  | Keeps the request event for `injectRequestEventId`, an option we do not offer: exception 3 |
| `transport/nostr-server/correlation-store.test.ts` | returns the stored request event for a known event id | skip |  | Keeps the request event for `injectRequestEventId`, an option we do not offer: exception 3 |
| `transport/nostr-server/correlation-store.test.ts` | returns undefined after the route is removed | skip |  | Keeps the request event for `injectRequestEventId`, an option we do not offer: exception 3 |
| `transport/nostr-server/correlation-store.test.ts` | removes all routes for a client | passing | `TestConformanceServerCorrelation_ClosedSession` | When the session is evicted |
| `transport/nostr-server/correlation-store.test.ts` | returns 0 for unknown client | skip |  | Return value of a private method |
| `transport/nostr-server/correlation-store.test.ts` | cleans up progress tokens for all removed routes | passing | `TestConformanceServerCorrelation_ClosedSession` | When the session is evicted |
| `transport/nostr-server/correlation-store.test.ts` | removes client from index after cleanup | skip |  | Reads the private store; `TestConformanceServerCorrelation_Routes` and `_ClosedSession` cover what it decides |
| `transport/nostr-server/correlation-store.test.ts` | returns true for existing route | skip |  | Reads the private store; `TestConformanceServerCorrelation_Routes` and `_ClosedSession` cover what it decides |
| `transport/nostr-server/correlation-store.test.ts` | returns false for unknown route | skip |  | Reads the private store; `TestConformanceServerCorrelation_Routes` and `_ClosedSession` cover what it decides |
| `transport/nostr-server/correlation-store.test.ts` | returns true for existing token | skip |  | Reads the private store; `TestConformanceServerCorrelation_Routes` and `_ClosedSession` cover what it decides |
| `transport/nostr-server/correlation-store.test.ts` | returns false for unknown token | skip |  | Reads the private store; `TestConformanceServerCorrelation_Routes` and `_ClosedSession` cover what it decides |
| `transport/nostr-server/correlation-store.test.ts` | returns true when client has routes | skip |  | Reads the private store; `TestConformanceServerCorrelation_Routes` and `_ClosedSession` cover what it decides |
| `transport/nostr-server/correlation-store.test.ts` | returns false when client has no routes | skip |  | Reads the private store; `TestConformanceServerCorrelation_Routes` and `_ClosedSession` cover what it decides |
| `transport/nostr-server/correlation-store.test.ts` | returns false after all client routes removed | skip |  | Reads the private store; `TestConformanceServerCorrelation_Routes` and `_ClosedSession` cover what it decides |
| `transport/nostr-server/correlation-store.test.ts` | eventRouteCount: returns 0 for empty store | skip |  | Reads the private store; `TestConformanceServerCorrelation_Routes` and `_ClosedSession` cover what it decides |
| `transport/nostr-server/correlation-store.test.ts` | returns correct count after registrations | skip |  | Reads the private store; `TestConformanceServerCorrelation_Routes` and `_ClosedSession` cover what it decides |
| `transport/nostr-server/correlation-store.test.ts` | returns correct count after removals | skip |  | Reads the private store; `TestConformanceServerCorrelation_Routes` and `_ClosedSession` cover what it decides |
| `transport/nostr-server/correlation-store.test.ts` | progressTokenCount: returns 0 for empty store | skip |  | Reads the private store; `TestConformanceServerCorrelation_Routes` and `_ClosedSession` cover what it decides |
| `transport/nostr-server/correlation-store.test.ts` | returns correct count after registrations with tokens | skip |  | Reads the private store; `TestConformanceServerCorrelation_Routes` and `_ClosedSession` cover what it decides |
| `transport/nostr-server/correlation-store.test.ts` | returns correct count after route removals | skip |  | Reads the private store; `TestConformanceServerCorrelation_Routes` and `_ClosedSession` cover what it decides |
| `transport/nostr-server/correlation-store.test.ts` | evicts oldest route when capacity reached | skip |  | A limit on open requests that we do not have: exception 1 |
| `transport/nostr-server/correlation-store.test.ts` | cleans up progress tokens on eviction | skip |  | A limit on open requests that we do not have: exception 1 |
| `transport/nostr-server/correlation-store.test.ts` | cleans up client index on eviction | skip |  | A limit on open requests that we do not have: exception 1 |
| `transport/nostr-server/correlation-store.test.ts` | removes all routes | passing | `TestConformanceServerCorrelation_ClosedSession` | When the server stops |
| `transport/nostr-server/correlation-store.test.ts` | removes all progress tokens | passing | `TestConformanceServerCorrelation_ClosedSession` | When the server stops |
| `transport/nostr-server/correlation-store.test.ts` | cleans up client index | skip |  | Reads the private store; `TestConformanceServerCorrelation_Routes` and `_ClosedSession` cover what it decides |
| `transport/nostr-server/correlation-store.test.ts` | handles multiple clients with multiple routes | passing | `TestConformanceServerCorrelation_Routes` |  |
| `transport/nostr-server/correlation-store.test.ts` | handles route replacement with same progress token | passing | `TestConformanceServerCorrelation_RepeatedToken` |  |
| `transport/nostr-server/correlation-store.test.ts` | maintains consistency through mixed operations | passing | `TestConformanceServerCorrelation_Routes` |  |
| `transport/nostr-server/correlation-store.test.ts` | captures and consumes a snapshot with a copy of route and session | later |  | M6, CEP-8: responses to paid requests |
| `transport/nostr-server/correlation-store.test.ts` | is a no-op when no route exists at capture time | later |  | M6, CEP-8: responses to paid requests |
| `transport/nostr-server/correlation-store.test.ts` | returns undefined for an expired snapshot | later |  | M6, CEP-8: responses to paid requests |
| `transport/nostr-server/correlation-store.test.ts` | snapshot survives removeRoutesForClient (session eviction path) | later |  | M6, CEP-8: responses to paid requests |
| `transport/nostr-server/correlation-store.test.ts` | snapshot survives popEventRoute from cleanup paths; the router drops it via dropRouteSnapshot | later |  | M6, CEP-8: responses to paid requests |
| `transport/capability-negotiator.test.ts` | should not consume payment_interaction tag during measurement calls | later |  | M6, CEP-8: payment interaction |
| `transport/capability-negotiator.test.ts` | getRequestedPaymentInteraction reflects the negotiated mode | later |  | M6, CEP-8: payment interaction |
| `transport/capability-negotiator.test.ts` | emits payment_interaction=transparent so a downgrade intent is distinguishable from no preference | later |  | M6, CEP-8: payment interaction |
| `transport/capability-negotiator.test.ts` | setPaymentInteraction to a different mode re-emits the tag (mid-session upsert) | later |  | M6, CEP-8: payment interaction |
| `transport/capability-negotiator.test.ts` | returns undefined for unencrypted replies regardless of policy | passing | `TestConformanceEncryption_MirrorsWrapKind` | The reply is in plaintext too |
| `transport/capability-negotiator.test.ts` | pins the wrap kind under EPHEMERAL and PERSISTENT policies | passing | `TestConformanceEncryption_MirrorsWrapKind` |  |
| `transport/capability-negotiator.test.ts` | mirrors the request wrap kind under OPTIONAL policy | passing | `TestConformanceEncryption_MirrorsWrapKind` | A gift wrap without a known kind does not exist here |
| `core/utils/lru-cache.test.ts` | starts empty, retrieves inserted values and missing keys | passing | `TestConformanceSessions_Eviction` | For the sessions, which TypeScript keeps in this cache |
| `core/utils/lru-cache.test.ts` | preserves entries at capacity and evicts the oldest when exceeded | passing | `TestConformanceSessions_Eviction` |  |
| `core/utils/lru-cache.test.ts` | get makes an entry most recently used before eviction | passing | `TestConformanceSessions_Eviction` | A message counts as use |
| `core/utils/lru-cache.test.ts` | updating a key replaces its value without growing or evicting | passing | `TestConformanceSessions_Eviction` | A client that sends `initialize` again. During a request: exception 5 |
| `core/utils/lru-cache.test.ts` | updating a key makes it most recently used before eviction | passing | `TestConformanceSessions_Eviction` | A client that sends `initialize` again |
| `core/utils/lru-cache.test.ts` | onEvict receives the evicted key and its current value once | passing | `TestConformanceServerCorrelation_ClosedSession` | The MCP session of the evicted client ends |
| `core/utils/lru-cache.test.ts` | has checks membership without changing recency | skip |  | We have no such method |
| `core/utils/lru-cache.test.ts` | stores and retrieves an empty-string key | skip |  | The keys are public keys, which are never empty |
| `core/utils/lru-cache.test.ts` | evicts an empty-string key when it is the oldest entry | skip |  | The keys are public keys, which are never empty |
| `core/utils/lru-cache.test.ts` | delete reports removal and updates size without calling onEvict | passing | `TestConformanceSessions_Eviction` | A session that the MCP side closed leaves its place to another |
| `core/utils/lru-cache.test.ts` | clear empties the cache without calling onEvict and allows reuse | skip |  | A server that stopped cannot run again |
| `core/utils/lru-cache.test.ts` | entries iterates from least to most recently used without reordering | passing | `TestConformanceSessions_Eviction` | The order in which sessions are evicted |
| `transport/nostr-server/inbound-coordinator.test.ts` | records a subscription when subscribe is forwarded and removes it when unsubscribe is forwarded | passing | `TestConformanceSubscriptions_Routing` |  |
| `transport/nostr-server/inbound-coordinator.test.ts` | does not record a subscription when a middleware drops the request | skip |  | `inboundMiddleware` is an option we do not offer: exception 3 |
| `transport/nostr-server/inbound-coordinator.test.ts` | keeps an existing subscription when a dropped unsubscribe never reaches the server | skip |  | `inboundMiddleware` is an option we do not offer: exception 3 |
| `transport/nostr-server/inbound-coordinator.test.ts` | clears a client's subscriptions when authorization rejects it | skip |  | Who is allowed never changes, because `isPubkeyAllowed` is an option we do not offer: exception 3 |
| `transport/nostr-server/inbound-coordinator.test.ts` | rejects unknown payment_interaction on a request with -32602 and keeps explicit_gating | later |  | M6, CEP-8: payment interaction |
| `transport/nostr-server/inbound-coordinator.test.ts` | ignores unknown payment_interaction on a notification without changing the session | later |  | M6, CEP-8: payment interaction |
| `transport/nostr-server/inbound-coordinator.test.ts` | keeps negotiated mode after rejecting an unknown value | later |  | M6, CEP-8: payment interaction |
| `transport/nostr-server/inbound-coordinator.test.ts` | keeps negotiated mode when initialize carries an unknown payment_interaction | later |  | M6, CEP-8: payment interaction |
| `transport/nostr-server/inbound-coordinator.test.ts` | still renegotiates on initialize without a payment_interaction tag | later |  | M6, CEP-8: payment interaction |
| `transport/nostr-server/outbound-notification-broadcaster.test.ts` | routes resource updates only to subscribers | passing | `TestConformanceSubscriptions_Routing` | With `MCPServer`. With `OnSession` and in the gateway: exception 4 |
| `transport/nostr-server/outbound-notification-broadcaster.test.ts` | does not broadcast resource updates for an unknown URI | passing | `TestConformanceSubscriptions_Routing` | With `MCPServer`: exception 4 |
| `transport/nostr-server/outbound-notification-broadcaster.test.ts` | routes a resource update to every subscriber, and only those subscribers | passing | `TestConformanceSubscriptions_Routing` | With `MCPServer`: exception 4 |
| `transport/nostr-server/outbound-notification-broadcaster.test.ts` | sends one update when a client matches both parent and exact subscriptions | skip |  | `matchesSubResource` is an option we do not offer: exception 3 |
| `transport/nostr-server/outbound-notification-broadcaster.test.ts` | does not fall back to generic broadcast when a resource URI is missing | passing | `TestConformanceSubscriptions_Routing` | With `MCPServer`: exception 4 |
| `transport/nostr-server/outbound-notification-broadcaster.test.ts` | continues to broadcast unrelated notifications to initialized sessions | passing | `TestConformanceSessions_NotifiesEveryClient` |  |
| `transport/nostr-server/outbound-response-router.test.ts` | mirrors the wrap kind recorded for the request event | passing | `TestConformanceEncryption_MirrorsWrapKind` |  |
| `transport/nostr-server/outbound-response-router.test.ts` | sends without a wrap-kind hint when no route is recorded | skip |  | We send no response without its request |
| `transport/nostr-server/outbound-response-router.test.ts` | restores the client request id the coordinator rewrote to the event id | passing | `TestConformanceResponses_RestoresID` | We rewrite an id only if the client has another open request with it |
| `transport/nostr-server/outbound-response-router.test.ts` | keeps the response id as-is when no route is recorded | skip |  | We send no response without its request |
| `transport/nostr-server/outbound-response-router.test.ts` | does not send when the client has no active session | passing | `TestConformanceServerCorrelation_ClosedSession` |  |
| `transport/nostr-server/outbound-response-router.test.ts` | re-registers the route with its request event when the send fails | passing | `TestConformanceEncryption_RetryKeepsWrapKind` | The retry has the same e tag and gift wrap kind |
| `transport/nostr-server/outbound-response-router.test.ts` | delivers from the snapshot when the live route was popped by duplicate-delivery cleanup | later |  | M6, CEP-8: responses to paid requests |
| `transport/nostr-server/outbound-response-router.test.ts` | delivers from the snapshot session when the paying client was evicted | later |  | M6, CEP-8: responses to paid requests |
| `transport/nostr-server/outbound-response-router.test.ts` | restores the snapshot when snapshot delivery fails, so a retry still delivers after eviction | later |  | M6, CEP-8: responses to paid requests |
| `transport/nostr-server/outbound-response-router.test.ts` | still errors when neither route nor snapshot exists | passing | `TestConformanceServerCorrelation_AnswersOnce` |  |
| `transport/nostr-server/subscription-store.test.ts` | tracks subscriptions idempotently | passing | `TestConformanceSubscriptions_Routing` |  |
| `transport/nostr-server/subscription-store.test.ts` | removes subscriptions idempotently | passing | `TestConformanceSubscriptions_Routing` |  |
| `transport/nostr-server/subscription-store.test.ts` | keeps unrelated subscriptions when one relationship is removed | passing | `TestConformanceSubscriptions_Routing` |  |
| `transport/nostr-server/subscription-store.test.ts` | removes every subscription for an evicted client | passing | `TestConformanceSubscriptions_ClosedSession` |  |
| `transport/nostr-server/subscription-store.test.ts` | clears every subscription | passing | `TestConformanceSubscriptions_ClosedSession` | When the server stops |
| `transport/nostr-server/subscription-store.test.ts` | does not expose its mutable subscriber index | skip |  | The MCP SDK keeps the subscriptions |
| `transport/nostr-server/subscription-store.test.ts` | matches only exact URIs when no sub-resource matcher is provided | passing | `TestConformanceSubscriptions_Routing` |  |
| `transport/nostr-server/subscription-store.test.ts` | uses server-defined sub-resource matching and sends once per client | skip |  | `matchesSubResource` is an option we do not offer: exception 3 |
| `transport/nostr-server-transport.drop-cleanup.test.ts` | releases the route and writer reservation when middleware drops a request | skip |  | `inboundMiddleware` is an option we do not offer: exception 3 |
| `transport/nostr-server-transport.drop-cleanup.test.ts` | releases the route and writer reservation when the middleware chain throws | skip |  | `inboundMiddleware` is an option we do not offer: exception 3 |
| `transport/nostr-server-transport.drop-cleanup.test.ts` | keeps reaping via the normal response path when the request is forwarded | later |  | CEP-41: open streams |
| `transport/nostr-server-transport.drop-cleanup.test.ts` | lifts the probe-eviction blacklist once the client re-establishes a session | later |  | CEP-41: open streams |
| `transport/nostr-server-transport.resource-updates.test.ts` | routes resources/updated only to clients subscribed to that resource | passing | `TestConformanceServer_ResourceUpdates` | With `MCPServer`: exception 4. Without the sub-resource: exception 3 |

## M3: encryption

File paths start in `src/`. The encryption cases of `transport/nostr-transport-deduplication.test.ts` are in the M1 table. Those of `transport/nostr-server-transport.test.ts`, `transport/nostr-server-transport.dedup-response.test.ts`, `transport/nostr-server/outbound-response-router.test.ts` and `transport/capability-negotiator.test.ts` are in the M2 table.

Exceptions:

1. The gift-wrap mode only decides which kind we send. TypeScript also ignores wraps of the other kind. We accept both, as CEP-19 advises, so a client in optional mode, which starts with kind 1059, can reach a server in ephemeral mode.
2. The TypeScript client reads plaintext when its mode is required, and gift wraps when it is disabled. Ours ignores them, as both servers do.
3. We drop a gift wrap when the message inside is not kind 25910, or has `p` tags that all name someone else. TypeScript checks neither, so whoever receives a message can wrap it again for another server, which then takes it as sent to itself.

| TypeScript file | Case | Status | Go test | Notes |
| --- | --- | --- | --- | --- |
| `transport/nostr-transport-encryption.test.ts` | should connect successfully with OPTIONAL encryption on both ends | passing | `TestConformanceEncryption_Modes` |  |
| `transport/nostr-transport-encryption.test.ts` | should connect with REQUIRED (client) and OPTIONAL (server) | passing | `TestConformanceEncryption_Modes` |  |
| `transport/nostr-transport-encryption.test.ts` | should connect with OPTIONAL (client) and REQUIRED (server) | passing | `TestConformanceEncryption_Modes` |  |
| `transport/nostr-transport-encryption.test.ts` | should connect with REQUIRED on both ends | passing | `TestConformanceEncryption_Modes` |  |
| `transport/nostr-transport-encryption.test.ts` | should fail to connect if client requires encryption and server disables it | passing | `TestConformanceEncryption_Modes` |  |
| `transport/nostr-transport-encryption.test.ts` | should connect successfully if both client and server have encryption disabled | passing | `TestConformanceEncryption_Modes` |  |
| `transport/nostr-transport-encryption.test.ts` | should fail to connect if client encryption is disabled and server requires it | passing | `TestConformanceEncryption_Modes` |  |
| `transport/nostr-transport-encryption.test.ts` | should mirror the format of the request in EncryptionMode.OPTIONAL: client encryption is disabled | passing | `TestConformanceEncryption_Modes` |  |
| `transport/nostr-transport-encryption.test.ts` | should mirror the format of the request in EncryptionMode.OPTIONAL: client encryption is required | passing | `TestConformanceEncryption_Modes` |  |
| `transport/nostr-transport-encryption.test.ts` | client optional should use kind 21059 when server advertises support_encryption_ephemeral | passing | `TestConformanceEncryption_WrapKinds` | As in the TypeScript test, both are in ephemeral mode |
| `transport/nostr-transport-encryption.test.ts` | stateless client optional should switch to kind 21059 after first server response advertises support_encryption_ephemeral | passing | `TestConformanceEncryption_WrapKinds` | Requests without a handshake. Emulating the handshake is part of stateless mode |
| `transport/nostr-transport-encryption.test.ts` | server optional should switch first response to kind 21059 when client first request advertises support_encryption_ephemeral | passing | `TestConformanceEncryption_WrapKinds` | Requests without a handshake |
| `transport/nostr-server-transport.inner-event-verification.test.ts` | rejects a decrypted inner event with an invalid signature | passing | `TestConformanceInnerEvent_Signature` |  |
| `transport/nostr-server-transport.inner-event-verification.test.ts` | accepts a decrypted inner event with a valid signature | passing | `TestConformanceInnerEvent_Signature` |  |
| `transport/wrap-kind-mirror.e2e.test.ts` | every server outbound form mirrors the ephemeral request wrap | passing | `TestConformanceEncryption_NothingStored` | The answer, progress, a notification for every client and a refusal |

## M4: discovery

File paths start in `src/`. The cases about announcements, relay lists and profiles in `transport/nostr-server-transport.test.ts` are in the M2 table. Those about choosing relays and stateless mode in `transport/nostr-client-transport.test.ts` are in the M1 table.

Exceptions:

1. TypeScript also sends announcements, relay lists and profiles to six public bootstrap relays that are built in, unless it gets other ones or all relays of the server are local. We only use the bootstrap relays that the program names. They also get the deletion of the announcements, which TypeScript sends only to the server's own relays.
2. When there is nothing to publish or it fails, TypeScript carries on, and at most logs that. `PublishRelayList` and `PublishProfile` return an error. `transport.Server` logs it and carries on.
3. `Announcer.ExtraTags` go on every announcement. In TypeScript only price tags do, and other extra tags go on kind 11316 alone.

| TypeScript file | Case | Status | Go test | Notes |
| --- | --- | --- | --- | --- |
| `transport/nostr-server/announcement-manager.test.ts` | does not append default bootstrap relays for local operational relays | passing | `TestConformanceRelayList_Relays` | We never have default bootstrap relays: exception 1 |
| `transport/nostr-server/announcement-manager.test.ts` | keeps explicit bootstrap relays even for local operational relays | passing | `TestConformanceRelayList_Relays` |  |
| `transport/nostr-server/announcement-manager.test.ts` | falls back to onPublishEvent for non-websocket relay targets | skip |  | TypeScript-internal: which of its two callbacks publishes the event |
| `transport/nostr-server/announcement-manager.test.ts` | skips publication when option is false | passing | `TestConformanceServer_Metadata` | `ServerOptions.NoRelayList` |
| `transport/nostr-server/announcement-manager.test.ts` | skips gracefully when announcement event has no relays configured | passing | `TestConformanceRelayList_Relays` | An error, and nothing is published: exception 2 |
| `transport/nostr-server/announcement-manager.test.ts` | produces a valid kind:0 event | passing | `TestConformanceProfile_Content` |  |
| `transport/nostr-server/announcement-manager.test.ts` | skips publication when profileMetadata is not configured | passing | `TestConformanceProfile_Content` | An error, and nothing is published: exception 2 |
| `transport/nostr-server/announcement-manager.test.ts` | preserves all optional and custom fields through JSON serialization | passing | `TestConformanceProfile_Content` | The `extra` fields of `PublishProfile` |
| `transport/nostr-server/announcement-manager.test.ts` | logs publication errors and does not throw | passing | `TestConformanceProfile_SignFailure` | Returned instead of logged: exception 2 |
| `transport/nostr-server/announcement-manager.test.ts` | dispatches initialize request and subsequently publishes announcement events | passing | `TestConformanceAnnouncement_Content` |  |
| `transport/nostr-server/announcement-manager.test.ts` | publishes SERVER_ANNOUNCEMENT_KIND with correct tags for initialize result | passing | `TestConformanceAnnouncement_ServerAnswers` |  |
| `transport/nostr-server/announcement-manager.test.ts` | maps ListToolsResultSchema correctly to TOOLS_LIST_KIND | passing | `TestConformanceAnnouncement_ServerAnswers` |  |
| `transport/nostr-server/announcement-manager.test.ts` | empty tools list is mapped and published successfully | passing | `TestConformanceAnnouncement_Content` |  |
| `transport/nostr-server/announcement-manager.test.ts` | includes support_encryption_ephemeral tag when GiftWrapMode is EPHEMERAL | passing | `TestConformanceAnnouncement_Tags` |  |
| `transport/nostr-server/announcement-manager.test.ts` | excludes support_encryption_ephemeral tag when GiftWrapMode is PERSISTENT | passing | `TestConformanceAnnouncement_Tags` |  |
| `transport/nostr-server/announcement-manager.test.ts` | custom tags appear in announcement events | passing | `TestConformanceAnnouncement_Tags` | `Announcer.ExtraTags`: exception 3 |
| `transport/nostr-server/announcement-manager.test.ts` | CEP-8 pricing tag attachment (setPricingTags) | passing | `TestConformanceAnnouncement_Tags` | `Announcer.ExtraTags`: exception 3 |
| `transport/nostr-client/stateless-mode-handler.test.ts` | returns response with correct request id | passing | `TestConformanceStateless_Handshake` |  |
| `transport/nostr-client/stateless-mode-handler.test.ts` | returns true for initialize request | passing | `TestConformanceStateless_Handshake` |  |
| `transport/nostr-client/stateless-mode-handler.test.ts` | returns true for notifications/initialized | passing | `TestConformanceStateless_Handshake` |  |
| `transport/nostr-client/stateless-mode-handler.test.ts` | returns false for other methods | passing | `TestConformanceStateless_Handshake` |  |
| `transport/server-transport-common-schemas.test.ts` | injects schema hashes into opted-in tools and preserves existing metadata | later |  | CEP-15: common tool schemas, not in scope |
| `transport/server-transport-common-schemas.test.ts` | returns the original result when opted-in tools already carry the matching schema hash | later |  | CEP-15: common tool schemas, not in scope |
| `transport/server-transport-common-schemas.test.ts` | returns the original result when no configured tools match | later |  | CEP-15: common tool schemas, not in scope |
| `transport/server-transport-common-schemas.test.ts` | creates NIP-73 i/k tags for opted-in common-schema tools only | later |  | CEP-15: common tool schemas, not in scope |
| `transport/server-transport-common-schemas.test.ts` | reuses existing schemaHash metadata when producing announcement tags | later |  | CEP-15: common tool schemas, not in scope |
| `transport/server-transport-common-schemas.test.ts` | appends deduplicated category tags after the common-schema tags | later |  | CEP-15: common tool schemas, not in scope |
| `transport/server-transport-common-schemas.test.ts` | does not emit category tags when no opted-in common-schema tools are present | later |  | CEP-15: common tool schemas, not in scope |
| `transport/server-transport-common-schemas.test.ts` | returns no tags when no common-schema tools are present | later |  | CEP-15: common tool schemas, not in scope |
| `core/utils/common-schema.test.ts` | recursively removes title and description fields | later |  | CEP-15: common tool schemas, not in scope |
| `core/utils/common-schema.test.ts` | recursively removes all documentation and vendor-extension fields | later |  | CEP-15: common tool schemas, not in scope |
| `core/utils/common-schema.test.ts` | throws an error if an external $ref is encountered | later |  | CEP-15: common tool schemas, not in scope |
| `core/utils/common-schema.test.ts` | preserves local $ref pointers | later |  | CEP-15: common tool schemas, not in scope |
| `core/utils/common-schema.test.ts` | produces the same hash when only documentation text changes | later |  | CEP-15: common tool schemas, not in scope |
| `core/utils/common-schema.test.ts` | changes when schema structure changes | later |  | CEP-15: common tool schemas, not in scope |
| `core/utils/common-schema.test.ts` | changes when outputSchema presence changes | later |  | CEP-15: common tool schemas, not in scope |
| `core/utils/common-schema.test.ts` | changes when tool name changes | later |  | CEP-15: common tool schemas, not in scope |

## M5: gateway, proxy, CLI and v0.1.0

File paths start in `src/`. The payment cases of the gateway and the proxy are in files of their own, which belong to M6.

Exceptions:

1. In TypeScript, all clients share one MCP server, unless the program passes `createMcpClientTransport`. Our `Gateway` always gives each client a process of its own. At most 50 of them run at the same time (`core.GatewayMaxSessions`), where TypeScript allows 1,000.
2. An announced `Gateway` starts one more process to see what the MCP server offers, and stops it when it has the answers. In TypeScript, a gateway with one transport for each client only announces something if the program passes `announcementMcpTransport`. That one runs until the gateway stops, also when the server is not announced.
3. TypeScript asks the MCP server for all four lists and announces the ones that it gets. We only ask for the lists that the server declares in its capabilities, as MCP expects of a client.

| TypeScript file | Case | Status | Go test | Notes |
| --- | --- | --- | --- | --- |
| `gateway/gateway.test.ts` | should connect to gateway and initialize | passing | `TestConformanceGateway_Session` | `Gateway.Run` blocks, so there is no `isActive` |
| `gateway/gateway.test.ts` | should list tools through gateway | passing | `TestConformanceGateway_Session` |  |
| `gateway/gateway-per-client.test.ts` | should create a distinct MCP transport per client pubkey | passing | `TestConformanceGateway_ProcessPerClient` |  |
| `gateway/gateway-per-client.test.ts` | should close per-client MCP transport when Nostr session is evicted | passing | `TestConformanceGateway_Eviction` |  |
| `gateway/gateway-per-client.test.ts` | should recreate transport on client re-initialization | passing | `TestConformanceGateway_Reconnect` | Without the wait of one second, thanks to the nonce: exception 8 of M1 |
| `gateway/gateway-concurrency.test.ts` | should handle concurrent client connections | passing | `TestConformanceGateway_ConcurrentClients` | Each client has its own process: exception 1 |
| `gateway/gateway-concurrency.test.ts` | should handle concurrent tool calls and properly correlate requests and responses | passing | `TestConformanceGateway_ConcurrentClients` | Each client has its own process: exception 1 |
| `gateway/gateway-dispatch.test.ts` | forwards a request to the MCP server exactly once | passing | `TestConformanceGateway_Dispatch` |  |
| `gateway/gateway-announcement.test.ts` | should publish announcement events when announcementMcpTransport is provided | passing | `TestConformanceGateway_Announcement` | Only the lists that the server declares: exception 3 |
| `gateway/gateway-announcement.test.ts` | should not publish announcement events without announcementMcpTransport in per-client mode | skip |  | Our gateway can always ask the MCP server: exception 2 |
| `gateway/gateway-announcement.test.ts` | should start and close the dedicated announcement transport during gateway lifecycle | passing | `TestConformanceGateway_Announcement` | Only for an announced server, and it stops earlier: exception 2 |
| `proxy/proxy-gateway-e2e.test.ts` | should connect through proxy to gateway and initialize | passing | `TestConformanceProxy_Gateway` |  |
| `proxy/proxy-gateway-e2e.test.ts` | should list tools through proxy-gateway chain | passing | `TestConformanceProxy_Gateway` |  |
| `proxy/proxy-gateway-e2e.test.ts` | should call tool through proxy-gateway chain | passing | `TestConformanceProxy_Gateway` |  |
| `proxy/proxy-gateway-e2e.test.ts` | should list resources through proxy-gateway chain | passing | `TestConformanceProxy_Gateway` |  |
| `proxy/proxy-gateway-e2e.test.ts` | should read resource through proxy-gateway chain | passing | `TestConformanceProxy_Gateway` |  |
| `proxy/proxy-gateway-e2e.test.ts` | should handle multiple concurrent requests through proxy-gateway chain | passing | `TestConformanceProxy_Gateway` |  |
| `proxy/proxy-gateway-e2e.test.ts` | should handle error cases through proxy-gateway chain | passing | `TestConformanceProxy_Gateway` |  |

## M6: CEP-8 payments

File paths start in `src/`. The payment cases in the files of the other milestones are in their tables.

| TypeScript file | Case | Status | Go test | Notes |
| --- | --- | --- | --- | --- |
| `core/utils/base64.test.ts` | returns empty string for empty input | skip |  | Only the LNbits payments need Base64, and `encoding/base64` of Go does it |
| `core/utils/base64.test.ts` | encodes plain ASCII credentials correctly | skip |  | Only the LNbits payments need Base64, and `encoding/base64` of Go does it |
| `core/utils/base64.test.ts` | produces two padding characters for a one-byte input | skip |  | Only the LNbits payments need Base64, and `encoding/base64` of Go does it |
| `core/utils/base64.test.ts` | produces one padding character for a two-byte input | skip |  | Only the LNbits payments need Base64, and `encoding/base64` of Go does it |
| `core/utils/base64.test.ts` | produces no padding characters for a three-byte input | skip |  | Only the LNbits payments need Base64, and `encoding/base64` of Go does it |
| `core/utils/base64.test.ts` | encodes a string containing a two-byte UTF-8 sequence (é) | skip |  | Only the LNbits payments need Base64, and `encoding/base64` of Go does it |
| `core/utils/base64.test.ts` | encodes Basic Auth credentials with non-ASCII characters | skip |  | Only the LNbits payments need Base64, and `encoding/base64` of Go does it |
| `core/utils/base64.test.ts` | encodes Japanese hiragana (three-byte UTF-8 sequences) | skip |  | Only the LNbits payments need Base64, and `encoding/base64` of Go does it |
| `core/utils/base64.test.ts` | produces identical output on repeated calls with the same input | skip |  | Only the LNbits payments need Base64, and `encoding/base64` of Go does it |
