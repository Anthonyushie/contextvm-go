package relay

import (
	"context"
	"errors"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"fiatjaf.com/nostr"

	"github.com/Anthonyushie/contextvm-go/core"
)

// Tests ported from the TypeScript SDK. CONFORMANCE.md lists every case.
//
// They run NostrPool against fakeRelay inside synctest.Test. Its clock is fake, so
// waiting takes no real time, and it fails when a goroutine is still running at the
// end of a test.

// newInbox returns a random public key and the filter for events addressed to it.
func newInbox() (nostr.PubKey, nostr.Filter) {
	to := nostr.Generate().Public()
	return to, nostr.Filter{Tags: nostr.TagMap{core.TagPubKey: {to.Hex()}}}
}

// src/relay/applesauce-relay-pool.test.ts: "should connect, publish, and subscribe to a mock relay"
func TestConformanceRelayPool_ConnectPublishSubscribe(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := &fakeRelay{}
		p := newFakePool(t, r)
		to, filter := newInbox()
		events := mustSubscribe(t, t.Context(), p, []string{r.url}, filter)

		evt := newTestEvent(t, core.KindMessage, nostr.Now(), to, "hello")
		mustPublish(t, p, []string{r.url}, evt)
		expect(t, events, evt, time.Second)
	})
}

// src/relay/applesauce-relay-pool.test.ts: "should handle EOSE (End of Stored Events) correctly"
func TestConformanceRelayPool_EOSE(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := &fakeRelay{}
		p := newFakePool(t, r)
		_, filter := newInbox()

		start := time.Now()
		mustSubscribe(t, t.Context(), p, []string{r.url}, filter)
		if waited := time.Since(start); waited >= confirmTimeout {
			t.Errorf("Subscribe returned after %v, want it to return at the EOSE", waited)
		}
	})
}

// src/relay/applesauce-relay-pool.test.ts: "should unsubscribe correctly"
func TestConformanceRelayPool_Unsubscribe(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := &fakeRelay{}
		p := newFakePool(t, r)
		to, filter := newInbox()
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		events := mustSubscribe(t, ctx, p, []string{r.url}, filter)
		first := newTestEvent(t, core.KindMessage, nostr.Now(), to, "first")
		mustPublish(t, p, []string{r.url}, first)
		expect(t, events, first, time.Second)

		cancel()
		synctest.Wait()
		if n := r.openSubscriptions(); n != 0 {
			t.Errorf("the relay still has %d subscriptions, want 0", n)
		}
		mustPublish(t, p, []string{r.url}, newTestEvent(t, core.KindMessage, nostr.Now(), to, "second"))
		if evt, open := <-events; open {
			t.Errorf("got event %q after unsubscribing", evt.Content)
		}
	})
}

// src/relay/applesauce-relay-pool.test.ts: "should handle multiple relays"
func TestConformanceRelayPool_MultipleRelays(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		first, second := &fakeRelay{}, &fakeRelay{}
		p := newFakePool(t, first, second)
		urls := []string{first.url, second.url}
		to, filter := newInbox()
		events := mustSubscribe(t, t.Context(), p, urls, filter)

		evt := newTestEvent(t, core.KindMessage, nostr.Now(), to, "hello")
		mustPublish(t, p, urls, evt)
		expect(t, events, evt, time.Second)
		expectNone(t, events, time.Second) // not the copy from the other relay
		synctest.Wait()
		if first.receivedCount() != 1 || second.receivedCount() != 1 {
			t.Errorf("the relays received the event %d and %d times, want once each", first.receivedCount(), second.receivedCount())
		}
	})
}

// src/relay/applesauce-relay-pool.test.ts: "should handle offline relays in the pool"
func TestConformanceRelayPool_OfflineRelay(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		online, offline := &fakeRelay{}, &fakeRelay{down: true}
		p := newFakePool(t, online, offline)
		urls := []string{online.url, offline.url}
		to, filter := newInbox()
		events := mustSubscribe(t, t.Context(), p, urls, filter)

		evt := newTestEvent(t, core.KindMessage, nostr.Now(), to, "hello")
		mustPublish(t, p, urls, evt)
		expect(t, events, evt, time.Second)
	})
}

