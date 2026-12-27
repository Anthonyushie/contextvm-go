package queue

import (
	"context"
	"testing"
)

func TestRunKeepsOrderWithoutBlockingTheSender(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	in := make(chan int)
	out := make(chan int)
	go Run(ctx, in, out)

	// Nobody reads yet. Run must accept every value anyway.
	const count = 1000
	for i := range count {
		in <- i
	}
	for want := range count {
		if got := <-out; got != want {
			t.Fatalf("got value %d, want %d", got, want)
		}
	}
}

func TestRunClosesOutWhenContextEnds(t *testing.T) {
	tests := []struct {
		name    string
		waiting int // values nobody read before ctx ended
	}{
		{name: "empty queue", waiting: 0},
		{name: "values still waiting", waiting: 3},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			in := make(chan int)
			out := make(chan int)
			go Run(ctx, in, out)
			for i := range tt.waiting {
				in <- i
			}
			cancel()
			for range out {
				// Drain until out is closed. The test times out if it never is.
			}
		})
	}
}
