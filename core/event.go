package core

import "time"

// EventTemplate is an unsigned Nostr event. Signing it adds the public key, the
// id and the signature.
type EventTemplate struct {
	Kind      int
	CreatedAt int64 // Unix time in seconds
	Tags      [][]string
	Content   string
}

// NewMessageTemplate returns an unsigned KindMessage event, created now and
// addressed to recipient, a hex public key. The p tag comes first, then extraTags.
func NewMessageTemplate(recipient, content string, extraTags ...[]string) EventTemplate {
	tags := [][]string{{TagPubKey, recipient}}
	return EventTemplate{
		Kind:      KindMessage,
		CreatedAt: time.Now().Unix(),
		Tags:      append(tags, extraTags...),
		Content:   content,
	}
}