// src/relay/applesauce-relay-pool.test.ts: "should eventually publish after a relay outage and recovery"
func TestConformanceRelayPool_PublishAfterOutage(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := &fakeRelay{}
		p := newFakePool(t, r)
		to, _ := newInbox()
		mustPublish(t, p, []string{r.url}, newTestEvent(t, core.KindMessage, nostr.Now(), to, "before"))
		r.setDown(true)
		time.Sleep(3 * time.Second)

		published := make(chan error, 1)
		go func() {
			published <- p.Publish(t.Context(), []string{r.url}, newTestEvent(t, core.KindGiftWrap, nostr.Now(), to, "during"))
		}()
		time.Sleep(1500 * time.Millisecond)
		r.setDown(false)
		select {
		case err := <-published:
			if err != nil {
				t.Errorf("Publish: %v", err)
			}
		case <-time.After(5 * time.Second):
			t.Error("Publish did not finish after the relay came back")
		}
	})
}

// src/relay/applesauce-relay-pool.test.ts: "should rebuild on liveness timeout (unresponsive relay)",
// "should handle rebuild triggers without crashing (graceful degradation)" and
// "should detect relay becoming unresponsive and trigger rebuild"
func TestConformanceRelayPool_ReconnectsToUnresponsiveRelay(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := &fakeRelay{silent: true}
		p := newFakePool(t, r)
		_, filter := newInbox()
		mustSubscribe(t, t.Context(), p, []string{r.url}, filter)
		if n := r.dialCount(); n != 1 {
			t.Fatalf("connected %d times before the first check, want once", n)
		}
		time.Sleep(3 * (pingInterval + pingTimeout + minRetryWait))
		if n := r.dialCount(); n < 3 {
			t.Errorf("connected %d times to a relay that never answers, want a new connection after every check", n)
		}
	})
}

// src/relay/applesauce-relay-pool.test.ts: "should detect half-open connection, rebuild, and recover when
// relay becomes responsive"
func TestConformanceRelayPool_RecoversFromUnresponsiveRelay(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := &fakeRelay{}
		p := newFakePool(t, r)
		to, filter := newInbox()
		events := mustSubscribe(t, t.Context(), p, []string{r.url}, filter)
		r.setSilent(true)
		time.Sleep(pingInterval + pingTimeout + time.Minute)
		if n := r.dialCount(); n < 2 {
			t.Fatalf("connected %d times, want a new connection after the check", n)
		}

		r.setDown(true)
		r.setSilent(false)
		r.setDown(false)
		evt := newTestEvent(t, core.KindMessage, nostr.Now(), to, "after")
		mustPublish(t, p, []string{r.url}, evt)
		expect(t, events, evt, time.Second)
	})
}

// src/relay/applesauce-relay-pool.test.ts: "should handle disconnect during rebuild gracefully" and
// "late liveness-probe timeout after disconnect() does not resurrect the pool"
func TestConformanceRelayPool_CloseStopsReconnecting(t *testing.T) {
	tests := []struct {
		name  string
		relay *fakeRelay
		wait  time.Duration // before Close
	}{
		{name: "during a check", relay: &fakeRelay{silent: true}, wait: pingInterval + pingTimeout/2},
		{name: "while reconnecting", relay: &fakeRelay{down: true}, wait: 10 * time.Second},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				p := newFakePool(t, tt.relay)
				_, filter := newInbox()
				events := mustSubscribe(t, t.Context(), p, []string{tt.relay.url}, filter)
				time.Sleep(tt.wait)
				before := tt.relay.dialCount()

				p.Close()
				expectClosed(t, events)
				tt.relay.setDown(false)
				time.Sleep(time.Hour)
				if n := tt.relay.dialCount(); n != before {
					t.Errorf("connected %d more times after Close", n-before)
				}
			})
		})
	}
}

// src/relay/applesauce-relay-pool.test.ts: "should restore subscription delivery after relay
// disconnect/reconnect"
func TestConformanceRelayPool_RestoresSubscription(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := &fakeRelay{}
		p := newFakePool(t, r)
		to, filter := newInbox()
		events := mustSubscribe(t, t.Context(), p, []string{r.url}, filter)
		r.setDown(true)
		time.Sleep(2 * time.Second)
		r.setDown(false)

		evt := newTestEvent(t, core.KindMessage, nostr.Now(), to, "after")
		mustPublish(t, p, []string{r.url}, evt)
		expect(t, events, evt, time.Second)
	})
}

