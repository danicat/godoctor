package mcpapp

import (
	"context"
	"fmt"
	"sync"
	"time"
)

const (
	bindTokenMinLen = 16
	bindTokenMaxLen = 128
	bindDefaultTTL  = 60 * time.Second
	bindMaxCapacity = 64
	bindMinWait     = 10 * time.Second
	bindMaxWait     = 15 * time.Second
	bindDefaultWait = 12 * time.Second
)

// ValidateBindToken enforces strict length (16..128) and [A-Za-z0-9_-] charset on bind_token.
func ValidateBindToken(token string) error {
	n := len(token)
	if n < bindTokenMinLen || n > bindTokenMaxLen {
		return fmt.Errorf("bind_token length must be between %d and %d characters (got %d)", bindTokenMinLen, bindTokenMaxLen, n)
	}
	for i := 0; i < n; i++ {
		c := token[i]
		valid := (c >= 'A' && c <= 'Z') ||
			(c >= 'a' && c <= 'z') ||
			(c >= '0' && c <= '9') ||
			c == '_' || c == '-'
		if !valid {
			return fmt.Errorf("bind_token contains invalid character %q (allowed: [A-Za-z0-9_-])", c)
		}
	}
	return nil
}

type bindSlot struct {
	payload   SnapshotPayload
	fulfilled bool
	expiresAt time.Time
	ch        chan struct{}
	closed    bool
}

func (s *bindSlot) closeChan() {
	if !s.closed {
		s.closed = true
		close(s.ch)
	}
}

// bindStore is a bounded, thread-safe, single-use rendezvous table for Connect Workspace handoffs.
type bindStore struct {
	mu          sync.Mutex
	slots       map[string]*bindSlot
	ttl         time.Duration
	maxCap      int
	minWait     time.Duration
	maxWait     time.Duration
	defaultWait time.Duration
	now         func() time.Time
}

func newBindStore() *bindStore {
	return &bindStore{
		slots:       make(map[string]*bindSlot),
		ttl:         bindDefaultTTL,
		maxCap:      bindMaxCapacity,
		minWait:     bindMinWait,
		maxWait:     bindMaxWait,
		defaultWait: bindDefaultWait,
		now:         time.Now,
	}
}

func (b *bindStore) purgeExpiredLocked(now time.Time) {
	for tok, slot := range b.slots {
		if !now.Before(slot.expiresAt) {
			slot.closeChan()
			delete(b.slots, tok)
		}
	}
}

func (b *bindStore) evictEarliestLocked() {
	var oldestTok string
	var oldestSlot *bindSlot
	for tok, slot := range b.slots {
		if oldestSlot == nil || slot.expiresAt.Before(oldestSlot.expiresAt) {
			oldestTok = tok
			oldestSlot = slot
		}
	}
	if oldestSlot != nil {
		oldestSlot.closeChan()
		delete(b.slots, oldestTok)
	}
}

func (b *bindStore) clampWait(d time.Duration) time.Duration {
	if d <= 0 {
		return b.defaultWait
	}
	if d < b.minWait {
		return b.minWait
	}
	if d > b.maxWait {
		return b.maxWait
	}
	return d
}

// Fulfill stores a resolved SnapshotPayload for token and immediately wakes any waiter.
func (b *bindStore) Fulfill(token string, payload SnapshotPayload) error {
	if err := ValidateBindToken(token); err != nil {
		return err
	}

	b.mu.Lock()
	defer b.mu.Unlock()

	now := b.now()
	b.purgeExpiredLocked(now)

	if slot, ok := b.slots[token]; ok {
		slot.payload = payload
		slot.fulfilled = true
		slot.expiresAt = now.Add(b.ttl)
		slot.closeChan()
		return nil
	}

	if len(b.slots) >= b.maxCap {
		b.evictEarliestLocked()
	}

	ch := make(chan struct{})
	close(ch)
	b.slots[token] = &bindSlot{
		payload:   payload,
		fulfilled: true,
		expiresAt: now.Add(b.ttl),
		ch:        ch,
		closed:    true,
	}
	return nil
}

// Wait blocks until token is fulfilled, maxWait elapses, or ctx is canceled.
// On first successful pickup, the slot is deleted (strictly single-use).
func (b *bindStore) Wait(ctx context.Context, token string, maxWait time.Duration) (SnapshotPayload, bool, error) {
	if err := ValidateBindToken(token); err != nil {
		return SnapshotPayload{}, false, err
	}
	waitDur := b.clampWait(maxWait)

	b.mu.Lock()
	now := b.now()
	b.purgeExpiredLocked(now)

	if slot, ok := b.slots[token]; ok && slot.fulfilled {
		payload := slot.payload
		delete(b.slots, token)
		b.mu.Unlock()
		return payload, true, nil
	}

	slot, ok := b.slots[token]
	if !ok {
		if len(b.slots) >= b.maxCap {
			b.evictEarliestLocked()
		}
		slot = &bindSlot{
			expiresAt: now.Add(b.ttl),
			ch:        make(chan struct{}),
		}
		b.slots[token] = slot
	}
	ch := slot.ch
	b.mu.Unlock()

	timer := time.NewTimer(waitDur)
	defer timer.Stop()

	select {
	case <-ch:
		b.mu.Lock()
		defer b.mu.Unlock()
		cur, exists := b.slots[token]
		if exists && cur == slot && cur.fulfilled {
			payload := cur.payload
			delete(b.slots, token)
			return payload, true, nil
		}
		return SnapshotPayload{}, false, nil

	case <-timer.C:
		b.mu.Lock()
		defer b.mu.Unlock()
		cur, exists := b.slots[token]
		if exists && cur == slot {
			if cur.fulfilled {
				payload := cur.payload
				delete(b.slots, token)
				return payload, true, nil
			}
			delete(b.slots, token)
		}
		return SnapshotPayload{}, false, nil

	case <-ctx.Done():
		b.mu.Lock()
		if cur, exists := b.slots[token]; exists && cur == slot && !cur.fulfilled {
			delete(b.slots, token)
		}
		b.mu.Unlock()
		return SnapshotPayload{}, false, ctx.Err()
	}
}
