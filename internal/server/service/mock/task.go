package mock

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"time"

	"connie/internal/pkg/wirejson"
	mockdal "connie/internal/server/dal/mock"
	"connie/internal/server/model"
)

type Config struct {
	Sources    map[string]model.Source
	Seeds      map[string]model.Seed
	Media      map[string]bool
	Registered func(executor, agent string) bool
	TTL        time.Duration
}

type Service struct {
	Config    Config
	Router    Router
	Sender    Sender
	Now       func() time.Time
	Artifacts ArtifactStore
}

func (s *Service) Ingress(tx *sql.Tx, e model.Envelope, didExpire *bool, fillLink func(task *Task)) (TaskView, error) {
	p := e.Payload
	if e.Type == "dispatch" && model.DispatchHash(p) != wirejson.Str(p, "content_hash") {
		return TaskView{}, model.InvalidHash
	}
	id := wirejson.Str(p, "task_id")
	t, err := LoadTask(tx, id)
	if errors.Is(err, model.NotFound) && e.Type == "dispatch" {
		return s.createTask(tx, e)
	}
	if err != nil {
		return TaskView{}, err
	}

	if e.Type == "dispatch" {
		resolved, ok := s.Config.Sources[wirejson.Str(wirejson.Obj(p, "source"), "message_ref")]
		if !ok || resolved.MessageRef != t.Source.MessageRef ||
			resolved.Initiator != wirejson.Str(p, "initiator") || resolved.AuthorizationRef != wirejson.Str(p, "authorization_ref") {
			return TaskView{}, model.Forbidden
		}
	}
	if wirejson.Str(p, "content_hash") != t.Source.ContentHash {
		return TaskView{}, model.HashConflict
	}
	if !wirejson.Same(wirejson.Obj(p, "target"), t.Target()) {
		return TaskView{}, model.Forbidden
	}
	active, ok := s.Config.Sources[t.Source.MessageRef]
	if !ok || !wirejson.Same(active, t.Source) || !s.Config.Registered(wirejson.Str(t.Target(), "executor_id"), wirejson.Str(t.Target(), "agent_id")) {
		return TaskView{}, model.Forbidden
	}
	if e.Type != "cancel_request" && !active.Matches(p) {
		return TaskView{}, model.Forbidden
	}
	if e.Type == "cancel_request" && !active.AllowCancel {
		return TaskView{}, model.Forbidden
	}
	fillLink(t)
	now := s.Now().UnixMilli()
	*didExpire = t.Expire(now)
	if *didExpire {
		if err := SaveTask(tx, t); err != nil {
			return TaskView{}, err
		}
	}
	replay, err := t.Replay(e)
	if err != nil {
		return TaskView{}, err
	}
	if replay {
		return t.View, nil
	}
	switch e.Type {
	case "confirmation":
		gate := t.View.Confirmation
		if gate.ExpiresAt == nil {
			return TaskView{}, model.Conflict
		}
		if wirejson.Num(p, "expires_at") != *gate.ExpiresAt || wirejson.Str(p, "binding_hash") != *gate.BindingHash {
			return TaskView{}, model.Conflict
		}
		decision := wirejson.Str(p, "decision")
		if gate.State == "expired" {
			return TaskView{}, model.Expired
		}
		if gate.State != "pending" {
			if gate.State != decision {
				return TaskView{}, model.Conflict
			}
		} else {
			if t.View.CancelRequested {
				return TaskView{}, model.Conflict
			}
			t.View.Confirmation.State = decision
			t.Eligible = decision == "approve"
		}
	case "cancel_request":
		if t.Cancel == nil {
			t.Cancel = &e
			t.View.CancelRequested = true
		}
		// A pending gate stays visible as pending until expiry. The cancel
		// latch permanently prevents consuming the gate.
	}
	t.Record(e)
	if err := SaveTask(tx, t); err != nil {
		return TaskView{}, err
	}
	return t.View, nil
}