// src/relay/applesauce-relay-pool.test.ts: "should trigger rebuild when no relays can connect
// (non-existent relay URL)"
func TestConformanceRelayPool_KeepsTryingToConnect(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := &fakeRelay{down: true}
		p := newFakePool(t, r)
		to, filter := newInbox()
		events := mustSubscribe(t, t.Context(), p, []string{r.url}, filter)
		time.Sleep(time.Hour)
		r.setDown(false)
		time.Sleep(maxRetryWait)

		evt := newTestEvent(t, core.KindMessage, nostr.Now(), to, "hello")
		r.send(evt)
		expect(t, events, evt, time.Second)
	})
}

// src/relay/applesauce-relay-pool.test.ts: "restored subscriptions re-request only the guard window
// instead of the whole session", "automatic recovery after a connection drop re-requests only the guard
// window", "a near-future envelope cannot push the restore point past unseen requests" and
// "history-seeking filters without since are restored unchanged"
//
// src/transport/nostr-transport-deduplication.test.ts: "server & client: invalid-signature events neither
// advance watermark nor enter dedup cache"
func TestConformanceRelayPool_ResumePoint(t *testing.T) {
	const hour = nostr.Timestamp(3600)
	tests := []struct {
		name    string
		since   nostr.Timestamp   // of the first request; this and the values below are relative to now
		events  []nostr.Timestamp // when the events that arrive were created
		forged  []nostr.Timestamp // same, but with a bad signature
		noSince bool              // the filter has no since
		want    nostr.Timestamp   // since of the request after the connection was lost
	}{
		{name: "30 minutes before the newest event", since: -4 * hour, events: []nostr.Timestamp{-hour, -2 * hour}, want: -hour - hour/2},
		{name: "never before the original since", since: -hour, events: []nostr.Timestamp{-hour + 1}, want: -hour},
		{name: "no events", since: -4 * hour, want: -4 * hour},
		{name: "event from the near future", since: -4 * hour, events: []nostr.Timestamp{hour/2 - 10}, want: -4 * hour},
		{name: "event with a bad signature", since: -4 * hour, events: []nostr.Timestamp{-2 * hour}, forged: []nostr.Timestamp{0}, want: -2*hour - hour/2},
		{name: "filter without since", noSince: true, events: []nostr.Timestamp{-hour}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				r := &fakeRelay{}
				p := newFakePool(t, r)
				to, filter := newInbox()
				now := nostr.Now()
				var want nostr.Timestamp
				if !tt.noSince {
					filter.Since = now + tt.since
					want = now + tt.want
				}
				events := mustSubscribe(t, t.Context(), p, []string{r.url}, filter)
				for _, createdAt := range tt.events {
					evt := newTestEvent(t, core.KindMessage, now+createdAt, to, "valid")
					r.send(evt)
					expect(t, events, evt, time.Second)
				}
				for _, createdAt := range tt.forged {
					evt := newTestEvent(t, core.KindMessage, now+createdAt, to, "forged")
					evt.Sig[0] ^= 1
					r.send(evt)
					expectNone(t, events, time.Second)
				}

				r.setDown(true)
				r.setDown(false)
				time.Sleep(time.Minute)
				if n := r.dialCount(); n != 2 {
					t.Fatalf("connected %d times, want 2", n)
				}
				if got := r.lastRequest().Since; got != want {
					t.Errorf("subscribed again since %d, want %d", got-now, want-now)
				}
			})
		})
	}
}

// src/transport/nostr-transport-deduplication.test.ts: "client: does not let a bad-signature copy
// suppress the genuine plain event" and "server & client: invalid-signature events neither advance
// watermark nor enter dedup cache"
//
// Our Pool checks signatures, so this is a rule for the Pool and not for the transport.
func TestConformanceDeduplication_BadSignatureCopy(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := &fakeRelay{}
		p := newFakePool(t, r)
		to, filter := newInbox()
		events := mustSubscribe(t, t.Context(), p, []string{r.url}, filter)

		genuine := newTestEvent(t, core.KindMessage, nostr.Now(), to, "genuine")
		badSignature, badContent := genuine, genuine
		badSignature.Sig = [64]byte{}
		badContent.Content = "changed"
		for _, evt := range []nostr.Event{badSignature, badContent} {
			r.send(evt)
			expectNone(t, events, time.Second)
		}
		r.send(genuine)
		expect(t, events, genuine, time.Second)
	})
}

