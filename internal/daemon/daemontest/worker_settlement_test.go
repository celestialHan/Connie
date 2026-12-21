package daemontest

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"
	"testing/synctest"
	"time"

	"connie/internal/daemon/store"
	"connie/internal/serverapi"
)

func TestIntegrationWorkerWithoutSummaryReleasesAfterServerSettlement(t *testing.T) {
	synctest.Test(t, checkWorkerWithoutSummaryReleasesAfterServerSettlement)
}

func checkWorkerWithoutSummaryReleasesAfterServerSettlement(t *testing.T) {
	f, h, dispatch, space := newWorkerFixture(t)
	d := f.Daemon
	for _, state := range []string{"succeeded", "failed", "cancelled"} {
		task := dispatch("task-" + state)
		if err := d.notify(t.Context()); err != nil || h.reserved != task {
			t.Fatalf("start %s: reserved=%s err=%v", state, h.reserved, err)
		}
		h.proof.State = state
		blockStop := true
		d.HTTP = HTTP(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			var event struct{ Kind string }
			if blockStop && r.URL.Path == serverapi.Route("claims", h.proof.Claim, "events") {
				if err := json.NewDecoder(r.Body).Decode(&event); err != nil || event.Kind != "stopped" {
					t.Errorf("unexpected event while stop blocked: %+v, %v", event, err)
				}
				blockStop = false
				w.WriteHeader(http.StatusServiceUnavailable)
				return
			}
			f.API.ServeHTTP(w, r)
		}))
		if err := d.hooks.facts.Save(h.proof); err != nil {
			t.Fatal(err)
		}
		synctest.Wait()
		if blockStop || h.reserved != task {
			t.Fatalf("release before stop ACK: reserved=%s", h.reserved)
		}
		conflict := h.proof
		conflict.Turn = "other"
		if err := d.hooks.facts.Save(conflict); err == nil {
			t.Fatal("conflicting terminal proof accepted")
		}
		d.HTTP = HTTP(f.API)
		r, _, err := d.Store.GetExecution(store.Queue, task)
		if err != nil || r.State != "stopped" {
			t.Fatalf("pending stop: %+v %v", r, err)
		}
		time.Sleep(time.Second)
		synctest.Wait()
		if err := d.notify(t.Context()); err != nil || h.reserved != "" {
			t.Fatalf("release %s: reserved=%s err=%v", state, h.reserved, err)
		}
		r, _, err = d.Store.GetExecution(store.Queue, task)
		if err != nil || r.State != "completed" {
			t.Fatalf("completed state: %+v %v", r, err)
		}
		var completion store.Completion
		if err := d.Store.Transaction(func(tx *store.Tx) error {
			_, err := tx.Get(store.Host, "completion:"+r.Claim, &completion)
			return err
		}); err != nil || !completion.Released || len(completion.Result) != 0 {
			t.Fatalf("completion: %+v, %v", completion, err)
		}
		var serverTask object
		if err := d.AsRole(t.Context(), "user-test", http.MethodGet, serverapi.Route("workbench", "spaces", space, "tasks", task), "", nil, &serverTask); err != nil || serverTask["task"].(map[string]any)["state"] != state {
			t.Fatalf("server settlement: %v, %v", serverTask, err)
		}
	}
	next := dispatch("task-after-terminal")
	if err := d.notify(t.Context()); err != nil || h.reserved != next || h.starts != 4 {
		t.Fatalf("next task: reserved=%s starts=%d err=%v", h.reserved, h.starts, err)
	}
}

func TestIntegrationWorkerResultAfterProgressAndLostAcknowledgement(t *testing.T) {
	synctest.Test(t, checkWorkerResultAfterProgressAndLostAcknowledgement)
}