func (s *Service) createTask(tx *sql.Tx, e model.Envelope) (TaskView, error) {
	p := e.Payload
	target := wirejson.Obj(p, "target")
	id := wirejson.Str(p, "task_id")
	src, ok := s.Config.Sources[wirejson.Str(wirejson.Obj(p, "source"), "message_ref")]
	if !ok || !src.Matches(p) {
		return TaskView{}, model.Forbidden
	}

	// Global uniqueness applies across partitions. Only check for a collision;
	// no opposing partition state or task ID enters the fixture flow.
	collision, err := mockdal.TaskExists(tx, id, src.MessageRef)
	if err != nil {
		return TaskView{}, err
	}
	if collision {
		return TaskView{}, model.Conflict
	}

	// The contract preserves array order and repeated references in the hash;
	// the byte budget counts only distinct seed copies.
	inputs := map[string]model.Seed{}
	total := 0
	for _, v := range wirejson.List(p, "input_artifacts") {
		input := v.(model.Object)
		key := wirejson.Str(input, "artifact_id")
		item, ok := s.Config.Seeds[key]
		if !ok {
			return TaskView{}, model.NotReady
		}
		if item.Hash != wirejson.Str(input, "hash") {
			return TaskView{}, model.InvalidHash
		}
		if _, seen := inputs[key]; !seen {
			total += len(item.Bytes)
			if total > model.MaxTaskBytes {
				return TaskView{}, model.ClassifiedFailure{Err: model.TooLarge, Reason: "artifact_quota_exceeded"}
			}
			inputs[key] = item
		}
	}
	// Isolate an injected router from the trusted decoded snapshot.
	routedInput, err := model.DecodeEnvelope(wirejson.JSONBytes(e))
	if err != nil {
		return TaskView{}, err
	}
	srcInput := src
	srcInput.Target = append([]any(nil), src.Target...)
	routed, err := s.Router.Route(routedInput, srcInput)
	if err != nil {
		return TaskView{}, err
	}
	if !wirejson.Same(routed, e) {
		return TaskView{}, model.Forbidden
	}

	t := Task{
		View:   TaskView{Dispatch: e, Confirmation: model.ConfirmationView{State: "none"}, Reply: ReplyView{State: "none", ReplyRef: src.ReplyRef}},
		Source: src, Eligible: !src.ConfirmationRequired, Dedup: map[string]map[string]model.Envelope{},
	}
	t.Record(e)
	if err := mockdal.CreateTask(tx, id, src.MessageRef, wirejson.Str(target, "executor_id"), wirejson.Str(target, "agent_id"), wirejson.JSONBytes(t)); err != nil {
		return TaskView{}, err
	}
	for key, input := range inputs {
		if err := s.Artifacts.PublishSeed(tx, id, key, input); err != nil {
			return TaskView{}, err
		}
	}
	if src.ConfirmationRequired {
		exp := s.Now().Add(s.Config.TTL).UnixMilli()
		binding := model.ConfirmationHash(p, exp)
		t.View.Confirmation = model.ConfirmationView{State: "pending", ExpiresAt: &exp, BindingHash: &binding}
		if err := SaveTask(tx, &t); err != nil {
			return TaskView{}, err
		}
	}
	return t.View, nil
}

func Terminal(state string) bool {
	return state == "succeeded" || state == "failed" || state == "cancelled"
}

func (s *Service) Poll(tx *sql.Tx, executor, agent string) ([]model.Envelope, error) {
	rows, err := mockdal.TaskRows(tx, executor, agent)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []model.Envelope{}
	size := len(`{"messages":[]}`)
	add := func(e model.Envelope) bool {
		n := len(wirejson.JSONBytes(e))
		if len(out) > 0 {
			n++
			if size+n > model.MaxEnvelope {
				return false
			}
		}
		size += n
		out = append(out, e)
		return true
	}
	for rows.Next() {
		var raw []byte
		if err := rows.Scan(&raw); err != nil {
			return nil, err
		}
		var t Task
		if err := t.Unmarshal(raw); err != nil {
			return nil, err
		}
		if !t.Eligible {
			continue
		}
		if t.View.LastEventSeq == 0 && !add(t.View.Dispatch) {
			break
		}
		if t.Cancel != nil && !Terminal(t.State()) && !add(*t.Cancel) {
			break
		}
	}
	return out, rows.Err()
}

