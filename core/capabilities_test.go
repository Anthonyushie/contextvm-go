package core

import (
	"reflect"
	"testing"
)

func TestCapabilityTags(t *testing.T) {
	encryption := [][]string{{"support_encryption"}}
	both := [][]string{{"support_encryption"}, {"support_encryption_ephemeral"}}

	tests := []struct {
		mode     EncryptionMode
		wrapMode GiftWrapMode
		want     [][]string
	}{
		{EncryptionOptional, GiftWrapOptional, both},
		{EncryptionOptional, GiftWrapEphemeral, both},
		{EncryptionOptional, GiftWrapPersistent, encryption},
		{EncryptionRequired, GiftWrapOptional, both},
		{EncryptionRequired, GiftWrapEphemeral, both},
		{EncryptionRequired, GiftWrapPersistent, encryption},
		{EncryptionDisabled, GiftWrapOptional, nil},
		{EncryptionDisabled, GiftWrapEphemeral, nil},
		{EncryptionDisabled, GiftWrapPersistent, nil},
	}
	for _, tt := range tests {
		t.Run(tt.mode.String()+"/"+tt.wrapMode.String(), func(t *testing.T) {
			got := CapabilityTags(tt.mode, tt.wrapMode)
			if !reflect.DeepEqual(got, tt.want) {
				t.Errorf("CapabilityTags() = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestMergeCapabilities(t *testing.T) {
	none := PeerCapabilities{}
	all := PeerCapabilities{Encryption: true, EphemeralEncryption: true, OversizedTransfer: true, OpenStream: true}
	some := PeerCapabilities{Encryption: true, OversizedTransfer: true}
	rest := PeerCapabilities{EphemeralEncryption: true, OpenStream: true}
	tests := []struct {
		name       string
		a, b, want PeerCapabilities
	}{
		{"nothing", none, none, none},
		{"all and nothing", all, none, all},
		{"nothing and all", none, all, all},
		{"both have some", some, rest, all},
		{"the same", some, some, some},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := tt.a.Merge(tt.b); got != tt.want {
				t.Errorf("Merge() = %+v, want %+v", got, tt.want)
			}
		})
	}
}

func TestLearnCapabilities(t *testing.T) {
	tests := []struct {
		name string
		tags [][]string
		want PeerCapabilities
	}{
		{name: "no tags"},
		{
			name: "all flags among other tags",
			tags: [][]string{
				{"p", "abc"},
				{"support_encryption"},
				{"support_encryption_ephemeral"},
				{"name", "My server"},
				{"support_oversized_transfer"},
				{"support_open_stream"},
			},
			want: PeerCapabilities{Encryption: true, EphemeralEncryption: true, OversizedTransfer: true, OpenStream: true},
		},
		{
			name: "one flag",
			tags: [][]string{{"support_encryption"}},
			want: PeerCapabilities{Encryption: true},
		},
		{
			name: "a flag with a value does not count",
			tags: [][]string{{"support_encryption", "true"}, {"support_open_stream", ""}},
		},
		{
			name: "our own tags",
			tags: CapabilityTags(EncryptionOptional, GiftWrapOptional),
			want: PeerCapabilities{Encryption: true, EphemeralEncryption: true},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := LearnCapabilities(tt.tags); got != tt.want {
				t.Errorf("LearnCapabilities() = %+v, want %+v", got, tt.want)
			}
		})
	}
}
