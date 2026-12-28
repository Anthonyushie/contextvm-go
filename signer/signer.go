package signer

import (
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"os"
	"slices"
	"strings"
	"time"

	"fiatjaf.com/nostr"
	"fiatjaf.com/nostr/keyer"
	"fiatjaf.com/nostr/nip19"
	"fiatjaf.com/nostr/nip46"

	"github.com/Anthonyushie/contextvm-go/core"
)

const bunkerPrefix = "bunker://"

// Errors never quote the input, because it can be a secret key.
var (
	errBadKey     = errors.New("not a secret key: want 64 hex characters, an nsec or a bunker:// url")
	errBadBunker  = errors.New("not a bunker url: want bunker://<hex public key>?relay=<url>")
	errNoResponse = fmt.Errorf("no answer within %v", core.Timeout)
)

// New returns a Keyer for a secret key (64 hex characters or an nsec) or for a
// bunker:// url, which signs through a remote signer (NIP-46).
//
// Only a bunker uses ctx and pool. The bunker connection stays open until ctx
// ends, so do not pass a ctx with a short timeout: New has its own. With a nil
// pool, the bunker gets a pool of its own.
func New(ctx context.Context, input string, pool *nostr.Pool) (nostr.Keyer, error) {
	input = strings.TrimSpace(input)
	if strings.HasPrefix(input, bunkerPrefix) {
		k, err := connectBunker(ctx, input, pool)
		if err != nil {
			return nil, fmt.Errorf("connecting to bunker: %w", err)
		}
		return k, nil
	}
	key, err := parseKey(input)
	if err != nil {
		return nil, fmt.Errorf("loading key: %w", err)
	}
	return keyer.NewPlainKeySigner(key), nil
}

// FromEnv is New with the input taken from the environment variable name.
func FromEnv(ctx context.Context, name string, pool *nostr.Pool) (nostr.Keyer, error) {
	input := os.Getenv(name)
	if input == "" {
		return nil, fmt.Errorf("%s is not set", name)
	}
	k, err := New(ctx, input, pool)
	if err != nil {
		return nil, fmt.Errorf("reading %s: %w", name, err)
	}
	return k, nil
}

// Keys is one key pair in all its text forms. SecretHex and Nsec are secret.
type Keys struct {
	SecretHex string // the secret key as 64 hex characters
	Nsec      string // the secret key as an nsec
	PubKeyHex string // the public key as 64 hex characters
	Npub      string // the public key as an npub
}

// Generate returns a new random key pair.
func Generate() Keys {
	secret := nostr.Generate()
	public := secret.Public()
	return Keys{
		SecretHex: secret.Hex(),
		Nsec:      nip19.EncodeNsec(secret),
		PubKeyHex: public.Hex(),
		Npub:      nip19.EncodeNpub(public),
	}
}

// Sign returns template as an event signed by k.
func Sign(ctx context.Context, k nostr.Keyer, template core.EventTemplate) (nostr.Event, error) {
	if template.Kind < 0 || template.Kind > math.MaxUint16 {
		return nostr.Event{}, fmt.Errorf("signing event: kind %d is out of range", template.Kind)
	}
	evt := nostr.Event{
		Kind:      nostr.Kind(template.Kind),
		CreatedAt: nostr.Timestamp(template.CreatedAt),
		Tags:      make(nostr.Tags, 0, len(template.Tags)),
		Content:   template.Content,
	}
	for _, tag := range template.Tags {
		evt.Tags = append(evt.Tags, slices.Clone(tag))
	}
	if err := k.SignEvent(ctx, &evt); err != nil {
		return nostr.Event{}, fmt.Errorf("signing event: %w", err)
	}
	return evt, nil
}

// parseKey decodes 64 hex characters or an nsec.
//
// We do this instead of calling keyer.New because its errors quote the key, it
// accepts hex that is too short, and it looks up input like a.b on the network.
func parseKey(input string) (nostr.SecretKey, error) {
	var key nostr.SecretKey
	if strings.HasPrefix(input, "nsec1") {
		_, value, err := nip19.Decode(input)
		if err != nil {
			return key, errBadKey
		}
		key = value.(nostr.SecretKey)
	} else {
		decoded, err := hex.DecodeString(input)
		if err != nil || len(decoded) != len(key) {
			return key, errBadKey
		}
		key = nostr.SecretKey(decoded)
	}
	if key.Public() == nostr.ZeroPK {
		return key, errBadKey // for example a key that is all zeros
	}
	return key, nil
}

// connectBunker connects to the remote signer at url and asks for its public key.
func connectBunker(ctx context.Context, url string, pool *nostr.Pool) (nostr.Keyer, error) {
	if !nip46.IsValidBunkerURL(url) {
		return nil, errBadBunker
	}

	// The library waits forever for a bunker that does not answer.
	ctx, cancel := context.WithCancelCause(ctx)
	timeout := time.AfterFunc(core.Timeout, func() { cancel(errNoResponse) })
	defer timeout.Stop()
	if pool == nil {
		pool = nostr.NewPool()
		context.AfterFunc(ctx, func() { pool.Close("the signer is no longer used") })
	}

	type result struct {
		keyer nostr.Keyer
		err   error
	}
	connected := make(chan result, 1)
	go func() {
		k, err := keyer.New(ctx, pool, url, &keyer.SignerOptions{
			BunkerAuthHandler: func(url string) {
				slog.Warn("the bunker wants you to approve this connection", "url", url)
			},
		})
		if err == nil {
			// The library caches the public key without a lock. Asking for it now
			// makes later concurrent calls safe.
			_, err = k.GetPublicKey(ctx)
		}
		connected <- result{keyer: k, err: err}
	}()

	select {
	case r := <-connected:
		if r.err == nil && timeout.Stop() {
			return r.keyer, nil
		}
		cancel(r.err) // does nothing if ctx ended first
	case <-ctx.Done():
	}
	return nil, context.Cause(ctx)
}
