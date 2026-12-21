package managed

import (
	"context"
	"testing"
)

type recordingProfiles struct {
	Profiles
	calls int
}

func (p *recordingProfiles) Refresh(changed func()) { p.calls++; changed() }

func TestRefreshAgentsUsesOnlyManagedProfiles(t *testing.T) {
	updates := 0
	first, second := &recordingProfiles{}, &recordingProfiles{}
	all := []Profiles{nil, first, nil, second}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	changed := func() { updates++ }
	refreshAgents(ctx, all, changed)
	cancel()
	refreshAgents(ctx, all, changed)
	if updates != 2 || first.calls != 1 || second.calls != 1 {
		t.Fatalf("updates=%d first=%d second=%d", updates, first.calls, second.calls)
	}
}
