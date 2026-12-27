package main

import (
	"slices"
	"strings"
	"testing"

	"fiatjaf.com/nostr"
	"fiatjaf.com/nostr/nip19"
)

// badNpub has 64 characters, and nostr.PubKeyFromHex accepts it as a public key.
const badNpub = "npub1enevtzmgk9ak4e06dcscd8w24q4nh6yv74g8cfne9khqy6nwaccqlj3cg5q"

func TestParseServer(t *testing.T) {
	secret := nostr.Generate()
	pubKey := secret.Public()
	relays := []string{"ws://one", "ws://two"}
	tests := []struct {
		name       string
		input      string
		wantRelays []string
		wantErr    string // empty if the input is valid
	}{
		{name: "hex", input: pubKey.Hex()},
		{name: "upper case hex", input: strings.ToUpper(pubKey.Hex())},
		{name: "npub", input: nip19.EncodeNpub(pubKey)},
		{name: "nprofile", input: nip19.EncodeNprofile(pubKey, relays), wantRelays: relays},
		{name: "nprofile without relays", input: nip19.EncodeNprofile(pubKey, nil)},
		{name: "empty", input: "", wantErr: "no server"},
		{name: "short hex", input: pubKey.Hex()[:62], wantErr: "not a valid"},
		{name: "npub with an extra letter", input: badNpub, wantErr: "not a valid"},
		{name: "secret key", input: nip19.EncodeNsec(secret), wantErr: "got nsec"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			server, err := parseServer(tt.input)
			if tt.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
					t.Fatalf("error = %v, want one that mentions %q", err, tt.wantErr)
				}
				if tt.input != "" && strings.Contains(err.Error(), tt.input) {
					t.Errorf("the error shows the input, which can be a secret key: %v", err)
				}
				return
			}
			if err != nil {
				t.Fatalf("parseServer: %v", err)
			}
			if server.PublicKey != pubKey || !slices.Equal(server.Relays, tt.wantRelays) {
				t.Errorf("server = %v, want %s with relays %v", server, pubKey.Hex(), tt.wantRelays)
			}
		})
	}
}

func TestParseArgs(t *testing.T) {
	tests := []struct {
		name  string
		input string
		want  string // the message argument
		valid bool
	}{
		{name: "empty", input: "", valid: true},
		{name: "object", input: `{"message":"hi"}`, want: `"hi"`, valid: true},
		{name: "large number", input: `{"message":9007199254740993}`, want: "9007199254740993", valid: true},
		{name: "array", input: `[1]`},
		{name: "quotes removed by the shell", input: `{message:hi}`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			args, err := parseArgs(tt.input)
			if (err == nil) != tt.valid {
				t.Fatalf("parseArgs error = %v, want valid = %v", err, tt.valid)
			}
			if got := string(args["message"]); got != tt.want {
				t.Errorf("message = %s, want %s", got, tt.want)
			}
		})
	}
}
