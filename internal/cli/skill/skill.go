package skill

import (
	"flag"
	"os"

	"connie/internal/ipc"
	"connie/skills"
)

func Show(reference string) (string, error) {
	if reference == "" && os.Getenv(ipc.WorkerKeyEnv) != "" {
		return skills.WorkerGuide(), nil
	}
	content, ok := skills.Guide(reference)
	if !ok {
		return "", flag.ErrHelp
	}
	return string(content), nil
}

func Install(home string, force bool) (map[string]any, error) {
	if err := skills.Install(home, force); err != nil {
		return nil, err
	}
	return map[string]any{"state": "installed", "skill": "collab"}, nil
}
