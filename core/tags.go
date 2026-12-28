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
type ServerInfo struct {
	Name    string // what the server is called
	About   string // what it does, in a sentence or two
	Website string // url of a page about it
	Picture string // url of an image for it
}

// LearnServerInfo reads what a server says about itself from an event's tags.
func LearnServerInfo(tags [][]string) ServerInfo {
	return ServerInfo{
		Name:    FirstTagValue(tags, TagName),
		About:   FirstTagValue(tags, TagAbout),
		Website: FirstTagValue(tags, TagWebsite),
		Picture: FirstTagValue(tags, TagPicture),
	}
}

// CommonTags returns the tags that a server puts on its first message to each client
// and on its announcement: what it is, and what it supports.
func CommonTags(info ServerInfo, mode EncryptionMode, wrapMode GiftWrapMode) [][]string {
	tags := ServerInfoTags(info.Name, info.About, info.Website, info.Picture)
	return append(tags, CapabilityTags(mode, wrapMode)...)
}

// RelayListURLs returns the relays to reach a server through, from the tags of its relay list
// (CEP-17). A relay can be marked "read" or "write". Those count only when the list has no
// relay without a mark.
func RelayListURLs(tags [][]string) []string {
	var unmarked, read, write []string
	for _, tag := range tags {
		if len(tag) < 2 || tag[0] != TagRelay || tag[1] == "" {
			continue
		}
		mark := ""
		if len(tag) > 2 {
			mark = tag[2]
		}
		switch mark {
		case "":
			unmarked = append(unmarked, tag[1])
		case "read":
			read = append(read, tag[1])
		case "write":
			write = append(write, tag[1])
		}
	}
	if len(unmarked) > 0 {
		return unmarked
	}
	return append(read, write...)
}
