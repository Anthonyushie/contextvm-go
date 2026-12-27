package core

// FirstTagValue returns the value of the first tag called name. It returns ""
// when there is no such tag or that tag has no value.
func FirstTagValue(tags [][]string, name string) string {
	for _, tag := range tags {
		if len(tag) > 0 && tag[0] == name {
			if len(tag) > 1 {
				return tag[1]
			}
			return ""
		}
	}
	return ""
}

// HasFlagTag reports whether tags contains the single-element tag [name].
func HasFlagTag(tags [][]string, name string) bool {
	for _, tag := range tags {
		if len(tag) == 1 && tag[0] == name {
			return true
		}
	}
	return false
}

// ServerInfoTags returns the tags that describe a server, without the empty ones.
func ServerInfoTags(name, about, website, picture string) [][]string {
	var tags [][]string
	for _, tag := range [][]string{
		{TagName, name},
		{TagAbout, about},
		{TagWebsite, website},
		{TagPicture, picture},
	} {
		if tag[1] != "" {
			tags = append(tags, tag)
		}
	}
	return tags
}

// ServerInfo describes a server to its clients. Empty fields are not sent.
type ServerInfo struct{ Name, About, Website, Picture string }

// CommonTags returns the tags that a server puts on its first message to each client
// and on its announcement: what it is, and what it supports.
func CommonTags(info ServerInfo, mode EncryptionMode, wrapMode GiftWrapMode) [][]string {
	tags := ServerInfoTags(info.Name, info.About, info.Website, info.Picture)
	return append(tags, CapabilityTags(mode, wrapMode)...)
}
