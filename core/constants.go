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
	TagPubKey     = "p"
	TagEvent      = "e"
	TagRelay      = "r"
	TagCapability = "cap" // pricing (CEP-8)

	TagName    = "name"
	TagWebsite = "website"
	TagPicture = "picture"
	TagAbout   = "about"

	TagSupportEncryption          = "support_encryption"
	TagSupportEncryptionEphemeral = "support_encryption_ephemeral"
	TagSupportOversizedTransfer   = "support_oversized_transfer"
	TagSupportOpenStream          = "support_open_stream"

	TagPaymentInteraction = "payment_interaction"
	TagPMI                = "pmi" // payment method identifier
)

// MCP methods that the transports handle themselves.
const (
	MethodInitialize  = "initialize"
	MethodInitialized = "notifications/initialized"
)

// JSON-RPC error codes.
const (
	CodeServerError     = -32000 // unauthorized client or capacity reached
	CodePaymentRequired = -32042 // explicit gating (CEP-8)
	CodePaymentPending  = -32043 // explicit gating (CEP-8)
)

// Default limits.
const (
	MaxSessions        = 1000             // client sessions a server keeps
	Timeout            = 30 * time.Second // network operations
	DedupSize          = 40000            // event ids remembered to drop duplicates
	OversizedThreshold = 48000            // message bytes before splitting (CEP-22)
)
