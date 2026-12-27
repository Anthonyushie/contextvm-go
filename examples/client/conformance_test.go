package main

import (
	"strings"
	"testing"

	"fiatjaf.com/nostr"
	"fiatjaf.com/nostr/nip19"
)

// Ported from the TypeScript SDK. CONFORMANCE.md lists every case.
//
// src/transport/nostr-client-transport.test.ts: "accepts npub as serverPubkey input and normalizes it to
// hex", "accepts nprofile as serverPubkey input and normalizes it to hex" and "throws a clear error for
// unsupported serverPubkey formats"
//
// The transport takes a nostr.PubKey, so text is read here and not in the transport.
func TestConformanceClient_ServerPubKey(t *testing.T) {
	hexA, hexB := strings.Repeat("a", 64), strings.Repeat("b", 64)
	pubKey := func(hex string) nostr.PubKey {
		key, err := nostr.PubKeyFromHexCheap(hex)
		if err != nil {
			t.Fatalf("PubKeyFromHexCheap: %v", err)
		}
		return key
	}
	tests := []struct {
		name    string
		input   string
		want    string // hex
		wantErr string // empty if the input is valid
	}{
		{name: "npub", input: nip19.EncodeNpub(pubKey(hexA)), want: hexA},
		{name: "nprofile", input: nip19.EncodeNprofile(pubKey(hexB), []string{"wss://relay.example.com"}), want: hexB},
		{name: "unsupported", input: "not-a-valid-identifier", wantErr: "not a valid npub, nprofile or hex public key"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			server, err := parseServer(tt.input)
			if tt.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
					t.Errorf("error = %v, want one that says %q", err, tt.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("parseServer: %v", err)
			}
			if got := server.PublicKey.Hex(); got != tt.want {
				t.Errorf("public key = %s, want %s", got, tt.want)
			}
		})
	}
}
