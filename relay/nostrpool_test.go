package relay

import (
	"slices"
	"testing"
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