func (s *Service) Event(tx *sql.Tx, t *Task, e model.Envelope) error {
	p := e.Payload
	if wirejson.Str(p, "content_hash") != t.Source.ContentHash {
		return model.HashConflict
	}
	if !t.Eligible {
		return model.NotReady
	}
	replay, err := t.Replay(e)
	if err != nil {
		return err
	}
	if e.Type == "sync" {
		if err := t.checkSync(p); err != nil {
			return err
		}
		if replay {
			return nil
		}
		t.Record(e)
		return SaveTask(tx, t)
	}
	if replay {
		return nil
	}
	seq := wirejson.Num(p, "event_seq")
	if seq != t.View.LastEventSeq+1 {
		return model.Conflict
	}
	if err := t.Transition(e); err != nil {
		return err
	}
	if e.Type == "result" {
		checked := make(map[string]bool)
		for _, v := range wirejson.List(p, "artifact_ids") {
			id := v.(string)
			if checked[id] {
				continue
			}
			checked[id] = true
			a, err := mockdal.LoadArtifact(tx, wirejson.Str(p, "task_id"), id)
			if err != nil {
				return err
			}
			if a == nil || a.Key == "" {
				return model.NotReady
			}
			f, err := s.Artifacts.OpenVerified(a)
			if err != nil {
				return err
			}
			if err := f.Close(); err != nil {
				return err
			}
		}
		if s.Sender == nil {
			return model.Unavailable
		}
		toSend, err := model.DecodeEnvelope(wirejson.JSONBytes(e))
		if err != nil {
			return err
		}
		src := t.Source
		src.Target = append([]any(nil), src.Target...)
		outcome := s.Sender.Outcome(src, toSend)
		if outcome != "sent" && outcome != "unknown" {
			return model.Unavailable
		}
		ref := wirejson.Str(p, "idempotency_key")
		t.View.Result = &e
		t.View.Reply.State = outcome
		t.View.Reply.ResultRef = &ref
	}
	t.View.LastEventSeq = seq
	t.Events = append(t.Events, e)
	t.Record(e)
	return SaveTask(tx, t)
}

func (t *Task) mappingMatches(thread, turn string) bool {
	expected := t.Thread
	if expected == "" {
		expected = wirejson.Str(t.Target(), "threadId")
	}
	return (thread == "" || expected == "" || thread == expected) && (turn == "" || t.Turn == "" || turn == t.Turn)
}

func (t *Task) Transition(e model.Envelope) error {
	p := e.Payload
	prior, next := t.State(), wirejson.Str(p, "execution_state")
	thread, turn, evidence := wirejson.Str(p, "threadId"), wirejson.Str(p, "turnId"), wirejson.Str(p, "evidence")
	if !t.mappingMatches(thread, turn) || t.View.Result != nil {
		return model.Conflict
	}
	switch {
	case prior == "":
		if next != "accepted" {
			return model.Conflict
		}
	case Terminal(prior):
		if e.Type != "result" || prior != next || evidence != t.Evidence || turn != t.Turn {
			return model.Conflict
		}
		last := t.Events[len(t.Events)-1].Payload
		if thread != wirejson.Str(last, "threadId") {
			return model.Conflict
		}
	default:
		if next == "accepted" {
			return model.Conflict
		}
	}
	switch evidence {
	case "start_revoked":
		if !t.View.CancelRequested || t.Turn != "" || (prior != "accepted" && !Terminal(prior)) {
			return model.Conflict
		}
	case "interrupted":
		if !t.View.CancelRequested {
			return model.Conflict
		}
	}
	if thread != "" {
		t.Thread = thread
	}
	if turn != "" {
		t.Turn = turn
	}
	t.Evidence = evidence
	t.View.ExecutionState = &next
	return nil
}

