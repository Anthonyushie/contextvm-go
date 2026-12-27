package core

import "fmt"

// EncryptionMode says whether messages are encrypted. The zero value is
// EncryptionOptional, which is also the TypeScript default.
type EncryptionMode int

const (
	EncryptionOptional EncryptionMode = iota // accept plaintext and encrypted messages
	EncryptionRequired                       // ignore plaintext messages
	EncryptionDisabled                       // ignore encrypted messages
)

// String returns the name the TypeScript SDK uses.
func (m EncryptionMode) String() string {
	switch m {
	case EncryptionOptional:
		return "optional"
	case EncryptionRequired:
		return "required"
	case EncryptionDisabled:
		return "disabled"
	default:
		return fmt.Sprintf("EncryptionMode(%d)", int(m))
	}
}

// Accepts reports whether to read a message, which arrived encrypted or in plaintext.
func (m EncryptionMode) Accepts(encrypted bool) bool {
	switch m {
	case EncryptionRequired:
		return encrypted
	case EncryptionDisabled:
		return !encrypted
	default:
		return true
	}
}

// ParseEncryptionMode reads "optional", "required" or "disabled".
func ParseEncryptionMode(s string) (EncryptionMode, error) {
	switch s {
	case "optional":
		return EncryptionOptional, nil
	case "required":
		return EncryptionRequired, nil
	case "disabled":
		return EncryptionDisabled, nil
	default:
		return 0, fmt.Errorf("unknown encryption mode %q: want optional, required or disabled", s)
	}
}

// GiftWrapMode says which gift wrap kind to send. It does not limit what we read: both
// kinds are always accepted. The zero value is GiftWrapOptional, which is also the
// TypeScript default.
type GiftWrapMode int

const (
	GiftWrapOptional   GiftWrapMode = iota // KindGiftWrap or KindEphemeralGiftWrap
	GiftWrapEphemeral                      // always KindEphemeralGiftWrap
	GiftWrapPersistent                     // always KindGiftWrap
)

// String returns the name the TypeScript SDK uses.
func (m GiftWrapMode) String() string {
	switch m {
	case GiftWrapOptional:
		return "optional"
	case GiftWrapEphemeral:
		return "ephemeral"
	case GiftWrapPersistent:
		return "persistent"
	default:
		return fmt.Sprintf("GiftWrapMode(%d)", int(m))
	}
}

// Kind returns the gift wrap kind to send. In optional mode that is the ephemeral kind
// if the peer supports it, and otherwise fallback.
func (m GiftWrapMode) Kind(peerSupportsEphemeral bool, fallback int) int {
	switch {
	case m == GiftWrapEphemeral:
		return KindEphemeralGiftWrap
	case m == GiftWrapPersistent:
		return KindGiftWrap
	case peerSupportsEphemeral:
		return KindEphemeralGiftWrap
	default:
		return fallback
	}
}

// ParseGiftWrapMode reads "optional", "ephemeral" or "persistent".
func ParseGiftWrapMode(s string) (GiftWrapMode, error) {
	switch s {
	case "optional":
		return GiftWrapOptional, nil
	case "ephemeral":
		return GiftWrapEphemeral, nil
	case "persistent":
		return GiftWrapPersistent, nil
	default:
		return 0, fmt.Errorf("unknown gift wrap mode %q: want optional, ephemeral or persistent", s)
	}
}
