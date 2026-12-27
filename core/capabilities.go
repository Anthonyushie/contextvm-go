package core

// PeerCapabilities records what the other side said it supports.
type PeerCapabilities struct {
	Encryption          bool
	EphemeralEncryption bool
	OversizedTransfer   bool
	OpenStream          bool
}

// LearnCapabilities reads the capability flags from an event's tags.
func LearnCapabilities(tags [][]string) PeerCapabilities {
	return PeerCapabilities{
		Encryption:          HasFlagTag(tags, TagSupportEncryption),
		EphemeralEncryption: HasFlagTag(tags, TagSupportEncryptionEphemeral),
		OversizedTransfer:   HasFlagTag(tags, TagSupportOversizedTransfer),
		OpenStream:          HasFlagTag(tags, TagSupportOpenStream),
	}
}

// Merge returns everything that c or other supports.
func (c PeerCapabilities) Merge(other PeerCapabilities) PeerCapabilities {
	return PeerCapabilities{
		Encryption:          c.Encryption || other.Encryption,
		EphemeralEncryption: c.EphemeralEncryption || other.EphemeralEncryption,
		OversizedTransfer:   c.OversizedTransfer || other.OversizedTransfer,
		OpenStream:          c.OpenStream || other.OpenStream,
	}
}

// CapabilityTags returns the flags to send on our first message. Oversized
// transfers and open streams are not built yet, so they are never advertised.
func CapabilityTags(mode EncryptionMode, wrapMode GiftWrapMode) [][]string {
	if mode == EncryptionDisabled {
		return nil
	}
	tags := [][]string{{TagSupportEncryption}}
	if wrapMode != GiftWrapPersistent {
		tags = append(tags, []string{TagSupportEncryptionEphemeral})
	}
	return tags
}
