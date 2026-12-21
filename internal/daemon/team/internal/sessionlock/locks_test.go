package sessionlock

import (
	"testing"
	"testing/synctest"
	"time"
)

func TestSessionLocksIsolateBindingsAndRejectStaleReads(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var locks Locks
		a := SessionKey("one", "a")
		if locks.Try(a, time.Time{}) != nil {
			t.Fatal("admitted before recovery")
		}
		locks.Open()
		defer locks.Pause()
		start := time.Now()
		first := locks.Try(SessionKey("", "a"), start)
		if first == nil {
			t.Fatal("first reservation failed")
		}
		first.BindSpace("one")
		for _, other := range []Key{a, SessionKey("two", "a"), ProjectKey("one")} {
			if lock := locks.Try(other, start); lock != nil {
				lock.ReleaseSession()
				t.Error("conflict admitted")
			}
		}
		for _, other := range []Key{LogicalKey("one"), SessionKey("one", "b"), ProjectKey("two")} {
			lock := locks.Try(other, start)
			if lock == nil {
				t.Error("unrelated session blocked")
				continue
			}
			lock.ReleaseSession()
		}
		time.Sleep(time.Millisecond)
		first.ReleaseSession()
		locks.ForgetBefore(start)
		for _, key := range []Key{a, ProjectKey("one")} {
			if lock := locks.Try(key, start); lock != nil {
				lock.ReleaseSession()
				t.Error("stale snapshot admitted")
			}
		}
		other := locks.Try(SessionKey("one", "c"), start)
		if other == nil {
			t.Fatal("unrelated snapshot invalidated")
		}
		other.ReleaseSession()
		fresh := locks.Try(a, time.Now())
		if fresh == nil {
			t.Fatal("fresh snapshot rejected")
		}
		fresh.ReleaseSession()
	})
}

func TestSessionLocksHandoffAndDrain(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var locks Locks
		locks.Open()
		logical, physical := LogicalKey("one"), SessionKey("one", "a")
		barrier := locks.Try(ProjectKey("one"), time.Time{})
		if barrier == nil {
			t.Fatal("recovery not admitted")
		}
		if locks.Try(logical, time.Time{}) != nil {
			t.Fatal("input raced recovery")
		}
		held := barrier.Split([]Key{logical, physical})
		if held[logical] == nil || held[physical] == nil {
			t.Fatal("recovery did not reserve both sessions")
		}
		waiting := make(chan *Lock, 1)
		go func() { waiting <- locks.Acquire(t.Context(), physical) }()
		synctest.Wait()
		done := make(chan struct{})
		go func() { locks.Pause(); close(done) }()
		synctest.Wait()
		if locks.Try(LogicalKey("other"), time.Time{}) != nil {
			t.Fatal("admitted during pause")
		}
		held[physical].ReleaseSession()
		if <-waiting != nil {
			t.Fatal("old waiter crossed generation")
		}
		synctest.Wait()
		select {
		case <-done:
			t.Fatal("pause returned before last release")
		default:
		}
		held[logical].ReleaseSession()
		<-done
		if !locks.Open() || locks.Open() {
			t.Fatal("expected one new generation")
		}
	})
}

func TestRoleReservationsShareAgentAdmission(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var locks Locks
		role := &locks
		if role.TrySession("space", "id") != nil {
			t.Fatal("role admitted before the first snapshot")
		}
		locks.Open()
		held := role.TrySession("", "id")
		if held == nil {
			t.Fatal("missing reservation")
		}
		held.BindSpace("space")
		if role.TrySession("other", "id") != nil {
			t.Fatal("same physical session admitted from another project")
		}
		if locks.Try(ProjectKey("space"), time.Time{}) != nil {
			t.Fatal("recovery raced a role operation")
		}
		wait := make(chan *Lock, 1)
		go func() { wait <- role.AcquireSession(t.Context(), "space", "id") }()
		synctest.Wait()
		done := make(chan struct{})
		go func() { locks.Pause(); close(done) }()
		synctest.Wait()
		held.ReleaseSession()
		<-done
		locks.Open()
		defer locks.Pause()
		if lock := <-wait; lock != nil {
			lock.ReleaseSession()
			t.Fatal("waiter crossed the server generation")
		}
		if lock := role.TrySession("space", "id"); lock == nil {
			t.Fatal("new generation did not reopen the session")
		} else {
			lock.ReleaseSession()
		}
	})
}
