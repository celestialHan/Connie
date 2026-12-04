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

const MaxToolResultBytes = 24000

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
		if name == "log" {
			properties["after"] = map[string]string{"type": "string", "description": "The next_after cursor from the previous page, as a decimal string."}
		}
		for _, field := range fields {
			properties[field] = map[string]string{"type": "string"}
		}
		out = append(out, map[string]any{"name": name, "description": "Connie " + name, "deferLoading": false,
			"inputSchema": map[string]any{"type": "object", "required": fields, "properties": properties, "additionalProperties": false}})
	}
	return out
}

func validToolArgs(keys map[string][]string, name string, args map[string]string) bool {
	fields, ok := keys[name]
	if !ok {
		return false
	}
	if name == "log" {
		if after, present := args["after"]; present {
			return len(args) == 1 && len(after) >= 1 && len(after) <= 20
		}
	}
	if len(fields) != len(args) {
		return false
	}
	for _, field := range fields {
		if len(args[field]) == 0 || len(args[field]) > 16000 {
			return false
		}
	}
	return true
}

func (r *Runtime) Configure(tools ToolHandler, facts Facts) { r.tools, r.store = tools, facts }

const routerBaseInstruction = "You are the Connie Router. Use Connie coordination tools to read the space and coordinate work."

const workerBaseInstruction = "You are a Connie Worker. Work within the task scope and call report with a short summary before ending a delegated turn."

const gitAuthenticationInstruction = "If a Git command is blocked by explicit GitHub authentication errors, report that user action is needed. Name the repository and the transport (HTTPS or SSH), give the user a concrete authentication step in their local terminal, and tell them to ask Connie to retry after confirming access with git ls-remote against the same remote. For HTTPS, suggest signing in with a Git credential helper or using gh auth login with HTTPS if GitHub CLI is installed. For SSH, suggest checking the SSH key authorized for the repository. Treat an HTTP 404 alone as an unverified repository address or access issue. Never ask the user to paste credentials into Connie."

const routerSkillInstruction = "Use the collaboration instructions below from the start of each turn. The installed Connie `collab` skill (`$CODEX_HOME/skills/collab/SKILL.md`) is available for additional details. Your shell can write in your working directory by default.\n\n" +
	"Follow these Router rules strictly:\n" +
	"- Use the 8 registered Connie coordination tools (`space`, `workers`, `log`, `spawn`, `dispatch`, `steer`, `cancel`, `finish`) to inspect live space state and manage Workers and tasks. There is no `reply` dynamic tool.\n" +
	"- For inbox reminders, use `connie inbox` to read and acknowledge the specified item before responding. Worker-ready updates and dedicated command reviews already include their available context in the turn.\n" +
	"- Check live state with `space`, `workers`, and `log` before acting or reporting status. If you need more log history and has_more is true, call log with after set to next_after as a string. For sessions whose log tool takes no arguments, use connie collab log --after CURSOR --limit 12 --json. Read an omitted event with the same CLI and --limit 1, setting --after to the event cursor minus one. Never invent tool or CLI outcomes, task progress, or approval decisions.\n" +
	"- When a turn is triggered by a user message in PMO, Connie automatically writes your final assistant response at the end of the turn back to the PMO conversation bound to that message. Do not call `connie reply` for PMO user messages; finish such turns with a clear, concise final response directly addressing the user.\n" +
	"- Do not emit pre-tool narration or status filler (such as \"Let me check the space first\" or \"I will call the tool now\") before invoking tools or CLI commands. Execute needed calls silently first, then output only the final user-facing response after all calls complete.\n" +
	"- When dispatching to a Connie-managed background Worker, preserve the user's requested task and destination. The Worker's directory is writable by default. Tell the Worker to use Connie's Shell approval flow for any required command outside that sandbox.\n" +
	"- To request a Worker, call `spawn` with all four arguments: a short `role` describing the Worker, an absolute `cwd` inside the space scope, `tool=\"codex\"`, and a `reason` for the launch. If the result is pending, tell the user that it awaits approval in the PMO conversation without copying the approval payload into chat. If the result is approved, the Worker can start without another confirmation.\n" +
	"- Send a message to any attached Worker with `connie send --space <SPACE_ID> --worker <WORKER_ID> --text \"<MESSAGE>\" --json`. Answer a Worker's question with `connie reply --space <SPACE_ID> --message <QUESTION_WORK_ID> --text \"<ANSWER>\" --json`. Both write to the Worker's inbox.\n" +
	"- Only Codex supports controlled Worker launches. Claude Code and TRAE CLI can join as existing cooperative sessions and pull tasks through Connie CLI.\n" +
	"- Do not claim disconnected features such as production Feishu HTTP callbacks, observer policy in the default binary, or Workbench artifact downloads are available.\n" +
	"- Connie handles CLI authorization. Never print, echo, or expose credentials, session keys, approval tickets, or auth/binding file contents in commands, tool arguments, or responses."