// src/relay/applesauce-relay-pool.publish-abort.test.ts: "publish() rejects an oversized EVENT frame
// without retrying"
func TestConformancePublish_OversizedEvent(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := &fakeRelay{}
		p := newFakePool(t, r)
		to, _ := newInbox()
		empty, err := nostr.EventEnvelope{Event: newTestEvent(t, core.KindMessage, nostr.Now(), to, "")}.MarshalJSON()
		if err != nil {
			t.Fatalf("MarshalJSON: %v", err)
		}
		room := maxEventMessage - len(empty)

		mustPublish(t, p, []string{r.url}, newTestEvent(t, core.KindMessage, nostr.Now(), to, strings.Repeat("x", room)))
		start := time.Now()
		err = p.Publish(t.Context(), []string{r.url}, newTestEvent(t, core.KindMessage, nostr.Now(), to, strings.Repeat("x", room+1)))
		if err == nil || !strings.Contains(err.Error(), "more than the limit") {
			t.Errorf("error = %v, want one about the limit", err)
		}
		if waited := time.Since(start); waited != 0 {
			t.Errorf("Publish gave up after %v, want at once", waited)
		}
		if n := r.receivedCount(); n != 1 {
			t.Errorf("the relay received %d events, want only the one that fits", n)
		}
	})
}

// src/relay/applesauce-relay-pool.publish-abort.test.ts: "publish() stops retrying after abortSignal is
// aborted (prevents zombie loops)" and "disconnect() cancels in-flight publish retries (lifecycle abort)"
func TestConformancePublish_StopsRetrying(t *testing.T) {
	tests := []struct {
		name  string
		relay *fakeRelay
		stop  func(p *NostrPool, cancel context.CancelFunc)
		want  error
	}{
		{name: "context ends, no answer", relay: &fakeRelay{silent: true}, stop: func(_ *NostrPool, cancel context.CancelFunc) { cancel() }, want: context.Canceled},
		{name: "context ends, no connection", relay: &fakeRelay{down: true}, stop: func(_ *NostrPool, cancel context.CancelFunc) { cancel() }, want: context.Canceled},
		{name: "pool closes, no answer", relay: &fakeRelay{silent: true}, stop: func(p *NostrPool, _ context.CancelFunc) { p.Close() }, want: errClosed},
		{name: "pool closes, no connection", relay: &fakeRelay{down: true}, stop: func(p *NostrPool, _ context.CancelFunc) { p.Close() }, want: errClosed},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				const wait = 20100 * time.Millisecond // some attempts, and not at the moment of a retry
				p := newFakePool(t, tt.relay)
				to, _ := newInbox()
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				time.AfterFunc(wait, func() { tt.stop(p, cancel) })

				start := time.Now()
				err := p.Publish(ctx, []string{tt.relay.url}, newTestEvent(t, core.KindMessage, nostr.Now(), to, "hello"))
				if !errors.Is(err, tt.want) {
					t.Errorf("error = %v, want %v", err, tt.want)
				}
				if waited := time.Since(start); waited != wait {
					t.Errorf("Publish returned after %v, want %v", waited, wait)
				}

				received := tt.relay.receivedCount()
				tt.relay.setDown(false)
				time.Sleep(time.Minute)
				if n := tt.relay.receivedCount(); n != received {
					t.Errorf("sent the event %d more times after Publish returned", n-received)
				}
			})
		})
	}
}

// src/relay/applesauce-relay-pool.publish-abort.test.ts: "publish() treats zero acknowledgements during
// rebuild as ambiguous and retries", "publish() retries when acknowledgements are missing and no relay
// answered" and "non-timeout errors on a disconnected relay are retried, not terminal"
func TestConformancePublish_RetriesWithoutAnswer(t *testing.T) {
	tests := []struct {
		name         string
		relay        *fakeRelay
		wantReceived int
	}{
		{name: "connection lost before the answer", relay: &fakeRelay{answers: []string{hangUp}}, wantReceived: 2},
		{name: "no answer", relay: &fakeRelay{answers: []string{ignore}}, wantReceived: 2},
		{name: "no connection", relay: &fakeRelay{down: true}, wantReceived: 1},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				p := newFakePool(t, tt.relay)
				to, _ := newInbox()
				time.AfterFunc(time.Second, func() { tt.relay.setDown(false) })
				mustPublish(t, p, []string{tt.relay.url}, newTestEvent(t, core.KindMessage, nostr.Now(), to, "hello"))
				if n := tt.relay.receivedCount(); n != tt.wantReceived {
					t.Errorf("the relay received the event %d times, want %d", n, tt.wantReceived)
				}
			})
		})
	}
}

