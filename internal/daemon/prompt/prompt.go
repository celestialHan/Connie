package prompt

import (
	"fmt"
	"strings"

	"connie/internal/protocol"
)

func InboxReminder(count int, command string) string {
	return fmt.Sprintf("Connie inbox: %d unread. Read with %s.", count, command)
}

// Guidance contains only stable collaboration instructions. User text, role
// labels and approval payloads belong to individual turns.
func Guidance(space, role string) string {
	if space == "" {
		space = Instruction("common.unbound-space")
	}
	duty := Instruction("common.worker-duty")
	if role == "Router" {
		duty = Instruction("router.duty")
	}
	identity := strings.NewReplacer("{{role}}", role, "{{space}}", space).Replace(Instruction("common.identity"))
	return identity + " " + duty + " " + Instruction("common.boundaries")
}

func RouterGuidance(space string, approval bool) string {
	text := Guidance(space, "Router") + "\n\n" + Instruction("router.session")
	if approval {
		text += "\n\n" + Instruction("router.approval")
	}
	return text
}

func ControlledGuidance(space string, approval bool) string {
	text := Guidance(space, "controlled Worker") + "\n\n" + Instruction("controlled-worker.session")
	if approval {
		text += "\n\n" + Instruction("controlled-worker.approval")
	}
	return text
}

func CooperativeGuidance(space, worker string) string {
	return Guidance(space, "cooperative Worker "+worker) + " " + Instruction("cooperative-worker.session")
}

func RoleLabel(encodedLabel string) string {
	return strings.ReplaceAll(Instruction("controlled-worker.role"), "{{label}}", encodedLabel)
}

func CooperativeHeader(session string) string {
	return strings.ReplaceAll(Instruction("cooperative-worker.header"), "{{session}}", session)
}

func WorkerNotice(worker string) string {
	return strings.ReplaceAll(Instruction("deliveries.router-notice"), "{{worker}}", worker)
}

func WorkerJoined(name, worker, agentType string) string {
	// Keep member-supplied names inside JSON and expose only public roster fields.
	member := map[string]string{"worker_id": worker, "tool": agentType, "session_name": name}
	return Instruction("deliveries.worker-joined") + "\n" + string(protocol.JSONBytes(member))
}

func WorkerRemoved(name, worker string) string {
	return strings.NewReplacer("{{name}}", name, "{{worker}}", worker).Replace(Instruction("deliveries.worker-removed"))
}

func SpaceUpdate(space string) string {
	return strings.ReplaceAll(Instruction("deliveries.update"), "{{space}}", space)
}

// Keep routing metadata separate from the sender's text. Only server-bound
// fields determine identity, task ownership and automatic PMO writeback.
func DeliveryHeader(space, kind, item, sender, task, reference string) string {
	header := "[Connie space=" + space + " kind=" + kind + " item=" + item + " from=" + sender
	if task != "" {
		header += " task=" + task
	}
	if reference != "" {
		header += " reference=" + reference
	}
	return header + "]"
}