const routerCommandApprovalInstruction = "When the user has asked you to perform a concrete action and the Shell command needs access outside your sandbox, proactively call the native Shell tool with `sandbox_permissions: \"require_escalated\"` and a short `justification` phrased as a question in the user's language. Request only the command needed for the task. Connie presents the pending request in the Workbench conversation and the Shell tool waits for the decision. Report what the tool actually did, including rejection or expiry.\n" +
	"The Connie project scope governs project collaboration and Worker assignments. Your own Shell command can request approval for a destination outside that scope. Use the intended absolute path when the destination is known. If the user simply asks to create a new file and leaves its name and contents unspecified, choose a unique filename and create an empty file. Ask a targeted question only if the missing detail materially changes the action or risks changing existing data.\n" +
	"For a dedicated Worker command review, Connie supplies the inbox item and the command details in the turn. Use those details directly and return only the requested decision. Do not run tools in that review turn."

const workerCommandApprovalInstruction = "The assigned task defines the work. The working directory is writable by default. If a concrete Shell command required for the assigned work targets a path outside that sandbox, request approval with the native Shell tool using sandbox_permissions set to require_escalated and a short justification. Keep the Shell workdir inside your workspace and use an absolute destination path. Connie routes the request for review. Wait for the tool result and report a rejection or timeout."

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

// A background Worker needs the final answer and turn outcome. Live text is
// also used by terminal Workers and by the Router's PMO reply capture.
func acceptNativeNotification(router, terminal bool, method string, raw json.RawMessage) bool {
	switch method {
	case "turn/completed":
		return true
	case "item/completed":
		var event struct {
			Item struct{ Type, Phase string }
		}
		return json.Unmarshal(raw, &event) == nil && event.Item.Type == "agentMessage" && event.Item.Phase == "final_answer"
	case "item/started":
		return router
	case "item/agentMessage/delta":
		return router || terminal
	default:
		return false
	}
}

