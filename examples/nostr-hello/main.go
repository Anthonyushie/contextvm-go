// Command nostr-hello sends one ContextVM message through a relay and reads it
// back. It checks that the relay, the keys and the Nostr library work together.
package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"time"

	"fiatjaf.com/nostr"
)

const (
	// kindMessage is the ephemeral event kind that carries ContextVM messages.
	kindMessage nostr.Kind = 25910

	// timeout covers the whole run. Keep it below 7 seconds: after that the
	// Nostr library reports a silent relay as ready.
	timeout = 5 * time.Second

	pingMessage = `{"jsonrpc":"2.0","id":1,"method":"ping"}`
)

func main() {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	err := run(ctx)
	cancel()
	if err != nil {
		slog.Error("nostr-hello failed", "error", err)
		os.Exit(1)
	}
	fmt.Println("OK")
}

// run sends a ping from the client key to the server key and checks the event
// that comes back from the relay.
func run(ctx context.Context) error {
	relayURL := os.Getenv("CVM_RELAY")
	if relayURL == "" {
		return errors.New("CVM_RELAY is not set")
	}
	serverKey, err := loadKey("CVM_SERVER_SK")
	if err != nil {
		return err
	}
	clientKey, err := loadKey("CVM_CLIENT_SK")
	if err != nil {
		return err
	}
	serverPubKey := nostr.GetPublicKey(serverKey).Hex()

	pool := nostr.NewPool()
	defer pool.Close("done")

	// Relays never store kind 25910, so subscribe before publishing.
	filter := nostr.Filter{
		Kinds: []nostr.Kind{kindMessage},
		Tags:  nostr.TagMap{"p": {serverPubKey}},
		Since: nostr.Now(),
	}
	events, ready := pool.SubscribeManyNotifyEOSE(ctx, []string{relayURL}, filter, nostr.SubscriptionOptions{})
	if err := waitReady(ctx, ready); err != nil {
		return fmt.Errorf("subscribing to %s (is the relay running?): %w", relayURL, err)
	}
	fmt.Println("subscribed to", relayURL)

	sent := nostr.Event{
		Kind:      kindMessage,
		CreatedAt: nostr.Now(),
		Tags:      nostr.Tags{{"p", serverPubKey}},
		Content:   pingMessage,
	}
	if err := sent.Sign(clientKey); err != nil {
		return fmt.Errorf("signing event: %w", err)
	}
	for result := range pool.PublishMany(ctx, []string{relayURL}, sent) {
		if result.Error != nil {
			return fmt.Errorf("publishing to %s: %w", result.RelayURL, result.Error)
		}
	}
	fmt.Println("published", sent.ID.Hex())

	select {
	case received, ok := <-events:
		if !ok {
			return errors.New("the subscription closed before the event arrived")
		}
		fmt.Println("received", received.Event)
		return checkEvent(received.Event, sent.ID)
	case <-ctx.Done():
		return fmt.Errorf("waiting for the event: %w", ctx.Err())
	}
}

// loadKey reads a hex secret key from an environment variable. Its errors never
// include the value, so a key cannot leak into the logs.
func loadKey(name string) (nostr.SecretKey, error) {
	value := os.Getenv(name)
	if value == "" {
		return nostr.SecretKey{}, fmt.Errorf("%s is not set", name)
	}
	key, err := nostr.SecretKeyFromHex(value)
	if err != nil || len(value) != 64 {
		return nostr.SecretKey{}, fmt.Errorf("%s is not a valid 64-character hex key", name)
	}
	return key, nil
}

// waitReady blocks until ready is closed or ctx ends. The library also closes
// ready when ctx ends, so check ctx last.
func waitReady(ctx context.Context, ready <-chan struct{}) error {
	select {
	case <-ready:
	case <-ctx.Done():
	}
	return ctx.Err()
}

// checkEvent checks that event is the one we sent and was not altered.
// VerifySignature ignores the ID field, so CheckID is needed as well.
func checkEvent(event nostr.Event, wantID nostr.ID) error {
	if !event.CheckID() {
		return errors.New("the event id does not match its contents")
	}
	if !event.VerifySignature() {
		return errors.New("the event signature is not valid")
	}
	if event.ID != wantID {
		return fmt.Errorf("received event %s, want %s", event.ID.Hex(), wantID.Hex())
	}
	return nil
}
