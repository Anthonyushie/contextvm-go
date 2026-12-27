package transport

import (
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"net/url"
	"slices"
	"time"

	"fiatjaf.com/nostr"
	"fiatjaf.com/nostr/nip19"

	"github.com/Anthonyushie/contextvm-go/core"
	"github.com/Anthonyushie/contextvm-go/relay"
)

// relayListWait is how long we read the relay lists that the discovery relays sent. They
// have all arrived by then, so this is only the time to pick them up.
const relayListWait = 200 * time.Millisecond

// ResolveRelays decides through which relays to reach server, an npub, nprofile or hex
// public key. It also returns the server's public key.
//
// Like the TypeScript SDK, it returns the first of these that has any relays:
//
//  1. configured
//  2. the relays in the nprofile
//  3. the server's own list (kind 10002, CEP-17), if one of the discovery relays has it
//  4. fallback
//  5. discovery, because a server without a list may still use those relays
//
// Only the third needs pool. It takes up to about 5 s when a discovery relay does not answer.
func ResolveRelays(ctx context.Context, pool relay.Pool, server string, configured, discovery, fallback []string) ([]string, nostr.PubKey, error) {
	pubKey, hints, err := parseServer(server)
	if err != nil {
		return nil, nostr.ZeroPK, fmt.Errorf("resolving relays: %w", err)
	}
	if len(configured) > 0 {
		return slices.Clone(configured), pubKey, nil
	}
	if relays := usableRelays(hints); len(relays) > 0 {
		return relays, pubKey, nil
	}
	if len(discovery) > 0 {
		listed, err := fetchRelayList(ctx, pool, pubKey, discovery)
		if err != nil {
			return nil, nostr.ZeroPK, fmt.Errorf("resolving relays: %w", err)
		}
		if relays := usableRelays(listed); len(relays) > 0 {
			return relays, pubKey, nil
		}
	}
	if len(fallback) > 0 {
		return slices.Clone(fallback), pubKey, nil
	}
	if len(discovery) > 0 {
		return slices.Clone(discovery), pubKey, nil
	}
	return nil, nostr.ZeroPK, errors.New("resolving relays: no relays are given, and server names none")
}

// parseServer returns the public key in server, and the relays if it is an nprofile. Its
// errors do not quote server, because someone can paste a secret key by mistake.
func parseServer(server string) (nostr.PubKey, []string, error) {
	errInvalid := errors.New("server is not a valid npub, nprofile or hex public key")

	if _, value, err := nip19.Decode(server); err == nil {
		switch value := value.(type) {
		case nostr.PubKey:
			return value, nil, nil
		case nostr.ProfilePointer:
			return value.PublicKey, value.Relays, nil
		}
		return nostr.ZeroPK, nil, errInvalid
	}
	if _, err := hex.DecodeString(server); err != nil {
		return nostr.ZeroPK, nil, errInvalid
	}
	pubKey, err := nostr.PubKeyFromHex(server)
	if err != nil {
		return nostr.ZeroPK, nil, errInvalid
	}
	return pubKey, nil, nil
}

// fetchRelayList returns the relays in the newest kind 10002 event of server that the
// discovery relays have. Without such an event, it returns none.
func fetchRelayList(ctx context.Context, pool relay.Pool, server nostr.PubKey, discovery []string) ([]string, error) {
	if pool == nil {
		return nil, errors.New("looking for the server's relay list: pool is missing")
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel() // ends the subscription
	events, err := pool.Subscribe(ctx, discovery, nostr.Filter{
		Kinds:   []nostr.Kind{core.KindRelayList},
		Authors: []nostr.PubKey{server},
	})
	if err != nil {
		return nil, fmt.Errorf("looking for the server's relay list: %w", err)
	}

	var newest nostr.Event
	done := time.After(relayListWait)
	for {
		select {
		case evt, ok := <-events:
			if !ok {
				err := ctx.Err()
				if err == nil {
					err = errors.New("the relay pool was closed")
				}
				return nil, fmt.Errorf("looking for the server's relay list: %w", err)
			}
			// A relay could send us the list of someone else, to lead us to other relays.
			if evt.Kind != core.KindRelayList || evt.PubKey != server {
				continue
			}
			if evt.CreatedAt > newest.CreatedAt {
				newest = evt
			}
		case <-done:
			return core.RelayListURLs(plainTags(newest)), nil
		}
	}
}

// usableRelays returns the urls that a relay can have, without repeats. Others wrote these
// urls, and the pool refuses to work with a list that has an invalid one.
func usableRelays(urls []string) []string {
	var usable []string
	for _, text := range urls {
		parsed, err := url.Parse(text)
		if err != nil || (parsed.Scheme != "ws" && parsed.Scheme != "wss") || parsed.Hostname() == "" {
			continue
		}
		normalized := nostr.NormalizeURL(text)
		if normalized != "" && !slices.Contains(usable, normalized) {
			usable = append(usable, normalized)
		}
	}
	return usable
}
