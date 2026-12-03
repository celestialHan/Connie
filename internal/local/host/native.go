package host

import (
	"context"
	"encoding/json"
	"errors"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"connie/internal/local/agentadapter"
)

var ErrBusy = errors.New("host input is busy")
var nativeID = regexp.MustCompile(`^[A-Za-z0-9_-]{1,100}$`)

type ToolHandler func(ctx context.Context, proof Evidence, token, callID, name string, args map[string]string) (any, error)

type Facts interface {
	Save(proof Evidence) error
	Load(claim string) (Evidence, error)
}

var toolKeys = map[string][]string{
	"space": {}, "workers": {}, "log": {}, "spawn": {"role", "cwd", "tool", "reason"},
	"dispatch": {"worker", "instruction"}, "steer": {"task", "instruction"}, "cancel": {"task", "reason"},
	"finish": {"summary"},
}
var workerToolKeys = map[string][]string{
	"context": {}, "inbox": {"item", "action", "offset"}, "ask": {"text"}, "report": {"summary"}, "workspace_list": {},
}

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

const routerBaseInstruction = "You are the Connie Router. Use Connie coordination tools to read the space and coordinate work."

const routerSkillInstruction = "Use the collaboration instructions below from the start of each turn. The installed Connie `collab` skill (`$CODEX_HOME/skills/collab/SKILL.md`) is available for additional details. Your shell can write in your working directory.\n\n" +
	"Follow these Router rules strictly:\n" +
	"- Use the 8 registered Connie coordination tools (`space`, `workers`, `log`, `spawn`, `dispatch`, `steer`, `cancel`, `finish`) to inspect live space state and manage Workers and tasks. There is no `reply` dynamic tool.\n" +
	"- For inbox reminders, use `connie inbox` to read and acknowledge the specified item before responding.\n" +
	"- Check live state with `space`, `workers`, and `log` before acting or reporting status. Never invent tool or CLI outcomes, task progress, or approval decisions.\n" +
	"- When a turn is triggered by a user message in PMO, Connie automatically writes your final assistant response at the end of the turn back to the PMO conversation bound to that message. Do not call `connie reply` for PMO user messages; finish such turns with a clear, concise final response directly addressing the user.\n" +
	"- Do not emit pre-tool narration or status filler (such as \"Let me check the space first\" or \"I will call the tool now\") before invoking tools or CLI commands. Execute needed calls silently first, then output only the final user-facing response after all calls complete.\n" +
	"- To request a Worker, call `spawn` with all four arguments: a short `role` describing the Worker, an absolute `cwd` inside the space scope, `tool=\"codex\"`, and a `reason` for the launch. If the result is pending, tell the user that it awaits approval in the PMO conversation without copying the approval payload into chat. If the result is approved, the Worker can start without another confirmation.\n" +
	"- Send a message to any attached Worker with `connie send --space <SPACE_ID> --worker <WORKER_ID> --text \"<MESSAGE>\" --json`. Answer a Worker's question with `connie reply --space <SPACE_ID> --message <QUESTION_WORK_ID> --text \"<ANSWER>\" --json`. Both write to the Worker's inbox.\n" +
	"- Only Codex supports controlled Worker launches. Claude Code and TRAE CLI can join as existing cooperative sessions and pull tasks through Connie CLI.\n" +
	"- Do not claim disconnected features such as production Feishu HTTP callbacks, observer policy in the default binary, or Workbench artifact downloads are available.\n" +
	"- Never print, echo, or expose credentials, bearer tokens (including `CONNIE_ROUTER_TOKEN`), approval tickets, or auth/binding file contents in commands, tool arguments, or responses."

type RouterReply struct {
	Space, Claim, Session, Thread, Turn, MessageID, Text string
	Outcome                                              string `json:",omitempty"`
}

type RouterReplyRecorder interface {
	SaveRouterReply(reply RouterReply) error
}

func (r *Runtime) ConfigureRouterReplies(recorder RouterReplyRecorder) {
	r.routerReplies = recorder
}

const (
	maxPendingRouterReplies    = 8
	maxRouterReplySaveAttempts = 3
)

type pendingRouterReply struct {
	reply    RouterReply
	attempts int
}

