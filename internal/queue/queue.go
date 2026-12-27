// Package queue connects a sender that must not wait to a slower receiver.
package queue

import "context"

// Run forwards values from in to out, in order, until ctx ends. Then it closes
// out. It always accepts from in: values wait in memory while the receiver is busy.
func Run[T any](ctx context.Context, in <-chan T, out chan<- T) {
	defer close(out)
	var waiting []T
	for {
		if len(waiting) == 0 {
			select {
			case value := <-in:
				waiting = append(waiting, value)
			case <-ctx.Done():
				return
			}
			continue
		}
		select {
		case value := <-in:
			waiting = append(waiting, value)
		case out <- waiting[0]:
			waiting = waiting[1:]
		case <-ctx.Done():
			return
		}
	}
}
