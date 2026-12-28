// Package syncctl ports app/store/sync_control.py and sync_progress.py: the
// in-memory pause/cancel control and progress reporting used by the sync
// engine. asyncio.Event-per-source becomes a channel that is closed to signal
// "not paused"; checkpoint() blocks on it and returns ErrSyncCancelled if a
// cancel was requested.
package syncctl

import (
	"context"
	"errors"
	"sync"
	"time"

	"github.com/MichalOndrejka/conduit/internal/models"
)

// ErrSyncCancelled mirrors the Python SyncCancelled exception.
var ErrSyncCancelled = errors.New("sync cancelled")

type controlState struct {
	cancelled  bool
	paused     bool
	resumeCh   chan struct{}      // closed when resumed; nil when not paused
	cancelFunc context.CancelFunc // aborts this source's in-flight ctx-aware work (HTTP calls, …)
}

type ControlStore struct {
	mu       sync.Mutex
	states   map[string]*controlState
	onChange func(sourceID string)
}

func NewControlStore() *ControlStore {
	return &ControlStore{states: map[string]*controlState{}}
}

// OnChange registers fn to run, outside the lock, after a pause or resume.
func (c *ControlStore) OnChange(fn func(sourceID string)) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.onChange = fn
}

func (c *ControlStore) changed(sourceID string) {
	c.mu.Lock()
	fn := c.onChange
	c.mu.Unlock()
	if fn != nil {
		fn(sourceID)
	}
}

func (c *ControlStore) get(sourceID string) *controlState {
	st, ok := c.states[sourceID]
	if !ok {
		st = &controlState{}
		c.states[sourceID] = st
	}
	return st
}

// Register resets control state for a new sync run.
func (c *ControlStore) Register(sourceID string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.states[sourceID] = &controlState{}
}

// RequestCancel marks the sync cancelled, unblocks a paused checkpoint, and
// aborts any in-flight ctx-aware work (HTTP fetches, embedding calls, …) for
// this source immediately — without this, a cancel only takes effect at the
// next checkpoint, which can be minutes away mid-fetch on a large source,
// leaving that sync's concurrency slot stuck instead of freed for the next
// queued sync.
func (c *ControlStore) RequestCancel(sourceID string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	st := c.get(sourceID)
	st.cancelled = true
	if st.paused {
		st.paused = false
		close(st.resumeCh)
		st.resumeCh = nil
	}
	if st.cancelFunc != nil {
		st.cancelFunc()
	}
}

// SetCancelFunc registers the cancel function for this source's current sync
// ctx, so a later RequestCancel can abort in-flight work immediately.
func (c *ControlStore) SetCancelFunc(sourceID string, cancel context.CancelFunc) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.get(sourceID).cancelFunc = cancel
}

func (c *ControlStore) Pause(sourceID string) {
	c.mu.Lock()
	st := c.get(sourceID)
	if !st.paused {
		st.paused = true
		st.resumeCh = make(chan struct{})
	}
	c.mu.Unlock()
	c.changed(sourceID)
}

func (c *ControlStore) Resume(sourceID string) {
	c.mu.Lock()
	st := c.get(sourceID)
	if st.paused {
		st.paused = false
		close(st.resumeCh)
		st.resumeCh = nil
	}
	c.mu.Unlock()
	c.changed(sourceID)
}

func (c *ControlStore) IsPaused(sourceID string) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	st, ok := c.states[sourceID]
	return ok && st.paused
}

// Checkpoint waits while paused. Returns ErrSyncCancelled if cancelled, or
// the context error if ctx ends first.
func (c *ControlStore) Checkpoint(ctx context.Context, sourceID string) error {
	c.mu.Lock()
	st := c.get(sourceID)
	resumeCh := st.resumeCh
	c.mu.Unlock()

	if resumeCh != nil {
		select {
		case <-resumeCh:
		case <-ctx.Done():
			return ctx.Err()
		}
	}

	c.mu.Lock()
	cancelled := c.get(sourceID).cancelled
	c.mu.Unlock()
	if cancelled {
		return ErrSyncCancelled
	}
	return nil
}

func (c *ControlStore) Clear(sourceID string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	delete(c.states, sourceID)
}

// ── Progress store (port of app/store/sync_progress.py) ─────────────────────

type ProgressStore struct {
	mu       sync.RWMutex
	progress map[string]models.SyncProgress
	onChange func(sourceID string)
	// activeSince is when the store last went from empty to holding a
	// source (queued or syncing); zero while it is empty.
	activeSince time.Time
}

func NewProgressStore() *ProgressStore {
	return &ProgressStore{progress: map[string]models.SyncProgress{}}
}

// OnChange registers fn to run after every Set and Clear, outside the lock.
// It runs on the syncing goroutine, so it must return quickly.
func (p *ProgressStore) OnChange(fn func(sourceID string)) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.onChange = fn
}

func (p *ProgressStore) changed(sourceID string) {
	p.mu.RLock()
	fn := p.onChange
	p.mu.RUnlock()
	if fn != nil {
		fn(sourceID)
	}
}

func (p *ProgressStore) Set(sourceID string, prog models.SyncProgress) {
	p.mu.Lock()
	if len(p.progress) == 0 {
		p.activeSince = time.Now()
	}
	p.progress[sourceID] = prog
	p.mu.Unlock()
	p.changed(sourceID)
}

// ActiveSince reports when the sources now queued or syncing began: the
// moment the store last went from empty to non-empty, however many syncs
// have started and finished since. ok is false while nothing is queued or
// syncing.
func (p *ProgressStore) ActiveSince() (since time.Time, ok bool) {
	p.mu.RLock()
	defer p.mu.RUnlock()
	return p.activeSince, len(p.progress) > 0
}

func (p *ProgressStore) Get(sourceID string) (models.SyncProgress, bool) {
	p.mu.RLock()
	defer p.mu.RUnlock()
	prog, ok := p.progress[sourceID]
	return prog, ok
}

func (p *ProgressStore) Clear(sourceID string) {
	p.mu.Lock()
	delete(p.progress, sourceID)
	if len(p.progress) == 0 {
		p.activeSince = time.Time{}
	}
	p.mu.Unlock()
	p.changed(sourceID)
}
