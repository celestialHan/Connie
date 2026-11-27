package host

import (
	"context"
	"encoding/json"
	"errors"
	"regexp"
	"time"

	"connie/server/internal/codexrpc"
)

var ErrBusy = errors.New("host input is busy")
var nativeID = regexp.MustCompile(`^[A-Za-z0-9_-]{1,100}$`)

type ToolHandler func(context.Context, Evidence, string, string, string, map[string]string) (any, error)

type Facts interface {
	Save(Evidence) error
	Load(string) (Evidence, error)
}

var toolKeys = map[string][]string{
	"space": {}, "workers": {}, "log": {}, "spawn": {"role", "cwd", "tool", "reason"},
	"dispatch": {"worker", "instruction"}, "steer": {"task", "instruction"}, "cancel": {"task", "reason"},
	"reply": {"message", "text"}, "finish": {"summary"},
}
var workerToolKeys = map[string][]string{"context": {}, "ask": {"text"}, "report": {"summary"}, "workspace_list": {}}

func specs(tools map[string][]string) []map[string]any {
	out := make([]map[string]any, 0, len(tools))
	for name, fields := range tools {
		properties := make(map[string]any, len(fields))
		for _, field := range fields {
			properties[field] = map[string]string{"type": "string"}
		}
		out = append(out, map[string]any{"name": name, "description": "Connie " + name, "deferLoading": false,
			"inputSchema": map[string]any{"type": "object", "required": fields, "properties": properties, "additionalProperties": false}})
	}
	return out
}

func (r *Runtime) Configure(tools ToolHandler, facts Facts) { r.tools, r.store = tools, facts }

func (r *Runtime) openBinding(ctx context.Context, b *binding, cwd, role string) (Evidence, error) {
	keys := toolKeys
	instruction := "You are the Connie Router. Use Connie coordination tools to read the space and coordinate work."
	if role == "worker" {
		keys = workerToolKeys
		instruction = "You are a Connie Worker. Work within the task scope and call report with a short summary before ending a delegated turn."
	}
	rpc, err := r.open(ctx, cwd,
		func(ctx context.Context, method string, raw json.RawMessage) (any, error) {
			return r.tool(ctx, b, keys, method, raw)
		},
		func(method string, raw json.RawMessage) { r.notification(b, method, raw) })
	if err != nil {
		return Evidence{}, err
	}
	success := false
	defer func() {
		if !success {
			rpc.Close()
		}
	}()
	r.mu.Lock()
	if b.closed {
		r.mu.Unlock()
		return Evidence{}, ErrUnavailable
	}
	// Close can now cancel this RPC even while thread/start is outstanding.
	b.rpc = rpc
	r.mu.Unlock()

	params := map[string]any{"dynamicTools": specs(keys), "developerInstructions": instruction}
	thread, err := newNativeThread(ctx, rpc, cwd, params)
	if err != nil {
		return Evidence{}, err
	}

	r.mu.Lock()
	if b.closed {
		r.mu.Unlock()
		return Evidence{}, ErrUnavailable
	}
	b.proof.Thread, b.proof.Source, b.proof.State = thread, "codex_rpc", "running"
	b.proof.Verified, b.proof.Owned = true, true
	proof := b.proof
	r.mu.Unlock()
	success = true
	go func() {
		<-rpc.Done()
		r.closeBinding(b)
	}()
	return proof, nil
}

func newNativeThread(ctx context.Context, rpc *codexrpc.Client, cwd string, params map[string]any) (string, error) {
	var response struct {
		Thread              struct{ ID string }
		CWD, ApprovalPolicy string
		Sandbox             struct {
			Type          string
			NetworkAccess bool
		}
	}
	params["cwd"], params["sandbox"], params["approvalPolicy"], params["environments"] = cwd, "read-only", "never", []string{}
	if err := rpc.Call(ctx, "thread/start", params, &response); err != nil {
		return "", err
	}
	if !nativeID.MatchString(response.Thread.ID) || response.CWD != cwd || response.ApprovalPolicy != "never" ||
		response.Sandbox.Type != "readOnly" || response.Sandbox.NetworkAccess {
		return "", ErrBinding
	}
	return response.Thread.ID, nil
}

