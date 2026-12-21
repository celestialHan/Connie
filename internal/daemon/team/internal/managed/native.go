package managed

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"time"
	"unicode/utf8"

	"connie/internal/daemon/model"
	"connie/internal/daemon/prompt"
	"connie/internal/daemon/runtime"
	"connie/internal/identity"
)

func (r *host) ConfigureFacts(facts Facts) {
	r.store = facts
	if r.worker != nil {
		r.worker.store = facts
	}
}

const maxWorkerResultBytes = 64 * 1024

const workerResultTruncated = "\n\n[回答过长，已截断]"

func (r *host) collaborationInstructions(space string, writable bool) string {
	if r.role == "worker" {
		return prompt.ControlledGuidance(space, writable && r.workerApprovalAvailable())
	}
	return prompt.RouterGuidance(space, r.routerApprovalAvailable())
}

func (r *host) openBinding(ctx context.Context, b *binding, cwd string, resume *string) (Evidence, error) {
	r.mu.Lock()
	space := b.proof.Space
	extraEnv := r.shellEnvLocked(b)
	r.mu.Unlock()
	instruction := r.collaborationInstructions(space, b.workspace != "")
	router := r.role == "router"
	workspaceWrite := router || b.workspace != ""
	events := runtime.Notifications{StreamText: router, Handle: func(e runtime.Event) { r.notification(b, e) }}
	r.profileMu.Lock()
	in, err := r.prepareProfile()
	if err != nil {
		r.profileMu.Unlock()
		return Evidence{}, ErrUnavailable
	}
	if workspaceWrite && in.instructions != "" {
		instruction += "\n\n" + in.instructions
	}
	connection, err := r.open(ctx, cwd, workspaceWrite, in, extraEnv,
		func(ctx context.Context, raw json.RawMessage) map[string]string {
			return r.commandApproval(ctx, b, raw)
		}, events)
	r.profileMu.Unlock()
	if err != nil {
		return Evidence{}, err
	}
	success := false
	defer func() {
		if !success {
			runtime.Local().CloseSession(connection)
		}
	}()
	r.mu.Lock()
	if b.closed {
		r.mu.Unlock()
		return Evidence{}, ErrUnavailable
	}
	// Close can now cancel this RPC even while thread/start is outstanding.
	b.connection = connection
	r.mu.Unlock()

	var thread string
	if resume == nil {
		thread, err = runtime.Local().StartThread(ctx, connection, instruction)
	} else {
		thread, err = runtime.Local().ResumeThread(ctx, connection, *resume, instruction)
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
		<-runtime.Local().WatchSessionExit(connection)
		r.bindingExited(b)
	}()
	return proof, nil
}

// Loss notifications only enqueue work.
func (r *host) ConfigureRouterLoss(notify func(space, claim string)) {
	r.onRouterLost = notify
}

func (r *host) ConfigureWorkerLoss(notify func(space, claim, task string)) {
	r.onWorkerLost = notify
	if r.worker != nil {
		r.worker.onWorkerLost = notify
	}
}

// Only an unexpected transport exit invalidates an active claim. In particular,
// releasing a Worker leaves its previous claim ID in the idle binding.
func (r *host) bindingExited(b *binding) {
	r.mu.Lock()
	proof := b.proof
	lost := !r.closed && !b.closed && !b.retired && proof.Verified &&
		proof.Space != "" && proof.Claim != "" && r.binding[proof.Claim] == b &&
		(r.role != "worker" || proof.Task != "" || !b.workerReady)
	r.closeBindingLocked(b)
	r.mu.Unlock()
	if !lost || r.ctx.Err() != nil {
		return
	}
	if r.role == "worker" || proof.Task != "" || proof.Launch != "" {
		if r.onWorkerLost != nil {
			r.onWorkerLost(proof.Space, proof.Claim, proof.Task)
		}
	} else if r.onRouterLost != nil {
		r.onRouterLost(proof.Space, proof.Claim)
	}
}

