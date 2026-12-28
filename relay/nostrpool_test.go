package relay

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"slices"
	"testing"
	"testing/synctest"
	"time"

	"fiatjaf.com/nostr"

	"github.com/Anthonyushie/contextvm-go/core"
)

func TestCleanURLs(t *testing.T) {
	tests := []struct {
		name    string
		urls    []string
		want    []string
		wantErr bool
	}{
		{name: "one", urls: []string{"ws://localhost:3334"}, want: []string{"ws://localhost:3334"}},
		{name: "repeats", urls: []string{"ws://a.com", "ws://b.com", "ws://a.com/"}, want: []string{"ws://a.com", "ws://b.com"}},
		{name: "missing scheme", urls: []string{"relay.example.com"}, want: []string{"wss://relay.example.com"}},
		{name: "none", urls: nil, wantErr: true},
		{name: "empty url", urls: []string{"ws://a.com", ""}, wantErr: true},
		{name: "not a url", urls: []string{"not a url"}, wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			before := slices.Clone(tt.urls)
			got, err := cleanURLs(tt.urls)
			if (err != nil) != tt.wantErr {
				t.Fatalf("error = %v, want error: %v", err, tt.wantErr)
			}
			if !slices.Equal(got, tt.want) {
				t.Errorf("cleanURLs(%q) = %q, want %q", tt.urls, got, tt.want)
			}
			if !slices.Equal(tt.urls, before) {
				t.Errorf("the caller's slice changed to %q", tt.urls)
			}
		})
	}
}

// A pool that closes while it connects leaves no connection behind, even if the connection is made
// only after that.
func TestClose_WhileConnecting(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		client, server := net.Pipe()
		defer server.Close()
		p := NewNostrPool()
		p.client = &http.Client{Transport: &http.Transport{
			DialContext: func(context.Context, string, string) (net.Conn, error) {
				time.Sleep(time.Second)
				return client, nil
			},
		}}
		published := make(chan error, 1)
		go func() {
			to, _ := newInbox()
			published <- p.Publish(t.Context(), []string{"ws://relay.test"}, newTestEvent(t, core.KindMessage, nostr.Now(), to, "hello"))
		}()
		synctest.Wait() // until the pool connects
		p.Close()
		if err := <-published; !errors.Is(err, errClosed) {
			t.Errorf("Publish returned %v, want errClosed", err)
		}

		server.SetReadDeadline(time.Now().Add(time.Minute))
		if _, err := server.Read(make([]byte, 1)); !errors.Is(err, io.EOF) {
			t.Errorf("reading from the connection returned %v, want io.EOF, because the pool closed it", err)
		}
	})
}