func (t *Task) checkSync(p model.Object) error {
	seq, ack := wirejson.Num(p, "event_seq"), wirejson.Num(p, "last_event_seq")
	waterline := t.View.LastEventSeq
	if ack > seq || ack > waterline {
		return model.Conflict
	}
	thread, turn, ref := wirejson.Str(p, "threadId"), wirejson.Str(p, "turnId"), wirejson.Str(p, "result_ref")
	state := wirejson.Str(p, "execution_state")
	if !t.mappingMatches(thread, turn) {
		return model.Conflict
	}
	if seq <= waterline {
		known := t.Events[seq-1].Payload
		if state != wirejson.Str(known, "execution_state") ||
			(thread != "" && thread != wirejson.Str(known, "threadId")) ||
			(turn != "" && turn != wirejson.Str(known, "turnId")) {
			return model.Conflict
		}
	}
	if ref != "" {
		if t.View.Result == nil {
			if seq <= waterline {
				return model.Conflict
			}
		} else {
			known := t.View.Result.Payload
			if ref != wirejson.Str(known, "idempotency_key") || state != wirejson.Str(known, "execution_state") ||
				thread != wirejson.Str(known, "threadId") || turn != wirejson.Str(known, "turnId") || seq != wirejson.Num(known, "event_seq") {
				return model.Conflict
			}
		}
	}
	return nil
}
func (s *Service) Manifest(tx *sql.Tx, t *Task, e model.Envelope) error {
	p := e.Payload
	if wirejson.Str(p, "content_hash") != t.Source.ContentHash {
		return model.HashConflict
	}
	if !t.Eligible {
		return model.NotReady
	}
	if !s.Config.Media[wirejson.Str(p, "type")] {
		return model.UnsupportedMedia
	}
	if wirejson.Num(p, "size") > model.MaxArtifact {
		return model.ClassifiedFailure{Err: model.TooLarge, Reason: "artifact_size_limit"}
	}
	taskID, id := wirejson.Str(p, "task_id"), wirejson.Str(p, "artifact_id")
	a, err := mockdal.LoadArtifact(tx, taskID, id)
	if err != nil {
		return err
	}
	if a != nil && a.Hash != wirejson.Str(p, "hash") {
		return model.HashConflict
	}
	replay, err := t.Replay(e)
	if err != nil || replay {
		return err
	}
	if a != nil {
		if a.Size != wirejson.Num(p, "size") || a.Media != wirejson.Str(p, "type") || a.LocalRef != wirejson.Str(p, "local_ref") {
			return model.Conflict
		}
	} else {
		if Terminal(t.State()) && t.View.Result != nil {
			return model.Conflict
		}
		if err := mockdal.CreateManifest(tx, taskID, id, wirejson.Str(p, "hash"), wirejson.Num(p, "size"), wirejson.Str(p, "type"), wirejson.Str(p, "local_ref")); err != nil {
			return err
		}
	}
	t.Record(e)
	return SaveTask(tx, t)
}

func (s *Service) OwnedTask(tx *sql.Tx, id, executor string) (*Task, error) {
	t, err := LoadTask(tx, id)
	if err != nil {
		return nil, err
	}
	if executor != wirejson.Str(t.Target(), "executor_id") || !s.Config.Registered(executor, wirejson.Str(t.Target(), "agent_id")) {
		return nil, model.Forbidden
	}
	return t, nil
}

// Router receives only verified dispatches. Its output must preserve the envelope.
type Router interface {
	Route(envelope model.Envelope, source model.Source) (model.Envelope, error)
}

type MockRouter struct{}

func (MockRouter) Route(e model.Envelope, s model.Source) (model.Envelope, error) {
	if e.Type != "dispatch" || !s.Matches(e.Payload) {
		return model.Envelope{}, model.Forbidden
	}
	return e, nil
}

// Sender determines an in-transaction mock outcome. Implementations must be
// side-effect-free: the transaction can fail after this method returns.
type Sender interface {
	Outcome(source model.Source, result model.Envelope) string
}

type MockSender struct{}

func (MockSender) Outcome(source model.Source, result model.Envelope) string {
	return source.ReplyOutcome
}

