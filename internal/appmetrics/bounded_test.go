package appmetrics

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"
)

// A disk that does not answer must not hold up a scrape, or have every
// scrape leave another stuck read behind.
func TestBounded_AHungReadIsLeftAlone(t *testing.T) {
	release := make(chan struct{})
	var reads atomic.Int32
	b := &bounded[int]{read: func(context.Context) (int, error) {
		if reads.Add(1) == 1 {
			<-release
		}
		return 7, nil
	}}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Millisecond)
	defer cancel()
	if _, err := b.get(ctx); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("a hung read gave %v", err)
	}
	if _, err := b.get(context.Background()); !errors.Is(err, errStillReading) || reads.Load() != 1 {
		t.Fatalf("while it hangs: %v, %d reads", err, reads.Load())
	}
	close(release)
	deadline := time.Now().Add(5 * time.Second)
	for {
		if v, err := b.get(context.Background()); err == nil && v == 7 {
			return
		} else if time.Now().After(deadline) {
			t.Fatalf("after it came back: %d, %v", v, err)
		}
		time.Sleep(time.Millisecond)
	}
}

func TestBounded_APanicIsAnError(t *testing.T) {
	b := &bounded[int]{read: func(context.Context) (int, error) { panic("boom") }}
	if _, err := b.get(context.Background()); err == nil {
		t.Fatal("no error")
	}
}
