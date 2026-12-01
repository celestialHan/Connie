package daemon

import (
	"testing"
	"time"
)

func TestPresenceRetryDelayIsBounded(t *testing.T) {
	for attempt := range 12 {
		base := min(30*time.Second, time.Second<<attempt)
		lower := max(time.Second, base*4/5)
		upper := min(30*time.Second, base*6/5)
		for range 20 {
			if delay := presenceRetryDelay(attempt); delay < lower || delay > upper {
				t.Fatalf("attempt %d: delay %v outside [%v, %v]", attempt, delay, lower, upper)
			}
		}
	}
}
