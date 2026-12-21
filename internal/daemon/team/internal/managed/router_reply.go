package managed

import "unicode/utf8"

func (r *host) ConfigureRouterReplies(recorder RouterReplyRecorder) {
	r.routerReplies = recorder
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
