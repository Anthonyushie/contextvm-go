# Conformance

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

123 cases: 61 passing, 43 later, 19 skipped. File paths start in `src/`.

Exceptions:

1. `ClientOptions.ServerPubKey` is a `nostr.PubKey`, so programs read npub, nprofile and hex themselves, as `examples/client` does. Its error does not repeat the input, because that can be a secret key.
2. We remember the last 40,000 event ids. TypeScript forgets ids that are 30 minutes older than the newest event.
3. TypeScript limits how many requests can wait and drops the oldest without an answer. Ours have no such limit: each one ends with an error response after `ClientOptions.Timeout`.
4. TypeScript makes a random key when the private key is missing. `signer.New` returns an error, so a missing setting is noticed. `signer.Generate` makes a random key.
5. TypeScript tries to publish forever while no relay answers. `ClientTransport` gives up after `ClientOptions.Timeout`, or when the response arrives without a confirmation from the relay.

| TypeScript file | Case | Status | Go test | Notes |
| --- | --- | --- | --- | --- |
| `transport/base-nostr-transport.test.ts` | NostrServerTransport accepts a hex string signer | later |  | M2: server transport |
| `transport/base-nostr-transport.test.ts` | NostrServerTransport accepts a NostrSigner instance | later |  | M2: server transport |
| `transport/base-nostr-transport.test.ts` | NostrClientTransport accepts a hex string signer | passing | `TestConformanceBaseTransport_Signer` | `signer.New` reads the hex key |
| `transport/base-nostr-transport.test.ts` | NostrClientTransport accepts a NostrSigner instance | passing | `TestConformanceBaseTransport_Signer` | Any `nostr.Keyer` |
| `transport/base-nostr-transport.test.ts` | hex string signer produces correct public key | passing | `TestConformanceBaseTransport_Signer` |  |
| `transport/base-nostr-transport.test.ts` | matches the real signed and gift-wrapped event size without signing | later |  | CEP-22: oversized payloads |
| `transport/base-nostr-transport.test.ts` | matches the real signed event size on the unencrypted path | later |  | CEP-22: oversized payloads |
| `transport/base-nostr-transport.test.ts` | resolveSafeOversizedChunkSize binary search never touches the signer | later |  | CEP-22: oversized payloads |
| `transport/nostr-client-transport.test.ts` | measures final published event size above logical JSON-RPC size | later |  | CEP-22: oversized payloads |
| `transport/nostr-client-transport.test.ts` | derives a chunk size that fits within the published event threshold | later |  | CEP-22: oversized payloads |
| `transport/nostr-client-transport.test.ts` | should connect and list tools in stateless mode | later |  | Stateless mode |
| `transport/nostr-client-transport.test.ts` | should handle server restart and continue processing requests | passing | `TestConformanceClient_ServerRestart` |  |
| `transport/nostr-client-transport.test.ts` | should expose minimal initialize event convenience accessors | later |  | CEP-35: reading the server's common tags |
| `transport/nostr-client-transport.test.ts` | should drop correlated notifications (with e tag) when e is unknown | passing | `TestConformanceClient_Notifications` |  |
| `transport/nostr-client-transport.test.ts` | should route correlated notifications (with e tag) when e matches a pending request | passing | `TestConformanceClient_Notifications` |  |
| `transport/nostr-client-transport.test.ts` | forwards open-stream progress notifications to the upstream transport handlers | passing | `TestConformanceClient_Notifications` | Content only: `mcp.Connection` has no way to pass on event ids |
| `transport/nostr-client-transport.test.ts` | should route uncorrelated notifications (without e tag) as notifications | passing | `TestConformanceClient_Notifications` |  |
| `transport/nostr-client-transport.test.ts` | captures tools/list response envelope so consumers can access cap tags | later |  | CEP-8: price tags |
| `transport/nostr-client-transport.test.ts` | keeps later tools/list cap tags out of the learned baseline event | later |  | CEP-8 and CEP-35 |
| `transport/nostr-client-transport.test.ts` | preserves initialize baseline metadata after later tools/list responses | later |  | CEP-8 and CEP-35 |
| `transport/nostr-client-transport.test.ts` | learns discovery tags from first stateless server response | later |  | CEP-35 and stateless mode |
| `transport/nostr-client-transport.test.ts` | learns discovery tags from first stateless response with progress token | later |  | M3: encryption, CEP-35 and stateless mode |
| `transport/nostr-client-transport.test.ts` | onmessageWithContext is an own instance property (regression: ES2018 field without initialiser is not an own property) | skip |  | About JavaScript class fields |
| `transport/nostr-client-transport.test.ts` | accepts npub as serverPubkey input and normalizes it to hex | passing | `TestConformanceClient_ServerPubKey` | In `examples/client`: exception 1 |
| `transport/nostr-client-transport.test.ts` | accepts nprofile as serverPubkey input and normalizes it to hex | passing | `TestConformanceClient_ServerPubKey` | In `examples/client`: exception 1 |
| `transport/nostr-client-transport.test.ts` | stateless emulated initialize fires both onmessage and onmessageWithContext (regression: withClientPayments drops stateless init) | later |  | Stateless mode |
| `transport/nostr-client-transport.test.ts` | throws a clear error for unsupported serverPubkey formats | passing | `TestConformanceClient_ServerPubKey` | In `examples/client`: exception 1 |
| `transport/nostr-client-transport.test.ts` | uses nprofile relay hints when no operational relays are configured | later |  | M4, CEP-17: choosing relays |
| `transport/nostr-client-transport.test.ts` | getOperationalRelayUrls returns configured URLs before start and resolved hints after | later |  | M4, CEP-17: choosing relays |
| `transport/nostr-client-transport.test.ts` | getOperationalRelayUrls returns resolved URLs after resolution swaps the handler | later |  | M4, CEP-17: choosing relays |
| `transport/nostr-client-transport.test.ts` | uses bootstrap discovery relays by default when none are provided | later |  | M4, CEP-17: choosing relays |
| `transport/nostr-client-transport.test.ts` | explicit discovery relays override bootstrap discovery relays | later |  | M4, CEP-17: choosing relays |
| `transport/nostr-client-transport.test.ts` | stores configured fallback operational relays separately from discovery relays | later |  | M4, CEP-17: choosing relays |
| `transport/nostr-client-transport.test.ts` | allows omitting relayHandler when using discovery-based resolution | later |  | M4, CEP-17: choosing relays |
| `transport/nostr-client-transport.test.ts` | resolves relay-list metadata from discovery relays when no operational relays are configured | later |  | M4, CEP-17: choosing relays |
| `transport/nostr-client-transport.test.ts` | uses fallback operational relays when discovery does not resolve a usable relay list | later |  | M4, CEP-17: choosing relays |
| `transport/nostr-client-transport.test.ts` | prefers discovery relays over fallback relays when discovery resolves first | later |  | M4, CEP-17: choosing relays |
| `transport/nostr-client-transport.test.ts` | uses fallback relays when CEP-17 discovery returns no operational relays | later |  | M4, CEP-17: choosing relays |
| `transport/nostr-client-transport.test.ts` | uses CEP-17 discovered relays even when fallback relays connect first | later |  | M4, CEP-17: choosing relays |
| `transport/nostr-transport-deduplication.test.ts` | client: decrypts only once for duplicate gift-wrap deliveries | later |  | M3: encryption |
| `transport/nostr-transport-deduplication.test.ts` | client: decrypts ephemeral gift wrap kind as well | later |  | M3: encryption (CEP-19) |
| `transport/nostr-transport-deduplication.test.ts` | client: drops duplicate plain inbound deliveries before dispatch | passing | `TestConformanceDeduplication_Client` |  |
| `transport/nostr-transport-deduplication.test.ts` | client: does not let a bad-signature copy suppress the genuine plain event | passing | `TestConformanceDeduplication_BadSignatureCopy` | In `relay`: our `Pool` checks signatures |
| `transport/nostr-transport-deduplication.test.ts` | client: processes a decrypted inner event only once even if delivered in multiple gift-wrap envelopes | later |  | M3: encryption |
| `transport/nostr-transport-deduplication.test.ts` | server: decrypts only once for duplicate gift-wrap deliveries | later |  | M2 and M3: server, encryption |
| `transport/nostr-transport-deduplication.test.ts` | server: decrypts ephemeral gift wrap kind as well | later |  | M2 and M3: server, encryption (CEP-19) |
| `transport/nostr-transport-deduplication.test.ts` | server: retains earliest inner event across >20,000 events within 30-minute window even after outer LRU eviction | later |  | M2 and M3: server, encryption |
| `transport/nostr-transport-deduplication.test.ts` | server & client: quiet-period wall-clock advance (>2 hours) does not expire retained events | passing | `TestConformanceDeduplication_Client` | Client half. Server half: M2 |
| `transport/nostr-transport-deduplication.test.ts` | server: watermark advance evicts entries older than RESUBSCRIBE_SINCE_GUARD_SECONDS | skip |  | Checks the private cache, which we limit by count: exception 2 |
| `transport/nostr-transport-deduplication.test.ts` | server: NIP-59 randomized outer timestamps do not control inner event retention | later |  | M2 and M3: server, encryption |
| `transport/nostr-transport-deduplication.test.ts` | server & client: skewed-clock events (>30 minutes behind watermark) are still accepted | passing | `TestConformanceDeduplication_Client` | Client half. Server half: M2 |
| `transport/nostr-transport-deduplication.test.ts` | server & client: invalid-signature events neither advance watermark nor enter dedup cache | passing | `TestConformanceRelayPool_ResumePoint`, `TestConformanceDeduplication_BadSignatureCopy` | Plaintext client half, in `relay`. Rest: M2 and M3 |
| `transport/nostr-transport-deduplication.test.ts` | server: a valid future-dated event keeps earlier IDs remembered and replays suppressed | later |  | M2: server |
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

## M2: server

## M3: encryption

## M4: discovery

## M5: gateway, proxy, CLI and v0.1.0

## M6: CEP-8 payments
