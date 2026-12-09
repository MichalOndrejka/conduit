package syncsvc

import (
	"context"
	"slices"
	"sync"
)

// limiter caps how many syncs run at once. Unlike a buffered channel its
// limit can change while syncs run: raising it starts waiting syncs at once;
// lowering it lets running ones finish and starts no new one until fewer
// than the new limit run. Waiting syncs start in the order they asked.
type limiter struct {
	mu      sync.Mutex
	limit   int
	inUse   int
	waiters []chan struct{} // closed when granted a slot, oldest first
}

func newLimiter(limit int) *limiter { return &limiter{limit: limit} }

// tryAcquire takes a slot if one is free and nobody waits for one.
func (l *limiter) tryAcquire() bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.inUse < l.limit && len(l.waiters) == 0 {
		l.inUse++
		return true
	}
	return false
}

// acquire waits for a slot. It reports false if ctx or stop ends first.
func (l *limiter) acquire(ctx context.Context, stop <-chan struct{}) bool {
	if l.tryAcquire() {
		return true
	}
	l.mu.Lock()
	ch := make(chan struct{})
	l.waiters = append(l.waiters, ch)
	l.grant() // a slot may have come free since tryAcquire
	l.mu.Unlock()

	select {
	case <-ch:
		return true
	case <-ctx.Done():
	case <-stop:
	}
	l.mu.Lock()
	i := slices.Index(l.waiters, ch)
	if i >= 0 {
		l.waiters = slices.Delete(l.waiters, i, i+1)
	}
	l.mu.Unlock()
	if i < 0 {
		// Granted while giving up: hand the slot on.
		l.release()
	}
	return false
}

func (l *limiter) release() {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.inUse--
	l.grant()
}

// setLimit changes the limit, starting waiting syncs it makes room for.
func (l *limiter) setLimit(n int) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.limit = n
	l.grant()
}

func (l *limiter) getLimit() int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.limit
}

// grant hands free slots to the oldest waiters. l.mu must be held.
func (l *limiter) grant() {
	for l.inUse < l.limit && len(l.waiters) > 0 {
		l.inUse++
		close(l.waiters[0])
		l.waiters = l.waiters[1:]
	}
}