// RetryRouterReplies retries the local store handoff before the daemon scans for work.
func (r *Runtime) RetryRouterReplies() {
	r.mu.Lock()
	defer r.mu.Unlock()
	pending := r.pendingRouterReplies
	remaining := pending[:0]
	diagnostics, _ := r.routerReplies.(interface{ DiagnoseRouterReplyFailure(messageID string) error })
	for _, entry := range pending {
		if entry.attempts < maxRouterReplySaveAttempts || diagnostics == nil {
			if r.routerReplies.SaveRouterReply(entry.reply) == nil {
				continue
			}
			if entry.attempts < maxRouterReplySaveAttempts {
				entry.attempts++
			}
		}
		if entry.attempts == maxRouterReplySaveAttempts && diagnostics != nil &&
			diagnostics.DiagnoseRouterReplyFailure(entry.reply.MessageID) == nil {
			continue
		}
		remaining = append(remaining, entry)
	}
	clear(pending[len(remaining):])
	r.pendingRouterReplies = remaining
}

const maxRouterReplyBytes = 64 * 1024
const maxWorkerResultBytes = 64 * 1024
const workerResultTruncated = "\n\n[回答过长，已截断]"

func (b *binding) clearReplyText() {
	b.replyItemID, b.replyCapped, b.replyCommentary = "", false, false
	b.replyBuf.Reset()
}

func (b *binding) appendReplyDelta(item, delta string) {
	if item != "" {
		if b.replyItemID != "" && item != b.replyItemID {
			b.clearReplyText()
		}
		b.replyItemID = item
	}
	if b.replyCapped || b.replyCommentary {
		return
	}
	if remaining := maxRouterReplyBytes - b.replyBuf.Len(); len(delta) > remaining {
		for remaining > 0 && !utf8.RuneStart(delta[remaining]) {
			remaining--
		}
		delta = delta[:remaining]
		b.replyCapped = true
	}
	b.replyBuf.WriteString(delta)
}