func (r *Runtime) tool(ctx context.Context, b *binding, keys map[string][]string, method string, raw json.RawMessage) (any, error) {
	var call struct {
		ThreadID, TurnID, CallID, Tool string
		Arguments                      map[string]string
	}
	if method != "item/tool/call" || json.Unmarshal(raw, &call) != nil || !nativeID.MatchString(call.TurnID) || !nativeID.MatchString(call.CallID) {
		return nil, ErrBinding
	}
	fields, ok := keys[call.Tool]
	if !ok || len(fields) != len(call.Arguments) {
		return nil, ErrBinding
	}
	for _, field := range fields {
		if len(call.Arguments[field]) == 0 || len(call.Arguments[field]) > 16000 {
			return nil, ErrBinding
		}
	}
	r.mu.Lock()
	if b.interrupting || (!b.active && !b.startingTurn) || call.ThreadID != b.proof.Thread || b.proof.Turn != "" && call.TurnID != b.proof.Turn {
		r.mu.Unlock()
		return nil, ErrBinding
	}
	b.proof.Turn = call.TurnID
	proof, token := b.proof, b.token
	if call.Tool == "report" {
		if proof.Task == "" || b.summary != "" {
			r.mu.Unlock()
			return nil, ErrBinding
		}
		b.summary = call.Arguments["summary"]
		r.mu.Unlock()
		return toolResult("Summary queued for native completion."), nil
	}
	r.mu.Unlock()
	if r.tools == nil || token == "" {
		return nil, ErrUnavailable
	}
	result, err := r.tools(ctx, proof, token, call.CallID, call.Tool, call.Arguments)
	if err != nil {
		return nil, err
	}
	data, err := json.Marshal(result)
	if err != nil || len(data) > 24000 {
		return nil, ErrUnavailable
	}
	return toolResult(string(data)), nil
}

func toolResult(text string) any {
	return map[string]any{"success": true, "contentItems": []map[string]string{{"type": "inputText", "text": text}}}
}

func (r *Runtime) startTurn(ctx context.Context, b *binding, text string) (Evidence, error) {
	r.mu.Lock()
	if b.rpc == nil || !b.proof.Verified || b.retired || b.active || b.startingTurn {
		r.mu.Unlock()
		return Evidence{}, ErrBusy
	}
	rpc, thread := b.rpc, b.proof.Thread
	b.startingTurn = true
	b.interrupting = false
	b.proof.Turn, b.terminalTurn, b.terminalState, b.summary = "", "", "", ""
	r.mu.Unlock()
	var response struct{ Turn struct{ ID string } }
	err := rpc.Call(ctx, "turn/start", map[string]any{"threadId": thread, "input": textInput(text)}, &response)
	r.mu.Lock()
	defer r.mu.Unlock()
	b.startingTurn = false
	if err != nil || !b.proof.Verified || !nativeID.MatchString(response.Turn.ID) || b.proof.Turn != "" && b.proof.Turn != response.Turn.ID {
		if !errors.Is(err, codexrpc.ErrRejected) && !errors.Is(err, codexrpc.ErrBeforeSend) {
			rpc.Close()
		}
		if err == nil {
			err = ErrBinding
		}
		return Evidence{}, err
	}
	b.proof.Turn, b.proof.State = response.Turn.ID, "running"
	b.active = true
	started := b.proof
	if b.terminalTurn == response.Turn.ID {
		r.complete(b, b.terminalState)
	} else {
		// The watchdog closes an ambiguous connection if the native transport will
		// no longer accept an interrupt. Only a matching terminal frame stops a task.
		b.deadline = time.AfterFunc(10*time.Minute, func() {
			r.mu.Lock()
			same := b.active && b.proof.Thread == thread && b.proof.Turn == response.Turn.ID
			r.mu.Unlock()
			if !same {
				return
			}
			ctx, cancel := context.WithTimeout(r.ctx, 5*time.Second)
			defer cancel()
			if rpc.Call(ctx, "turn/interrupt", map[string]string{"threadId": thread, "turnId": response.Turn.ID}, nil) != nil {
				rpc.Close()
			}
		})
	}
	return started, nil
}

func (r *Runtime) notification(b *binding, method string, raw json.RawMessage) {
	var event struct {
		ThreadID, TurnID, Delta string
		Turn                    struct{ ID, Status string }
	}
	if json.Unmarshal(raw, &event) != nil {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if b.proof.Thread != event.ThreadID || (!b.active && !b.startingTurn) {
		return
	}
	if method == "item/agentMessage/delta" && b.terminal != nil && (b.proof.Turn == "" || b.proof.Turn == event.TurnID) {
		b.terminal.send(event.Delta)
	}
	if method != "turn/completed" || !nativeID.MatchString(event.Turn.ID) || b.proof.Turn != "" && b.proof.Turn != event.Turn.ID {
		return
	}
	state := map[string]string{"completed": "succeeded", "failed": "failed", "interrupted": "cancelled"}[event.Turn.Status]
	if state == "" {
		return
	}
	if b.startingTurn {
		b.terminalTurn, b.terminalState = event.Turn.ID, state
		return
	}
	r.complete(b, state)
}

// complete runs under the host mutex. A receipt is tied to the previously
// acknowledged thread and turn, and is durable before it becomes observable.
func (r *Runtime) complete(b *binding, state string) {
	b.active = false
	if b.retired {
		r.closeBindingLocked(b)
		return
	}
	if b.deadline != nil {
		b.deadline.Stop()
		b.deadline = nil
	}
	if b.proof.Task != "" {
		proof := b.proof
		proof.State, proof.Summary = state, b.summary
		if r.store != nil && r.store.Save(proof) == nil {
			b.proof = proof
		} else {
			b.proof.State = "unknown"
		}
	}
	if b.terminal != nil {
		b.terminal.send("\nCodex turn " + state + "\n")
	}
}
