package core

import (
	"reflect"
	"testing"
)

func TestFirstTagValue(t *testing.T) {
	tags := [][]string{{}, {"e", "first"}, {"e", "second"}, {"flag"}, {"flag", "late"}, {"empty", ""}, {"r", "url", "read"}}

	tests := []struct {
		name string
		want string
	}{
		{name: "e", want: "first"},
		{name: "r", want: "url"},
		{name: "flag", want: ""},
		{name: "empty", want: ""},
		{name: "missing", want: ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := FirstTagValue(tags, tt.name); got != tt.want {
				t.Errorf("FirstTagValue(%q) = %q, want %q", tt.name, got, tt.want)
			}
		})
	}
}

func TestHasFlagTag(t *testing.T) {
	tags := [][]string{{}, {"flag"}, {"valued", "x"}, {"mixed", "x"}, {"mixed"}}

	tests := []struct {
		name string
		want bool
	}{
		{name: "flag", want: true},
		{name: "mixed", want: true},
		{name: "valued", want: false},
		{name: "missing", want: false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := HasFlagTag(tags, tt.name); got != tt.want {
				t.Errorf("HasFlagTag(%q) = %v, want %v", tt.name, got, tt.want)
			}
		})
	}
}

func TestCommonTags(t *testing.T) {
	info := ServerInfo{Name: "My server", About: "Does things", Website: "https://example.com", Picture: "https://example.com/p.png"}
	tests := []struct {
		name     string
		info     ServerInfo
		mode     EncryptionMode
		wrapMode GiftWrapMode
		want     [][]string
	}{
		{name: "defaults", want: [][]string{{"support_encryption"}, {"support_encryption_ephemeral"}}},
		{
			name: "all set", info: info, wrapMode: GiftWrapPersistent,
			want: [][]string{
				{"name", "My server"}, {"about", "Does things"}, {"website", "https://example.com"}, {"picture", "https://example.com/p.png"},
				{"support_encryption"},
			},
		},
		{name: "no encryption", info: ServerInfo{Name: "My server"}, mode: EncryptionDisabled, want: [][]string{{"name", "My server"}}},
		{name: "nothing", mode: EncryptionDisabled},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := CommonTags(tt.info, tt.mode, tt.wrapMode); !reflect.DeepEqual(got, tt.want) {
				t.Errorf("CommonTags() = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestRelayListURLs(t *testing.T) {
	tests := []struct {
		name string
		tags [][]string
		want []string
	}{
		{name: "no tags"},
		{name: "no relays", tags: [][]string{{"p", "wss://a"}, {"r"}, {"r", ""}, {}}},
		{name: "in order", tags: [][]string{{"r", "wss://b"}, {"r", "wss://a"}}, want: []string{"wss://b", "wss://a"}},
		{
			name: "relays without a mark count alone",
			tags: [][]string{{"r", "wss://read", "read"}, {"r", "wss://a"}, {"r", "wss://write", "write"}, {"r", "wss://b", ""}},
			want: []string{"wss://a", "wss://b"},
		},
		{
			name: "only marked relays",
			tags: [][]string{{"r", "wss://write", "write"}, {"r", "wss://read", "read"}, {"r", "wss://other", "other"}},
			want: []string{"wss://read", "wss://write"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := RelayListURLs(tt.tags); !reflect.DeepEqual(got, tt.want) {
				t.Errorf("RelayListURLs() = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestServerInfoTags(t *testing.T) {
	tests := []struct {
		test                          string
		name, about, website, picture string
		want                          [][]string
	}{
		{test: "all empty"},
		{
			test: "all set",
			name: "My server", about: "Does things", website: "https://example.com", picture: "https://example.com/p.png",
			want: [][]string{
				{"name", "My server"},
				{"about", "Does things"},
				{"website", "https://example.com"},
				{"picture", "https://example.com/p.png"},
			},
		},
		{
			test: "some empty",
			name: "My server", website: "https://example.com",
			want: [][]string{{"name", "My server"}, {"website", "https://example.com"}},
		},
	}
	for _, tt := range tests {
		t.Run(tt.test, func(t *testing.T) {
			got := ServerInfoTags(tt.name, tt.about, tt.website, tt.picture)
			if !reflect.DeepEqual(got, tt.want) {
				t.Errorf("ServerInfoTags() = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestLearnServerInfo(t *testing.T) {
	info := ServerInfo{Name: "My server", About: "Does things", Website: "https://example.com", Picture: "https://example.com/p.png"}
	tests := []struct {
		name string
		tags [][]string
		want ServerInfo
	}{
		{name: "no tags"},
		{name: "what CommonTags sends", tags: CommonTags(info, EncryptionOptional, GiftWrapOptional), want: info},
		{name: "other tags", tags: [][]string{{"p", "abc"}, {}, {"name"}, {"support_encryption"}}},
		{name: "only a name", tags: [][]string{{"e", "abc"}, {"name", "My server"}, {"name", "Second"}}, want: ServerInfo{Name: "My server"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := LearnServerInfo(tt.tags); got != tt.want {
				t.Errorf("LearnServerInfo() = %+v, want %+v", got, tt.want)
			}
		})
	}
}