func (r *Runtime) openBinding(ctx context.Context, b *binding, cwd, role string, resume *string) (Evidence, error) {
	keys := toolKeys
	instruction := routerBaseInstruction + "\n\n" + routerSkillInstruction
	if role == "worker" {
		keys = workerToolKeys
		instruction = workerBaseInstruction
		if b.workspace != "" && r.workerApprovalAvailable() {
			instruction += "\n\n" + workerCommandApprovalInstruction
		}
	} else if r.routerApprovalAvailable() {
		instruction += "\n\n" + routerCommandApprovalInstruction
	}
	instruction += "\n\n" + gitAuthenticationInstruction
	var extraEnv []string
	if role == "router" {
		r.mu.Lock()
		if b.proof.Space != "" {
			extraEnv = append(extraEnv, "CONNIE_SPACE_ID="+b.proof.Space)
		}
		extraEnv = r.routerShellEnvLocked(b, extraEnv)
		r.mu.Unlock()
	}
	router, terminal := role == "router", b.terminal != nil
	workspaceWrite := router || b.workspace != ""
	events := agentadapter.Notifications{
		Accept: func(method string, raw json.RawMessage) bool {
			return acceptNativeNotification(router, terminal, method, raw)
		},
		Handle: func(method string, raw json.RawMessage) { r.notification(b, method, raw) },
	}
	rpc, err := r.open(ctx, cwd, workspaceWrite, extraEnv,
		func(ctx context.Context, method string, raw json.RawMessage) (any, error) {
			if method == agentadapter.CommandApprovalMethod {
				return r.commandApproval(ctx, b, raw), nil
			}
			if method == "item/fileChange/requestApproval" {
				return map[string]string{"decision": "decline"}, nil
			}
			return r.tool(ctx, b, keys, method, raw)
		}, events)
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
	params["cwd"], params["sandbox"], params["approvalPolicy"] = cwd, sandboxMode(workspaceWrite), r.approvalPolicy(workspaceWrite)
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
	if !nativeID.MatchString(response.Thread.ID) || response.CWD != cwd || response.ApprovalPolicy != r.approvalPolicy(workspaceWrite) ||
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
	if !validToolArgs(keys, call.Tool, call.Arguments) {
		return nil, ErrBinding
	}
	r.mu.Lock()
	if b.interrupting || b.approvalReview != "" || (!b.active && !b.startingTurn) || call.ThreadID != b.proof.Thread || b.proof.Turn != "" && call.TurnID != b.proof.Turn {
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
	if err != nil || len(data) > MaxToolResultBytes && call.Tool != "inbox" && !(call.Tool == "context" && proof.InboxItem != "") {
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

func (r *Runtime) startTurn(ctx context.Context, b *binding, text string, input Spec, images ...Image) (Evidence, error) {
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
	dir, paths, err := r.stageImages(images)
	if err != nil {
		r.mu.Unlock()
		return Evidence{}, err
	}
	b.imageDir = dir
	rpc, thread, workspace := b.rpc, b.proof.Thread, b.workspace
	b.startingTurn = true
	b.replyMessageID, b.inboxItem = input.ReplyMessageID, input.InboxItem
	b.approvalReview, b.reviewDecision, b.reviewTurn = input.ApprovalReview, "", ""
	b.inboxOffset = 0
	if input.Worker != "" {
		b.proof.Worker = input.Worker
	}
	if input.Credential != "" {
		b.token = input.Credential
	}
	b.clearReplyText()
	b.workerFinal, b.workerFinalTurn = "", ""
	b.interrupting = false
	b.proof.Turn, b.terminalTurn, b.terminalState, b.summary = "", "", "", ""
	r.mu.Unlock()
	if r.role == "worker" && workspace != "" && input.Task != "" && r.workerApprovalAvailable() {
		text += "\n\nIf the assigned work needs a Shell command outside your default writable directory, request approval with sandbox_permissions set to require_escalated before reporting a permission blocker."
	}
	turn, err := rpc.StartTurn(ctx, thread, text, workspace, paths...)
	r.mu.Lock()
	defer r.mu.Unlock()
	b.startingTurn = false
	if err != nil || !b.proof.Verified || !nativeID.MatchString(turn) || b.proof.Turn != "" && b.proof.Turn != turn {
		b.clearImages()
		b.replyMessageID, b.approvalReview = "", ""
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
	if method == "item/completed" && b.approvalReview != "" && event.Item.Type == "agentMessage" &&
		event.Item.Phase == "final_answer" && nativeID.MatchString(event.TurnID) &&
		(b.proof.Turn == "" || b.proof.Turn == event.TurnID) {
		b.reviewDecision, b.reviewTurn = strings.TrimSpace(event.Item.Text), event.TurnID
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
	if b.approvalReview != "" {
		decision := "forward"
		if !b.retired && !b.interrupting && state == "succeeded" && b.reviewTurn == b.proof.Turn && b.reviewDecision == "reject" {
			decision = "reject"
		}
		_, _ = r.resolveWorkerApproval(b.proof.Space, b.approvalReview, decision, true)
		b.approvalReview, b.reviewDecision, b.reviewTurn = "", "", ""
	}
	if !b.retired && b.proof.Task == "" && b.replyMessageID != "" && r.routerReplies != nil {
		reply := RouterReply{
			Space: b.proof.Space, Claim: b.proof.Claim, Session: b.proof.Session,
			Thread: b.proof.Thread, Turn: b.proof.Turn, MessageID: b.replyMessageID,
		}
		if state == "succeeded" {
			reply.Text = strings.TrimSpace(b.replyBuf.String())
		}
		if reply.Text == "" {
			reply.Outcome = state
			if state == "succeeded" {
				reply.Outcome = "no_answer"
			}
		}
		if r.routerReplies.SaveRouterReply(reply) != nil {
			r.pendingRouterReplies = append(r.pendingRouterReplies, pendingRouterReply{reply: reply, attempts: 1})
		}
	}
	b.replyMessageID = ""
	b.clearReplyText()
	b.active = false
	if b.commandApproval != nil {
		b.commandApproval.cancel()
	}
	b.clearImages()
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
