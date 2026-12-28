package core

import "time"

// Nostr event kinds.
const (
	KindProfile               = 0     // server profile (CEP-23)
	KindDeletion              = 5     // deletes earlier events
	KindGiftWrap              = 1059  // encrypted message, stored by relays
	KindRelayList             = 10002 // relays a server uses (CEP-17)
	KindServerAnnouncement    = 11316 // initialize result (CEP-6)
	KindToolsList             = 11317 // tools/list result
	KindResourcesList         = 11318 // resources/list result
	KindResourceTemplatesList = 11319 // resources/templates/list result
	KindPromptsList           = 11320 // prompts/list result
	KindEphemeralGiftWrap     = 21059 // encrypted message, never stored (CEP-19)
	KindMessage               = 25910 // plaintext message, never stored
)

// Nostr tag names.
const (
	TagPubKey     = "p"     // public key of the recipient
	TagEvent      = "e"     // id of the request event that this answers, or of an event to delete
	TagRelay      = "r"     // url in a relay list (CEP-17)
	TagCapability = "cap"   // pricing (CEP-8)
	TagNonce      = "nonce" // random text that makes an event unique; not in the ContextVM spec

	TagName    = "name"    // what a server is called
	TagWebsite = "website" // url of a page about a server
	TagPicture = "picture" // url of an image for a server
	TagAbout   = "about"   // what a server does

	TagSupportEncryption          = "support_encryption"           // the sender reads gift wraps (CEP-4)
	TagSupportEncryptionEphemeral = "support_encryption_ephemeral" // it also reads the ephemeral kind (CEP-19)
	TagSupportOversizedTransfer   = "support_oversized_transfer"   // it can put split messages together (CEP-22)
	TagSupportOpenStream          = "support_open_stream"          // it can stream (CEP-41)

	TagPaymentInteraction = "payment_interaction" // how a client wants to be asked for payments (CEP-8)
	TagPMI                = "pmi"                 // payment method identifier (CEP-8)
)

// MCP methods that the transports handle themselves.
const (
	MethodInitialize  = "initialize"                // starts a session
	MethodInitialized = "notifications/initialized" // ends the handshake
	MethodDiscover    = "server/discover"           // asks what the server supports, since MCP 2026-07-28
	MethodCancelled   = "notifications/cancelled"   // the sender no longer wants an answer
	MethodProgress    = "notifications/progress"    // says how far a request is
)

// StatelessProtocolVersion is the MCP version of a session that skips the
// initialize handshake. It is also the newest one the TypeScript SDK speaks.
const StatelessProtocolVersion = "2025-11-25"

// EmulatedInitializeResult is what a stateless client takes as the result of initialize,
// instead of asking the server. The TypeScript SDK uses the same one.
const EmulatedInitializeResult = `{"protocolVersion":"` + StatelessProtocolVersion + `",` +
	`"serverInfo":{"name":"Emulated-Stateless-Server","version":"1.0.0"},` +
	`"capabilities":{"tools":{"listChanged":true},"prompts":{"listChanged":true},` +
	`"resources":{"subscribe":true,"listChanged":true}}}`

// PerRequestProtocolVersion is the first MCP version without an initialize
// handshake: every request names its protocol version itself, in _meta.
const PerRequestProtocolVersion = "2026-07-28"

// JSON-RPC error codes.
const (
	CodeServerError     = -32000 // unauthorized client or capacity reached
	CodePaymentRequired = -32042 // explicit gating (CEP-8)
	CodePaymentPending  = -32043 // explicit gating (CEP-8)
)

// Default limits.
const (
	MaxSessions        = 1000             // client sessions a server keeps
	GatewayMaxSessions = 50               // processes a gateway runs, one for each client session
	IdleTimeout        = 15 * time.Minute // before a server closes an unused session
	Timeout            = 30 * time.Second // network operations
	ShutdownTimeout    = 5 * time.Second  // for a stopping server's sessions to end
	DedupSize          = 40000            // event ids remembered to drop duplicates
	DedupMaxSize       = 100000           // message ids remembered while they are newer than DedupWindow
	OversizedThreshold = 48000            // message bytes before splitting (CEP-22)
	MaxContentSize     = 1024 * 1024      // content bytes of an event; a larger one is dropped unread
	MaxWaitingEvents   = 1000             // events that wait to be handled; more are dropped unread
)

// After a lost connection, a relay sends its latest events again. DedupWindow is longer than
// ResumeWindow, because clocks differ and a message is a little older than its gift wrap.
const (
	ResumeWindow = 30 * time.Minute // how old the events can be that a relay sends again
	DedupWindow  = 35 * time.Minute // how long we recognize them, and drop them
)