func (r *Runtime) openBinding(ctx context.Context, b *binding, cwd, role string, resume *string) (Evidence, error) {
	keys := toolKeys
	instruction := routerBaseInstruction + "\n\n" + routerSkillInstruction
	if role == "worker" {
		keys = workerToolKeys
		instruction = "You are a Connie Worker. Work within the task scope and call report with a short summary before ending a delegated turn."
	}
	var extraEnv []string
	if role == "router" {
		r.mu.Lock()
		if b.proof.Space != "" {
			extraEnv = append(extraEnv, "CONNIE_SPACE_ID="+b.proof.Space)
		}
		if b.token != "" {
			extraEnv = append(extraEnv, "CONNIE_ROUTER_TOKEN="+b.token)
		}
		r.mu.Unlock()
	}
	workspaceWrite := role == "router" || b.workspace != ""
	rpc, err := r.open(ctx, cwd, workspaceWrite, extraEnv,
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

	var thread string
	if resume == nil {
		params := map[string]any{"dynamicTools": specs(keys), "developerInstructions": instruction}
		thread, err = r.newNativeThread(ctx, rpc, cwd, workspaceWrite, params)
	} else {
		thread, err = r.resumeNativeThread(ctx, rpc, cwd, *resume, instruction, workspaceWrite)
	}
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

func (r *Runtime) newNativeThread(ctx context.Context, rpc agentadapter.Session, cwd string, workspaceWrite bool, params map[string]any) (string, error) {
	if workspaceWrite {
		// Omit environments to keep Codex's default local shell environment.
		params["runtimeWorkspaceRoots"] = []string{cwd}
	} else {
		params["environments"] = []string{}
	}
	return r.callNativeThread(ctx, rpc, cwd, false, workspaceWrite, params)
}

func (r *Runtime) resumeNativeThread(ctx context.Context, rpc agentadapter.Session, cwd, thread, instruction string, workspaceWrite bool) (string, error) {
	if thread == "" {
		// Old installs did not store the native ID. Only adopt a unique,
		// non-ephemeral thread in this claim's private Router directory.
		page, err := rpc.ListThreads(ctx, cwd)
		if err != nil {
			return "", err
		}
		if page.NextCursor != "" || len(page.Data) != 1 || page.Data[0].CWD != cwd ||
			page.Data[0].Ephemeral || !nativeID.MatchString(page.Data[0].ID) {
			return "", ErrBinding
		}
		thread = page.Data[0].ID
	}
	params := map[string]any{"threadId": thread, "excludeTurns": true, "developerInstructions": instruction}
	if workspaceWrite {
		params["runtimeWorkspaceRoots"] = []string{cwd}
	}
	return r.callNativeThread(ctx, rpc, cwd, true, workspaceWrite, params)
}

func (r *Runtime) callNativeThread(ctx context.Context, rpc agentadapter.Session, cwd string, resume, workspaceWrite bool, params map[string]any) (string, error) {
	params["cwd"], params["sandbox"], params["approvalPolicy"] = cwd, sandboxMode(workspaceWrite), "never"
	var response agentadapter.ThreadDetails
	var err error
	if resume {
		response, err = rpc.ResumeThread(ctx, params)
	} else {
		response, err = rpc.StartThread(ctx, params)
	}
	if err != nil {
		return "", err
	}
	if !nativeID.MatchString(response.Thread.ID) || response.CWD != cwd || response.ApprovalPolicy != "never" ||
		response.Sandbox.NetworkAccess != workspaceWrite {
		return "", ErrBinding
	}
	if resume && (response.Thread.ID != params["threadId"] || response.Thread.CWD != cwd ||
		response.Thread.Status.Type != "idle") {
		return "", ErrBinding
	}
	if workspaceWrite {
		if response.Sandbox.Type != "workspaceWrite" || len(response.Sandbox.WritableRoots) != 0 ||
			!response.Sandbox.ExcludeTmpdirEnvVar || !response.Sandbox.ExcludeSlashTmp ||
			!slices.Equal(response.RuntimeWorkspaceRoots, []string{cwd}) {
			return "", ErrBinding
		}
	} else if response.Sandbox.Type != "readOnly" {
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
	if b.replyMessageID != "" {
		b.clearReplyText()
		defer func() {
			r.mu.Lock()
			defer r.mu.Unlock()
			if b.replyMessageID != "" && b.proof.Turn == call.TurnID {
				b.clearReplyText()
			}
		}()
	}
	proof, token := b.proof, b.token
	proof.InboxItem, proof.InboxOffset = b.inboxItem, b.inboxOffset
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
	if err != nil || len(data) > 24000 && call.Tool != "inbox" && !(call.Tool == "context" && proof.InboxItem != "") {
		return nil, ErrUnavailable
	}
	if call.Tool == "context" && proof.InboxItem != "" {
		var part struct {
			NextOffset int `json:"next_offset"`
		}
		if json.Unmarshal(data, &part) == nil {
			r.mu.Lock()
			if b.proof.Turn == call.TurnID && b.inboxItem == proof.InboxItem && b.inboxOffset == proof.InboxOffset {
				b.inboxOffset = part.NextOffset
			}
			r.mu.Unlock()
		}
	}
	return toolResult(string(data)), nil
}

func toolResult(text string) any {
	return map[string]any{"success": true, "contentItems": []map[string]string{{"type": "inputText", "text": text}}}
}

func (r *Runtime) startTurn(ctx context.Context, b *binding, text string, input Spec) (Evidence, error) {
	r.mu.Lock()
	if b.rpc == nil || !b.proof.Verified || b.retired || b.active || b.startingTurn ||
		r.role == "worker" && input.InboxItem != "" && input.Task == "" && b.reserved != "" {
		r.mu.Unlock()
		return Evidence{}, ErrBusy
	}
	// Reserve room for the final reply before accepting another PMO turn.
	if input.ReplyMessageID != "" && r.routerReplies != nil {
		reserved := len(r.pendingRouterReplies)
		for _, candidate := range r.binding {
			if candidate.replyMessageID != "" {
				reserved++
			}
		}
		if reserved >= maxPendingRouterReplies {
			r.mu.Unlock()
			return Evidence{}, ErrBusy
		}
	}
	rpc, thread, workspace := b.rpc, b.proof.Thread, b.workspace
	b.startingTurn = true
	b.replyMessageID, b.inboxItem = input.ReplyMessageID, input.InboxItem
	b.inboxOffset = 0
	if input.Worker != "" {
		b.proof.Worker = input.Worker
	}
	if input.Credential != "" {
		b.token = input.Credential
	}
	b.reportReplyOutcome = input.ReportReplyOutcome
	b.clearReplyText()
	b.workerFinal, b.workerFinalTurn = "", ""
	b.interrupting = false
	b.proof.Turn, b.terminalTurn, b.terminalState, b.summary = "", "", "", ""
	r.mu.Unlock()
	turn, err := rpc.StartTurn(ctx, thread, text, workspace)
	r.mu.Lock()
	defer r.mu.Unlock()
	b.startingTurn = false
	if err != nil || !b.proof.Verified || !nativeID.MatchString(turn) || b.proof.Turn != "" && b.proof.Turn != turn {
		b.replyMessageID = ""
		b.clearReplyText()
		if !errors.Is(err, agentadapter.ErrRejected) && !errors.Is(err, agentadapter.ErrBeforeSend) {
			rpc.Close()
		}
		if err == nil {
			err = ErrBinding
		}
		return Evidence{}, err
	}
	b.proof.Turn, b.proof.State = turn, "running"
	b.active = true
	started := b.proof
	if b.terminalTurn == turn {
		r.complete(b, b.terminalState)
	} else {
		// The watchdog closes an ambiguous connection if the native transport will
		// no longer accept an interrupt. Only a matching terminal frame stops a task.
		b.deadline = time.AfterFunc(10*time.Minute, func() {
			r.mu.Lock()
			same := b.active && b.proof.Thread == thread && b.proof.Turn == turn
			r.mu.Unlock()
			if !same {
				return
			}
			ctx, cancel := context.WithTimeout(r.ctx, 5*time.Second)
			defer cancel()
			if rpc.InterruptTurn(ctx, thread, turn) != nil {
				rpc.Close()
			}
		})
	}
	return started, nil
}

func (r *Runtime) notification(b *binding, method string, raw json.RawMessage) {
	var event struct {
		ThreadID, TurnID, ItemID, Delta string
		Item                            struct{ Type, Phase, Text string }
		Turn                            struct{ ID, Status string }
	}
	if json.Unmarshal(raw, &event) != nil {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if b.proof.Thread != event.ThreadID || (!b.active && !b.startingTurn) {
		return
	}
	if method == "item/completed" && b.proof.Task != "" && event.Item.Type == "agentMessage" &&
		event.Item.Phase == "final_answer" && nativeID.MatchString(event.TurnID) &&
		(b.proof.Turn == "" || b.proof.Turn == event.TurnID) {
		answer := strings.TrimSpace(event.Item.Text)
		if len(answer) > maxWorkerResultBytes {
			end := maxWorkerResultBytes - len(workerResultTruncated)
			for !utf8.RuneStart(answer[end]) {
				end--
			}
			answer = answer[:end] + workerResultTruncated
		}
		b.workerFinal, b.workerFinalTurn = answer, event.TurnID
	}
	if b.replyMessageID != "" && b.proof.Task == "" &&
		(b.proof.Turn == "" || b.proof.Turn == event.TurnID) {
		switch method {
		case "item/started":
			if event.Item.Type != "" {
				commentary := event.Item.Type == "agentMessage" && event.Item.Phase == "commentary"
				if event.Item.Type != "agentMessage" || commentary {
					b.clearReplyText()
				}
				b.replyCommentary = commentary
			}
		case "item/agentMessage/delta":
			b.appendReplyDelta(event.ItemID, event.Delta)
		}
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
	if !b.retired && b.proof.Task == "" && b.replyMessageID != "" && r.routerReplies != nil {
		reply := RouterReply{
			Space: b.proof.Space, Claim: b.proof.Claim, Session: b.proof.Session,
			Thread: b.proof.Thread, Turn: b.proof.Turn, MessageID: b.replyMessageID,
		}
		if state == "succeeded" {
			reply.Text = strings.TrimSpace(b.replyBuf.String())
		}
		if reply.Text == "" && b.reportReplyOutcome {
			reply.Outcome = state
			if state == "succeeded" {
				reply.Outcome = "no_answer"
			}
		}
		if reply.Text != "" || reply.Outcome != "" {
			if r.routerReplies.SaveRouterReply(reply) != nil {
				r.pendingRouterReplies = append(r.pendingRouterReplies, pendingRouterReply{reply: reply, attempts: 1})
			}
		}
	}
	b.replyMessageID = ""
	b.reportReplyOutcome = false
	b.clearReplyText()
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
		if state == "succeeded" && proof.Summary == "" && b.workerFinalTurn == proof.Turn {
			proof.Summary = b.workerFinal
		}
		b.workerFinal, b.workerFinalTurn = "", ""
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
