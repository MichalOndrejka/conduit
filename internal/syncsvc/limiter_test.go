package syncsvc

import (
	"context"
	"testing"
	"time"
)

// acquireAsync starts an acquire and returns a channel that receives its
// result.
func acquireAsync(ctx context.Context, l *limiter, stop <-chan struct{}) <-chan bool {
	got := make(chan bool, 1)
	go func() { got <- l.acquire(ctx, stop) }()
	return got
}

// waitWaiters waits until n acquires are waiting.
func waitWaiters(t *testing.T, l *limiter, n int) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for {
		l.mu.Lock()
		got := len(l.waiters)
		l.mu.Unlock()
		if got == n {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("%d waiters, want %d", got, n)
		}
		time.Sleep(time.Millisecond)
	}
}

func received(ch <-chan bool) (ok, done bool) {
	select {
	case ok = <-ch:
		return ok, true
	case <-time.After(20 * time.Millisecond):
		return false, false
	}
}

func TestLimiterGrantsInOrderAndOnRaise(t *testing.T) {
	l := newLimiter(1)
	stop := make(chan struct{})
	if !l.tryAcquire() || l.tryAcquire() {
		t.Fatal("a limit of 1 must grant exactly one slot")
	}
	first := acquireAsync(context.Background(), l, stop)
	waitWaiters(t, l, 1)
	second := acquireAsync(context.Background(), l, stop)
	waitWaiters(t, l, 2)
	if l.tryAcquire() {
		t.Fatal("tryAcquire jumped the queue")
	}

	l.release()
	if ok, done := received(first); !ok || !done {
		t.Fatal("the oldest waiter didn't get the freed slot")
	}
	if _, done := received(second); done {
		t.Fatal("the second waiter started over the limit")
	}

	l.setLimit(2)
	if ok, done := received(second); !ok || !done {
		t.Fatal("raising the limit didn't start the waiter")
	}
	if l.getLimit() != 2 {
		t.Errorf("limit = %d, want 2", l.getLimit())
	}
}

func TestLimiterLoweredLetsRunningFinish(t *testing.T) {
	l := newLimiter(3)
	for range 3 {
		if !l.tryAcquire() {
			t.Fatal("slot refused under the limit")
		}
	}
	l.setLimit(1)
	l.release()
	l.release()
	if l.tryAcquire() {
		t.Fatal("a slot was granted with the one allowed still running")
	}
	l.release()
	if !l.tryAcquire() {
		t.Fatal("no slot once every running one finished")
	}
}

func TestLimiterGivesUpOnCancelAndStop(t *testing.T) {
	l := newLimiter(1)
	l.tryAcquire()
	ctx, cancel := context.WithCancel(context.Background())
	got := acquireAsync(ctx, l, nil)
	waitWaiters(t, l, 1)
	cancel()
	if ok, done := received(got); ok || !done {
		t.Fatal("a cancelled acquire must report false")
	}
	waitWaiters(t, l, 0)

	stop := make(chan struct{})
	got = acquireAsync(context.Background(), l, stop)
	waitWaiters(t, l, 1)
	close(stop)
	if ok, done := received(got); ok || !done {
		t.Fatal("an acquire must give up on stop")
	}
	l.release()
	if !l.tryAcquire() {
		t.Fatal("the slot leaked")
	}
}

// A waiter whose context ends just as a slot comes free may be granted the
// slot while giving up: it hands the slot on, so no slot is ever lost.
func TestLimiterLosesNoSlotWhenWaitersGiveUp(t *testing.T) {
	l := newLimiter(1)
	for range 200 {
		if !l.tryAcquire() {
			t.Fatal("the slot was lost")
		}
		ctx, cancel := context.WithCancel(context.Background())
		got := acquireAsync(ctx, l, nil)
		waitWaiters(t, l, 1)
		cancel()
		l.release() // grants the slot to the waiter that is giving up
		if <-got {
			l.release()
		}
	}
	if !l.tryAcquire() || l.tryAcquire() {
		t.Fatal("want exactly the one slot free")
	}
}
