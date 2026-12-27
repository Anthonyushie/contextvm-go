package signer

import (
	"testing"

	"fiatjaf.com/nostr"

	"github.com/Anthonyushie/contextvm-go/core"
)

// Tests ported from the TypeScript SDK. CONFORMANCE.md lists every case.

// src/signer/private-key-signer.test.ts: "constructor correctly initializes privateKey and publicKey" and
// "getPublicKey() returns the correct public key"
func TestConformanceSigner_PublicKey(t *testing.T) {
	k, err := New(t.Context(), exampleHex, nil)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	if got := pubKeyOf(t, k); got != examplePubKey {
		t.Errorf("public key = %s, want %s", got, examplePubKey)
	}
}

// src/signer/private-key-signer.test.ts: "constructor correctly initializes privateKey and publicKey from
// undefined privateKey"
//
// New refuses an empty key. A new random key comes from Generate.
func TestConformanceSigner_GeneratedKey(t *testing.T) {
	keys := Generate()
	k, err := New(t.Context(), keys.SecretHex, nil)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	if got := pubKeyOf(t, k); got != keys.PubKeyHex {
		t.Errorf("public key = %s, want %s", got, keys.PubKeyHex)
	}
}

// src/signer/private-key-signer.test.ts: "nip44 encrypt and decrypt work correctly"
func TestConformanceSigner_NIP44(t *testing.T) {
	const plaintext = "Hello Encryption!"
	alice, err := New(t.Context(), Generate().SecretHex, nil)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	bob, err := New(t.Context(), Generate().SecretHex, nil)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	alicePubKey, err := alice.GetPublicKey(t.Context())
	if err != nil {
		t.Fatalf("GetPublicKey: %v", err)
	}
	bobPubKey, err := bob.GetPublicKey(t.Context())
	if err != nil {
		t.Fatalf("GetPublicKey: %v", err)
	}

	ciphertext, err := alice.Encrypt(t.Context(), plaintext, bobPubKey)
	if err != nil {
		t.Fatalf("Encrypt: %v", err)
	}
	if ciphertext == plaintext {
		t.Error("Encrypt returned the plaintext")
	}
	decrypted, err := bob.Decrypt(t.Context(), ciphertext, alicePubKey)
	if err != nil {
		t.Fatalf("Decrypt: %v", err)
	}
	if decrypted != plaintext {
		t.Errorf("Decrypt = %q, want %q", decrypted, plaintext)
	}
}

// src/signer/private-key-signer.test.ts: "signEvent() correctly signs an UnsignedEvent"
func TestConformanceSigner_SignEvent(t *testing.T) {
	k, err := New(t.Context(), exampleHex, nil)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	template := core.EventTemplate{Kind: 1, CreatedAt: int64(nostr.Now()), Content: "Hello Nostr!"}
	evt, err := Sign(t.Context(), k, template)
	if err != nil {
		t.Fatalf("Sign: %v", err)
	}
	checkSigned(t, evt, template, examplePubKey)
}
