package shared

import (
	"maps"
	"sync"
	"time"
)

// Retries wakes the feed for a single uncertain execution. The timer never
// probes a host or starts an execution on its own.
type Retries struct {
	mu      sync.Mutex
	pending map[string]map[string]*Retry
	Resync  func()
}

type Retry struct {
	timer *time.Timer
	delay time.Duration
}

func (q *Retries) Reset() {
	q.mu.Lock()
	defer q.mu.Unlock()
	for _, jobs := range q.pending {
		for _, job := range jobs {
			job.stop()
		}
	}
	q.pending = nil
}

func (j *Retry) stop() {
	if j != nil && j.timer != nil {
		j.timer.Stop()
	}
}

// Snapshot returns immutable tickets. An exit while a probe is running replaces
// its ticket and must survive the acknowledgement of the older observation.
func (q *Retries) Snapshot() map[string]map[string]*Retry {
	q.mu.Lock()
	defer q.mu.Unlock()
	due := make(map[string]map[string]*Retry)
	for space, jobs := range q.pending {
		due[space] = maps.Clone(jobs)
	}
	return due
}

func (j *Retry) Ready() bool { return j != nil && j.timer == nil }

func (q *Retries) Done(space, claim string, job *Retry) {
	if job == nil {
		return
	}
	q.mu.Lock()
	defer q.mu.Unlock()
	jobs := q.pending[space]
	if jobs[claim] == job {
		job.stop()
		delete(jobs, claim)
		if len(jobs) == 0 {
			delete(q.pending, space)
		}
	}
}

func (q *Retries) Lost(space, claim string) {
	if q == nil || space == "" || claim == "" {
		return
	}
	q.Mark(space, claim)
	if q.Resync != nil {
		q.Resync()
	}
}

// Mark records an attempt before the claim request. The Server can accept
// and finish the work before the next snapshot, even if the response is lost.
func (q *Retries) Mark(space, claim string) {
	if q == nil || space == "" || claim == "" {
		return
	}
	q.mu.Lock()
	defer q.mu.Unlock()
	jobs := q.jobs(space)
	jobs[claim].stop()
	jobs[claim] = &Retry{}
}

func (q *Retries) jobs(space string) map[string]*Retry {
	if q.pending == nil {
		q.pending = make(map[string]map[string]*Retry)
	}
	if q.pending[space] == nil {
		q.pending[space] = make(map[string]*Retry)
	}
	return q.pending[space]
}

// Backoff captures the current request before probing. A concurrent exit
// always takes precedence over a delayed retry from that probe.
func (q *Retries) Backoff(space, claim string) func() {
	if q == nil || claim == "" {
		return func() {}
	}
	q.mu.Lock()
	previous := q.pending[space][claim]
	q.mu.Unlock()
	return func() {
		q.mu.Lock()
		defer q.mu.Unlock()
		if q.pending[space][claim] != previous {
			return
		}
		jobs := q.jobs(space)
		delay := 10 * time.Second
		if old := jobs[claim]; old != nil {
			old.stop()
			delay = min(time.Minute, max(delay, old.delay*2))
		}
		job := &Retry{delay: delay}
		jobs[claim] = job
		job.timer = time.AfterFunc(delay, func() {
			q.mu.Lock()
			current := q.pending[space][claim] == job
			if current {
				q.pending[space][claim] = &Retry{delay: delay}
			}
			q.mu.Unlock()
			if current && q.Resync != nil {
				q.Resync()
			}
		})
	}
}
