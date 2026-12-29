package appmetrics

import (
	"context"
	"errors"
	"fmt"
	"sync"
)

var errStillReading = errors.New("the previous read has not come back: a disk may not be answering")

// bounded is a read that touches the disk, and so can hang for as long
// as a network share is away, whatever its context says. get stops
// waiting when ctx ends, so the other figures are still served, and
// starts no second read while one hangs.
type bounded[T any] struct {
	read func(ctx context.Context) (T, error)

	mu   sync.Mutex
	busy bool
}

func (b *bounded[T]) get(ctx context.Context) (T, error) {
	var none T
	b.mu.Lock()
	if b.busy {
		b.mu.Unlock()
		return none, errStillReading
	}
	b.busy = true
	b.mu.Unlock()

	type answer struct {
		value T
		err   error
	}
	got := make(chan answer, 1)
	go func() {
		var a answer
		defer func() {
			// Not the caller's goroutine, so its recover would not catch this.
			if p := recover(); p != nil {
				a.err = fmt.Errorf("panic: %v", p)
			}
			b.mu.Lock()
			b.busy = false
			b.mu.Unlock()
			got <- a
		}()
		a.value, a.err = b.read(ctx)
	}()
	select {
	case a := <-got:
		return a.value, a.err
	case <-ctx.Done():
		return none, ctx.Err()
	}
}