func checkWorkerResultAfterProgressAndLostAcknowledgement(t *testing.T) {
	f, h, dispatch, space := newWorkerFixture(t)
	d := f.Daemon
	task := dispatch("first-result-task")
	if err := d.notify(t.Context()); err != nil || h.reserved != task {
		t.Fatalf("start: reserved=%s err=%v", h.reserved, err)
	}
	path := serverapi.Route("spaces", space, "tasks", task, "reports")
	grant, turn := h.proof.Credential, h.proof.Turn
	f.restartServer()
	if err := d.notify(t.Context()); err != nil || h.starts != 1 || h.proof.Turn != turn || h.reserved != task {
		t.Fatalf("restart disturbed active Worker: starts=%d reserved=%s err=%v", h.starts, h.reserved, err)
	}
	f.Post(grant, path, "task-progress", object{"seq": 1, "kind": "progress", "summary": "working"})
	var fault *serverapi.HTTPError
	err := d.AsRole(t.Context(), h.proof.Credential, http.MethodPost, path, "progress-without-seq", object{"kind": "progress"}, nil)
	if !errors.As(err, &fault) || fault.Status != 400 {
		t.Fatalf("progress accepted without a sequence: %v", err)
	}
	next := dispatch("second-result-task")
	h.proof.State, h.proof.Summary = "succeeded", "final answer"
	attempts := 0
	lostAckChecked := make(chan struct{})
	d.HTTP = HTTP(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != path {
			f.API.ServeHTTP(w, r)
			return
		}
		// Advancing the fake clock alone does not synchronize the retry with the assertions.
		if attempts > 0 {
			select {
			case <-lostAckChecked:
			default:
				t.Error("result retried before the retry delay")
				w.WriteHeader(http.StatusServiceUnavailable)
				return
			}
		}
		attempts++
		res := httptest.NewRecorder()
		f.API.ServeHTTP(res, r)
		var ack struct {
			LastSeq int64 `json:"last_seq"`
		}
		if err := json.Unmarshal(res.Body.Bytes(), &ack); err != nil || res.Code != 200 || ack.LastSeq != 2 {
			t.Errorf("result attempt %d: HTTP %d %s, %v", attempts, res.Code, res.Body, err)
		}
		if attempts == 1 {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		w.WriteHeader(res.Code)
		_, _ = w.Write(res.Body.Bytes())
	}))
	if err := d.hooks.facts.Save(h.proof); err != nil {
		t.Fatal(err)
	}
	synctest.Wait()
	if attempts != 1 || h.reserved != task {
		t.Fatalf("lost result ACK: attempts=%d reserved=%s", attempts, h.reserved)
	}
	close(lostAckChecked)
	time.Sleep(2 * time.Second)
	synctest.Wait()
	if err := d.notify(t.Context()); err != nil || attempts != 2 || h.reserved != next || h.starts != 2 {
		t.Fatalf("retry: attempts=%d reserved=%s starts=%d err=%v", attempts, h.reserved, h.starts, err)
	}
	var got struct {
		Result struct{ Summary string }
	}
	if err := d.AsRole(t.Context(), "user-test", http.MethodGet, serverapi.Route("workbench", "spaces", space, "tasks", task), "", nil, &got); err != nil || got.Result.Summary != "final answer" {
		t.Fatalf("stored task result: %+v, %v", got, err)
	}

	// A Daemon upgraded before its Server still supports the old report format.
	path = serverapi.Route("spaces", space, "tasks", next, "reports")
	h.proof.State, h.proof.Summary = "succeeded", "legacy result"
	var sequences []int
	d.HTTP = HTTP(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == path {
			var report struct{ Seq int }
			raw, err := io.ReadAll(r.Body)
			if err != nil || json.Unmarshal(raw, &report) != nil {
				t.Error("invalid result request")
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			sequences = append(sequences, report.Seq)
			if report.Seq == 0 {
				w.WriteHeader(http.StatusBadRequest)
				_, _ = w.Write([]byte(`{"code":"invalid_request"}`))
				return
			}
			r.Body = io.NopCloser(bytes.NewReader(raw))
		}
		f.API.ServeHTTP(w, r)
	}))
	if err := d.hooks.facts.Save(h.proof); err != nil {
		t.Fatal(err)
	}
	synctest.Wait()
	if h.reserved != "" || !slices.Equal(sequences, []int{0, 1}) {
		t.Fatalf("legacy release after stop ACK: sequences=%v reserved=%s", sequences, h.reserved)
	}
}

func TestIntegrationRestartSettlesDurableProofWithoutCompletionCallback(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f, h, dispatch, space := newWorkerFixture(t)
		d := f.Daemon
		task := dispatch("crash-after-proof")
		if err := d.notify(t.Context()); err != nil || h.starts != 1 {
			t.Fatalf("start: %d, %v", h.starts, err)
		}
		// Persist just the host fact, stopping before the in-memory Submit.
		proof := h.proof
		proof.State = "succeeded"
		if err := (store.HostFacts{DB: d.Store}).Save(proof); err != nil {
			t.Fatal(err)
		}
		d.stop()
		synctest.Wait()
		restarted := newTestEngine(t, d.Home, d.Store, d.HTTP, nil)
		if err := restarted.notify(t.Context()); err != nil {
			t.Fatal(err)
		}
		row, found, err := d.Store.GetExecution(store.Queue, task)
		if err != nil || !found || row.State != "completed" || row.Claim != proof.Claim || row.Turn != proof.Turn {
			t.Fatalf("original turn not settled: %+v, %v", row, err)
		}
		var view struct{ Task object }
		if err := restarted.AsRole(t.Context(), "user-test", http.MethodGet, serverapi.Route("workbench", "spaces", space, "tasks", task), "", nil, &view); err != nil || view.Task["state"] != "succeeded" {
			t.Fatalf("server settlement: %+v, %v", view, err)
		}
	})
}
