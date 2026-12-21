// Package sessionlock serializes access to physical sessions and pending execution slots.
package sessionlock

import (
	"context"
	"sync"
	"time"
)

// Key identifies a local execution slot. A logical slot can be reserved
// before the host assigns a physical session ID.
type Key struct {
	space, id string
}

func LogicalKey(space string) Key          { return Key{space, "logical"} }
func SessionKey(space, session string) Key { return Key{space, "session:" + session} }
func SpawnKey(space, spawn string) Key     { return Key{space, "spawn:" + spawn} }
func ProjectKey(space string) Key          { return Key{space: space} }

func conflicts(k, other Key) bool {
	if k.id == "" || other.id == "" {
		// A CLI registration may not know its project yet.
		return k.space == "" || other.space == "" || k.space == other.space
	}
	if k.id == "logical" {
		return k == other
	}
	// A physical session cannot be attached to two projects concurrently.
	return k.id == other.id
}

// Locks arbitrates physical and logical slots under the same project barrier.
// Never hold mu during host calls or network I/O.
type Locks struct {
	mu         sync.Mutex
	active     map[Key]chan struct{}
	last       map[Key]time.Time
	generation uint64
	jobs       sync.WaitGroup
}

type Lock struct {
	locks *Locks
	key   Key
	done  chan struct{}
}

// Open is called by the single feed reader after a complete snapshot.
func (s *Locks) Open() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.active != nil {
		return false
	}
	s.active = make(map[Key]chan struct{})
	s.last = make(map[Key]time.Time)
	return true
}

func (s *Locks) Pause() {
	s.mu.Lock()
	s.active = nil
	s.generation++
	s.mu.Unlock()
	s.jobs.Wait()
}

// Only the feed reader advances the oldest snapshot still eligible for admission.
func (s *Locks) ForgetBefore(since time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for key, at := range s.last {
		if at.Before(since) {
			delete(s.last, key)
		}
	}
}

func (s *Locks) Try(key Key, since time.Time) *Lock {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !since.IsZero() {
		for prev, at := range s.last {
			if at.After(since) && conflicts(key, prev) {
				return nil
			}
		}
	}
	lock, _ := s.try(key)
	return lock
}

// Acquire waits for a conflicting session without crossing a server generation.
func (s *Locks) Acquire(ctx context.Context, key Key) *Lock {
	s.mu.Lock()
	generation := s.generation
	for ctx.Err() == nil && generation == s.generation {
		lock, busy := s.try(key)
		s.mu.Unlock()
		if busy == nil {
			return lock
		}
		select {
		case <-ctx.Done():
			return nil
		case <-busy:
		}
		s.mu.Lock()
	}
	s.mu.Unlock()
	return nil
}

func (s *Locks) try(key Key) (*Lock, <-chan struct{}) {
	if s.active == nil {
		return nil, nil
	}
	for other, done := range s.active {
		if conflicts(key, other) {
			return nil, done
		}
	}
	s.active[key] = make(chan struct{})
	s.jobs.Add(1)
	return &Lock{s, key, s.active[key]}, nil
}

// BindSpace narrows a CLI reservation after reading a binding whose project
// was omitted from the request. The session stays reserved throughout.
func (l *Lock) BindSpace(space string) {
	if space == "" || l.key.space != "" || l.key.id == "" {
		return
	}
	s := l.locks
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.active != nil {
		delete(s.active, l.key)
		l.key.space = space
		s.active[l.key] = l.done
	}
}

func (l *Lock) ReleaseSession() {
	s := l.locks
	s.mu.Lock()
	defer s.mu.Unlock()
	l.release()
}

func (l *Lock) release() {
	s := l.locks
	if s.active != nil {
		delete(s.active, l.key)
		s.last[l.key] = time.Now()
	}
	close(l.done)
	s.jobs.Done()
}

// Split replaces a recovery barrier with independent session reservations
// without allowing a concurrent binding change between the two phases.
func (l *Lock) Split(keys []Key) map[Key]*Lock {
	s := l.locks
	s.mu.Lock()
	defer s.mu.Unlock()
	l.release()
	locks := make(map[Key]*Lock, len(keys))
	for _, key := range keys {
		if key.space == l.key.space && l.key.id == "" {
			locks[key], _ = s.try(key)
		}
	}
	return locks
}

func (s *Locks) TrySession(space, id string) *Lock {
	return s.Try(SessionKey(space, id), time.Time{})
}

func (s *Locks) AcquireSession(ctx context.Context, space, id string) *Lock {
	return s.Acquire(ctx, SessionKey(space, id))
}
