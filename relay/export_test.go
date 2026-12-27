package relay

import "testing"

// What the tests in package relay_test need from this package. They use package
// transport, which imports this one, so they cannot be part of it.

type FakeRelay = fakeRelay

func NewFakePool(t *testing.T, relays ...*FakeRelay) *NostrPool { return newFakePool(t, relays...) }

// URL works after a pool from NewFakePool got the relay.
func (r *fakeRelay) URL() string { return r.url }

func (r *fakeRelay) SetDown(down bool) { r.setDown(down) }