func (r *host) startTurn(ctx context.Context, b *binding, text string, input model.Spec, images ...Image) (Evidence, error) {
	if r.role == "worker" && input.ReplyMessageID != "" && (input.Worker == "" || input.MemberEpoch < 1 || input.Task != "" || input.InboxItem != input.ReplyMessageID) {
		return Evidence{}, ErrBinding
	}
	r.mu.Lock()
	if b.connection == nil || !b.proof.Verified || b.retired || b.active || b.startingTurn ||
		r.role == "worker" && input.InboxItem != "" && input.Task == "" && b.reserved != "" {
		r.mu.Unlock()
		return Evidence{}, ErrBusy
	}
	// Reserve room for the final reply before accepting another conversation turn.
	if input.ReplyMessageID != "" && r.replies != nil {
		active := 0
		for _, candidate := range r.binding {
			if candidate.replyMessageID != "" {
				active++
			}
		}
		if !r.replies.CanAcceptReply(active) {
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
	connection, thread, workspace := b.connection, b.proof.Thread, b.workspace
	b.startingTurn = true
	b.replyMessageID, b.inboxItem = input.ReplyMessageID, input.InboxItem
	b.approvalReview, b.reviewDecision, b.reviewTurn = input.ApprovalReview, "", ""
	if input.Worker != "" {
		b.proof.Worker = input.Worker
		if input.MemberEpoch > 0 {
			b.proof.MemberEpoch = input.MemberEpoch
		}
	}
	if input.Credential != "" {
		b.token = input.Credential
	}
	b.clearReplyText()
	b.workerFinal, b.workerFinalTurn = "", ""
	b.interrupting = false
	b.proof.Turn, b.terminalTurn, b.terminalState, b.summary = "", "", "", ""
	// A spawn label is supplied by a participant. Keep it in turn data,
	// never in privileged developer instructions. Retry on a rejected start.
	if b.pendingRole != "" {
		label, _ := json.Marshal(b.pendingRole)
		text = prompt.RoleLabel(string(label)) + "\n" + text
	}
	r.mu.Unlock()
	turn, err := runtime.Local().StartTurn(ctx, connection, thread, text, workspace, paths...)
	r.mu.Lock()
	defer r.mu.Unlock()
	b.startingTurn = false
	if err != nil || !b.proof.Verified || !identity.ValidID(turn) || b.proof.Turn != "" && b.proof.Turn != turn {
		r.wakeInboxLocked(b)
		b.clearImages()
		b.replyMessageID, b.approvalReview = "", ""
		b.clearReplyText()
		if !errors.Is(err, runtime.ErrRejected) && !errors.Is(err, runtime.ErrBeforeSend) {
			runtime.Local().CloseSession(connection)
		}
		if err == nil {
			err = ErrBinding
		}
		return Evidence{}, err
	}
	b.pendingRole = ""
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
			if runtime.Local().InterruptTurn(ctx, connection, thread, turn) != nil {
				runtime.Local().CloseSession(connection)
			}
		})
	}
	return started, nil
}

func (r *host) notification(b *binding, event runtime.Event) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if b.proof.Thread != event.ThreadID || (!b.active && !b.startingTurn) || b.proof.Turn != "" && b.proof.Turn != event.TurnID {
		return
	}
	switch event.Kind {
	case runtime.FinalAnswer:
		if b.approvalReview != "" {
			b.reviewDecision, b.reviewTurn = strings.TrimSpace(event.Text), event.TurnID
		}
		if b.proof.Task == "" {
			if b.replyMessageID != "" && strings.TrimSpace(event.Text) != "" {
				b.clearReplyText()
				b.appendReplyDelta(event.ItemID, event.Text)
			}
			return
		}
		answer := strings.TrimSpace(event.Text)
		if len(answer) > maxWorkerResultBytes {
			end := maxWorkerResultBytes - len(workerResultTruncated)
			for !utf8.RuneStart(answer[end]) {
				end--
			}
			answer = answer[:end] + workerResultTruncated
		}
		b.workerFinal, b.workerFinalTurn = answer, event.TurnID
	case runtime.ItemStarted:
		if b.replyMessageID != "" && b.proof.Task == "" {
			if event.ResetText {
				b.clearReplyText()
			}
			b.replyCommentary = event.Commentary
		}
	case runtime.TextDelta:
		if b.replyMessageID != "" && b.proof.Task == "" {
			b.appendReplyDelta(event.ItemID, event.Text)
		}
	case runtime.TurnCompleted:
		if b.startingTurn {
			b.terminalTurn, b.terminalState = event.TurnID, event.State
			return
		}
		r.complete(b, event.State)
	}
}

// complete runs under the host mutex. A receipt is tied to the previously
// acknowledged thread and turn, and is durable before it becomes observable.
func (r *host) complete(b *binding, state string) {
	if b.approvalReview != "" {
		decision := "forward"
		if !b.retired && !b.interrupting && state == "succeeded" && b.reviewTurn == b.proof.Turn && b.reviewDecision == "reject" {
			decision = "reject"
		}
		_, _ = r.resolveWorkerApproval(b.proof.Space, b.approvalReview, decision, true)
		b.approvalReview, b.reviewDecision, b.reviewTurn = "", "", ""
	}
	if !b.retired && b.proof.Task == "" && b.replyMessageID != "" && r.replies != nil {
		reply := AgentReply{
			Space: b.proof.Space, Claim: b.proof.Claim, Session: b.proof.Session,
			Thread: b.proof.Thread, Turn: b.proof.Turn, MessageID: b.replyMessageID,
		}
		if r.role == "worker" {
			reply.Worker, reply.MemberEpoch = b.proof.Worker, b.proof.MemberEpoch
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
		r.replies.RecordReply(reply)
	}
	b.replyMessageID = ""
	b.clearReplyText()
	r.turnEndedLocked(b)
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
			b.proof, b.pendingProof = proof, nil
		} else {
			b.pendingProof = &proof
			b.proof.State = "unknown"
			if r.onWorkerLost != nil {
				r.onWorkerLost(proof.Space, proof.Claim, proof.Task)
			}
		}
	}
}
