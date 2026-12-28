package discovery

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"time"

	"fiatjaf.com/nostr"

	"github.com/Anthonyushie/contextvm-go/core"
	"github.com/Anthonyushie/contextvm-go/relay"
	"github.com/Anthonyushie/contextvm-go/signer"
)

// PublishRelayList tells clients which relays the server with this key uses (CEP-17). The
// list replaces the one that the relays have.
//
// It goes to relays and also to bootstrap, which can be empty. Those are relays where
// clients look for servers that they know only by public key. They are not in the list.
//
// PublishRelayList returns as soon as one relay accepts the list. The others still get it
// while pool is open. While no relay answers, it keeps trying until ctx ends.
func PublishRelayList(ctx context.Context, key nostr.Keyer, pool relay.Pool, relays, bootstrap []string) error {
	if len(relays) == 0 {
		return errors.New("publishing the relay list: relays is empty")
	}
	var used []string
	var tags [][]string
	for _, url := range relays {
		normalized := nostr.NormalizeURL(url) // the url that the pool connects to
		if normalized == "" {
			return fmt.Errorf("publishing the relay list: invalid relay url %q", url)
		}
		if !slices.Contains(used, normalized) {
			used = append(used, normalized)
			tags = append(tags, []string{core.TagRelay, normalized})
		}
	}
	err := publishMetadata(ctx, key, pool, append(used, bootstrap...), core.EventTemplate{
		Kind:      core.KindRelayList,
		CreatedAt: time.Now().Unix(),
		Tags:      tags,
	})
	if err != nil {
		return fmt.Errorf("publishing the relay list: %w", err)
	}
	return nil
}

// PublishProfile gives the server with this key a profile, which Nostr apps show (CEP-23).
// It replaces the whole profile that the key has, also the fields that are missing here.
//
// extra holds more fields, for example "lud16" (a Lightning address), "nip05" and "banner".
// It can be nil. The fields of info win over the same ones in extra.
//
// It goes to relays and to bootstrap, in the same way as the list of PublishRelayList.
func PublishProfile(ctx context.Context, key nostr.Keyer, pool relay.Pool, relays, bootstrap []string, info core.ServerInfo, extra map[string]any) error {
	profile := make(map[string]any)
	maps.Copy(profile, extra)
	fromInfo := map[string]string{"name": info.Name, "about": info.About, "picture": info.Picture, "website": info.Website}
	for field, value := range fromInfo {
		if value != "" {
			profile[field] = value
		}
	}
	if len(profile) == 0 {
		return errors.New("publishing the profile: info and extra are empty")
	}
	content, err := json.Marshal(profile)
	if err != nil {
		return fmt.Errorf("publishing the profile: %w", err)
	}
	err = publishMetadata(ctx, key, pool, slices.Concat(relays, bootstrap), core.EventTemplate{
		Kind:      core.KindProfile,
		CreatedAt: time.Now().Unix(),
		Content:   string(content),
	})
	if err != nil {
		return fmt.Errorf("publishing the profile: %w", err)
	}
	return nil
}

// publishMetadata signs template and sends it to urls.
func publishMetadata(ctx context.Context, key nostr.Keyer, pool relay.Pool, urls []string, template core.EventTemplate) error {
	if key == nil {
		return errors.New("key is missing")
	}
	if pool == nil {
		return errors.New("pool is missing")
	}
	evt, err := signer.Sign(ctx, key, template)
	if err != nil {
		return err
	}
	return pool.Publish(ctx, urls, evt)
}
