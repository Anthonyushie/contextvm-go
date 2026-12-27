package core

import "testing"

func TestEncryptionMode(t *testing.T) {
	tests := []struct {
		text    string
		want    EncryptionMode
		wantErr bool
	}{
		{text: "optional", want: EncryptionOptional},
		{text: "required", want: EncryptionRequired},
		{text: "disabled", want: EncryptionDisabled},
		{text: "", wantErr: true},
		{text: "Optional", wantErr: true},
		{text: "ephemeral", wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.text, func(t *testing.T) {
			got, err := ParseEncryptionMode(tt.text)
			if (err != nil) != tt.wantErr {
				t.Fatalf("ParseEncryptionMode(%q) error = %v, want error %v", tt.text, err, tt.wantErr)
			}
			if tt.wantErr {
				return
			}
			if got != tt.want {
				t.Errorf("ParseEncryptionMode(%q) = %v, want %v", tt.text, got, tt.want)
			}
			if got.String() != tt.text {
				t.Errorf("String() = %q, want %q", got.String(), tt.text)
			}
		})
	}
}

func TestEncryptionModeAccepts(t *testing.T) {
	tests := []struct {
		mode                 EncryptionMode
		encrypted, plaintext bool
	}{
		{mode: EncryptionOptional, encrypted: true, plaintext: true},
		{mode: EncryptionRequired, encrypted: true},
		{mode: EncryptionDisabled, plaintext: true},
	}
	for _, tt := range tests {
		if got := tt.mode.Accepts(true); got != tt.encrypted {
			t.Errorf("%v accepts encrypted messages = %v, want %v", tt.mode, got, tt.encrypted)
		}
		if got := tt.mode.Accepts(false); got != tt.plaintext {
			t.Errorf("%v accepts plaintext = %v, want %v", tt.mode, got, tt.plaintext)
		}
	}
}

func TestGiftWrapModeKind(t *testing.T) {
	const persistent, ephemeral = KindGiftWrap, KindEphemeralGiftWrap
	tests := []struct {
		mode     GiftWrapMode
		supports bool // the peer supports ephemeral gift wraps
		fallback int
		want     int
	}{
		{mode: GiftWrapOptional, fallback: persistent, want: persistent},
		{mode: GiftWrapOptional, fallback: ephemeral, want: ephemeral},
		{mode: GiftWrapOptional, supports: true, fallback: persistent, want: ephemeral},
		{mode: GiftWrapEphemeral, fallback: persistent, want: ephemeral},
		{mode: GiftWrapPersistent, supports: true, fallback: ephemeral, want: persistent},
	}
	for _, tt := range tests {
		if got := tt.mode.Kind(tt.supports, tt.fallback); got != tt.want {
			t.Errorf("%v.Kind(%v, %d) = %d, want %d", tt.mode, tt.supports, tt.fallback, got, tt.want)
		}
	}
}

func TestGiftWrapMode(t *testing.T) {
	tests := []struct {
		text    string
		want    GiftWrapMode
		wantErr bool
	}{
		{text: "optional", want: GiftWrapOptional},
		{text: "ephemeral", want: GiftWrapEphemeral},
		{text: "persistent", want: GiftWrapPersistent},
		{text: "", wantErr: true},
		{text: "Persistent", wantErr: true},
		{text: "required", wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.text, func(t *testing.T) {
			got, err := ParseGiftWrapMode(tt.text)
			if (err != nil) != tt.wantErr {
				t.Fatalf("ParseGiftWrapMode(%q) error = %v, want error %v", tt.text, err, tt.wantErr)
			}
			if tt.wantErr {
				return
			}
			if got != tt.want {
				t.Errorf("ParseGiftWrapMode(%q) = %v, want %v", tt.text, got, tt.want)
			}
			if got.String() != tt.text {
				t.Errorf("String() = %q, want %q", got.String(), tt.text)
			}
		})
	}
}

func TestUnknownModeString(t *testing.T) {
	if got, want := EncryptionMode(9).String(), "EncryptionMode(9)"; got != want {
		t.Errorf("String() = %q, want %q", got, want)
	}
	if got, want := GiftWrapMode(9).String(), "GiftWrapMode(9)"; got != want {
		t.Errorf("String() = %q, want %q", got, want)
	}
}
