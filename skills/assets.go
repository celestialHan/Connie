package skills

import (
	"embed"
	"strings"
)

//go:embed collab/SKILL.md
var Collab []byte

//go:embed collab/references/*.md
var references embed.FS

// Guide returns the bundled text by default. References stay in the binary
// so existing sessions can consult them without access to the skill directory.
func Guide(reference string) ([]byte, bool) {
	if reference == "" {
		return Collab, true
	}
	data, err := references.ReadFile("collab/references/" + reference + ".md")
	return data, err == nil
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

func ToolDescription(name string) string {
	return Instruction("tools." + name)
}

// Replace in one pass so injected text cannot introduce more placeholders.
func ExecPrompt(tools, input string) string {
	return strings.NewReplacer("{{tools}}", tools, "{{input}}", input).Replace(Instruction("router.exec"))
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

func WorkerRemoved(name, worker string) string {
	return strings.NewReplacer("{{name}}", name, "{{worker}}", worker).Replace(Instruction("deliveries.worker-removed"))
}

func SpaceUpdate(space string) string {
	return strings.ReplaceAll(Instruction("deliveries.update"), "{{space}}", space)
}

// WorkerGuide keeps unrelated CLI administration and Router commands out of
// controlled turns, including Workers with no shell or personal skills.
func WorkerGuide() string {
	guide, _, _ := strings.Cut(string(Collab), "<!-- end of managed worker guide -->")
	return guide
}