type ReplyView struct {
	State     string  `json:"state"`
	ReplyRef  string  `json:"reply_ref"`
	ResultRef *string `json:"result_ref"`
}
type TaskView struct {
	Dispatch        model.Envelope         `json:"dispatch"`
	Confirmation    model.ConfirmationView `json:"confirmation"`
	CancelRequested bool                   `json:"cancel_requested"`
	ExecutionState  *string                `json:"execution_state"`
	LastEventSeq    int64                  `json:"last_event_seq"`
	Result          *model.Envelope        `json:"result"`
	Reply           ReplyView              `json:"reply"`
}
type Task struct {
	View         TaskView
	Source       model.Source
	Eligible     bool
	Cancel       *model.Envelope
	Thread, Turn string
	Evidence     string
	Events       []model.Envelope
	Dedup        map[string]map[string]model.Envelope
}

func (t *Task) State() string {
	if t.View.ExecutionState == nil {
		return ""
	}
	return *t.View.ExecutionState
}
func (t *Task) Target() model.Object { return wirejson.Obj(t.View.Dispatch.Payload, "target") }
func (t *Task) Expire(now int64) bool {
	gate := &t.View.Confirmation
	if gate.State != "pending" || now < *gate.ExpiresAt {
		return false
	}
	gate.State = "expired"
	return true
}
func (t *Task) Record(e model.Envelope) {
	byKey := t.Dedup[e.Type]
	if byKey == nil {
		byKey = map[string]model.Envelope{}
		t.Dedup[e.Type] = byKey
	}
	byKey[wirejson.Str(e.Payload, "idempotency_key")] = e
}
func (t *Task) Replay(e model.Envelope) (bool, error) {
	old, ok := t.Dedup[e.Type][wirejson.Str(e.Payload, "idempotency_key")]
	if ok && !wirejson.Same(old.Payload, e.Payload) {
		return false, model.Conflict
	}
	return ok, nil
}

func (t *Task) Unmarshal(raw []byte) error { return json.Unmarshal(raw, t) }

func LoadTask(tx *sql.Tx, id string) (*Task, error) {
	raw, err := mockdal.LoadTask(tx, id)
	if err != nil {
		return nil, err
	}
	var t Task
	if err := t.Unmarshal(raw); err != nil {
		return nil, fmt.Errorf("read task: %w", err)
	}
	return &t, nil
}

func SaveTask(tx *sql.Tx, t *Task) error {
	return mockdal.SaveTask(tx, wirejson.Str(t.View.Dispatch.Payload, "task_id"), wirejson.JSONBytes(t))
}

type ArtifactStore interface {
	Stage(reader io.Reader, expected model.Artifact) (string, error)
	Publish(tx *sql.Tx, taskID, id string, artifact *model.Artifact, key string) (bool, error)
	Remove(key string)
	OpenVerified(artifact *model.Artifact) (*os.File, error)
	PublishSeed(tx *sql.Tx, taskID, id string, input model.Seed) error
}

func (s *Service) Registered(executor, agent string) bool {
	return s.Config.Registered(executor, agent)
}

func (s *Service) ViewTask(tx *sql.Tx, id string, fillLink func(task *Task)) (TaskView, bool, error) {
	task, err := LoadTask(tx, id)
	if err != nil {
		return TaskView{}, false, err
	}
	fillLink(task)
	expired := task.Expire(s.Now().UnixMilli())
	if expired {
		err = SaveTask(tx, task)
	}
	return task.View, expired, err
}

func (s *Service) Artifact(tx *sql.Tx, taskID, artifactID, executor string, forUpload bool, fillLink func(task *Task)) (*model.Artifact, error) {
	task, err := s.OwnedTask(tx, taskID, executor)
	if err != nil {
		return nil, err
	}
	fillLink(task)
	if forUpload && !task.Eligible {
		return nil, model.NotReady
	}
	return mockdal.LoadArtifact(tx, taskID, artifactID)
}

func (s *Service) OpenArtifact(a *model.Artifact) (*os.File, error) {
	return s.Artifacts.OpenVerified(a)
}
func (s *Service) StageArtifact(r io.Reader, a model.Artifact) (string, error) {
	return s.Artifacts.Stage(r, a)
}
func (s *Service) PublishArtifact(tx *sql.Tx, taskID, artifactID string, a *model.Artifact, key string) (bool, error) {
	return s.Artifacts.Publish(tx, taskID, artifactID, a, key)
}
func (s *Service) DiscardArtifact(key string) {
	s.Artifacts.Remove(key)
}
