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
