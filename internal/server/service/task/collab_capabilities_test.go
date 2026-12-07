package task

import (
	"path/filepath"
	"testing"

	"connie/internal/server/dal"
	"connie/internal/server/model"
	"connie/internal/server/service/internal/collab"
)

func TestWakeupCapabilityNormalization(t *testing.T) {
	root := t.TempDir()
	db, _, _, _, err := dal.Open(filepath.Join(root, "server.db"), filepath.Join(root, "artifacts"), filepath.Join(root, "images"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	tx, err := db.BeginTx(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if err := dal.InitializeCollab(tx); err != nil {
		t.Fatal(err)
	}
	for _, scenario := range []struct {
		name    string
		on      bool
		support any
		want    bool
	}{
		{"both enabled", true, true, true},
		{"server disabled", false, true, false},
		{"old daemon", true, nil, false},
		{"daemon disabled", true, false, false},
	} {
		t.Run(scenario.name, func(t *testing.T) {
			caps := model.Object{"tools": []any{"codex"}, "http_fallback": false}
			if scenario.support != nil {
				caps["ws_wakeup"] = scenario.support
			}
			request := &Request{State: &collab.State{
				Tx: tx, WakeupEnabled: scenario.on,
				CollabInput: &model.CollabInput{
					Route: model.Route{Path: "daemons/:daemon/capabilities"},
					Auth:  model.Object{"daemon_id": "daemon-a"},
					Body:  model.Object{"capabilities": caps},
				},
			}}
			result, err := request.Control()
			if err != nil || result["ws_wakeup"] != scenario.want || result["http_fallback"] != true {
				t.Fatalf("capability response: %v, %v", result, err)
			}
			stored, err := dal.CollabGet(tx, dal.Daemons, "daemon-a")
			if err != nil || stored["ws_wakeup"] != scenario.want || stored["http_fallback"] != true {
				t.Fatalf("stored capabilities: %v, %v", stored, err)
			}
			if err := dal.ResetDaemonWakeupCapabilities(tx); err != nil {
				t.Fatal(err)
			}
			stored, err = dal.CollabGet(tx, dal.Daemons, "daemon-a")
			if err != nil || stored["ws_wakeup"] != false || stored["http_fallback"] != true {
				t.Fatalf("capabilities after restart: %v, %v", stored, err)
			}
		})
	}
}