// src/relay/applesauce-relay-pool.publish-abort.test.ts: "publish() does not retry duplicate relay
// responses once a relay answered", "publish() does not retry terminal relay rejections like mute",
// "publish() does not retry unknown negative responses once a connected relay answered" and
// "non-timeout errors on a connected relay are terminal rejections"
func TestConformancePublish_DoesNotRetryRefusal(t *testing.T) {
	reasons := []string{
		"duplicate: already have this event",
		"mute: no one was listening to your ephemeral event and it was ignored",
		"temporarily unavailable",
		"auth-required: we need you to authenticate",
	}
	for _, reason := range reasons {
		t.Run(reason, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				r := &fakeRelay{answers: []string{reason}}
				p := newFakePool(t, r)
				to, _ := newInbox()
				err := p.Publish(t.Context(), []string{r.url}, newTestEvent(t, core.KindMessage, nostr.Now(), to, "hello"))
				if !errors.Is(err, errRejected) || !strings.Contains(err.Error(), reason) {
					t.Errorf("error = %v, want errRejected with the reason", err)
				}
				if n := r.receivedCount(); n != 1 {
					t.Errorf("the relay received the event %d times, want once", n)
				}
			})
		})
	}
}

// src/relay/applesauce-relay-pool.publish-abort.test.ts: "first-ack (default) resolves on the first
// accepted OK without waiting for stragglers"
func TestConformancePublish_FirstAcceptWins(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		healthy, silent := &fakeRelay{}, &fakeRelay{silent: true}
		p := newFakePool(t, healthy, silent)
		to, _ := newInbox()
		start := time.Now()
		mustPublish(t, p, []string{healthy.url, silent.url}, newTestEvent(t, core.KindMessage, nostr.Now(), to, "hello"))
		if waited := time.Since(start); waited != 0 {
			t.Errorf("Publish waited %v for the silent relay", waited)
		}
		if n := healthy.receivedCount(); n != 1 {
			t.Errorf("the healthy relay received the event %d times, want once", n)
		}
	})
}

// src/relay/applesauce-relay-pool.publish-abort.test.ts: "a zombie-only pool retries without
// misreporting relay rejection"
func TestConformancePublish_SilenceIsNotRefusal(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		first, second := &fakeRelay{silent: true}, &fakeRelay{silent: true}
		p := newFakePool(t, first, second)
		to, _ := newInbox()
		ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
		defer cancel()
		err := p.Publish(ctx, []string{first.url, second.url}, newTestEvent(t, core.KindMessage, nostr.Now(), to, "hello"))
		if !errors.Is(err, context.DeadlineExceeded) || errors.Is(err, errRejected) {
			t.Errorf("error = %v, want context.DeadlineExceeded and not errRejected", err)
		}
		if n := first.receivedCount(); n < 2 {
			t.Errorf("sent the event %d times, want a retry", n)
		}
	})
}

// src/relay/applesauce-relay-pool.publish-abort.test.ts: "explicit rejection from one relay is terminal
// even when the other relay never answered"
func TestConformancePublish_RefusalWinsOverSilence(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		refusing, silent := &fakeRelay{answers: []string{"blocked: pubkey"}}, &fakeRelay{silent: true}
		p := newFakePool(t, refusing, silent)
		to, _ := newInbox()
		err := p.Publish(t.Context(), []string{refusing.url, silent.url}, newTestEvent(t, core.KindMessage, nostr.Now(), to, "hello"))
		if !errors.Is(err, errRejected) {
			t.Errorf("error = %v, want errRejected", err)
		}
		if n := refusing.receivedCount(); n != 1 {
			t.Errorf("sent the event %d times, want once", n)
		}
	})
}
