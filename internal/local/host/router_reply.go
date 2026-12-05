package host

import "unicode/utf8"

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
