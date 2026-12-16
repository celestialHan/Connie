package host

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"strings"
	"time"

	"connie/internal/local/agentadapter"
	"connie/internal/local/identity"
	"connie/skills"
)

func (r *Runtime) execCapable() bool {
	run, err := r.probeCommand("exec", "--help")
	if err != nil || !strings.Contains(run, "--json") || !strings.Contains(run, "--ignore-user-config") || !strings.Contains(run, "--ignore-rules") {
		return false
	}
	resume, err := r.probeCommand("exec", "resume", "--help")
	if err != nil || !strings.Contains(resume, "--json") || !strings.Contains(resume, "SESSION_ID") {
		return false
	}
	features, err := r.probeCommand(append([]string{"features", "list"}, readOnlyPolicy...)...)
	if err != nil {
		return false
	}
	disabled := make(map[string]bool)
	for _, line := range strings.Split(features, "\n") {
		fields := strings.Fields(line)
		if len(fields) >= 2 && fields[len(fields)-1] == "false" {
			disabled[fields[0]] = true
		}
	}
	return disabled["shell_tool"] && disabled["unified_exec"] && disabled["hooks"] && disabled["apps"]
}

type execFrame struct {
	Type   string
	Thread string `json:"thread_id"`
	Item   struct{ Type, Text string }
}

func (r *Runtime) execTurn(ctx context.Context, b *binding, text string, images ...Image) (Evidence, error) {
	r.mu.Lock()
	if b.active || b.startingTurn {
		r.mu.Unlock()
		return Evidence{}, ErrBusy
	}
	if b.retired || b.proof.State == "unknown" {
		r.mu.Unlock()
		return Evidence{}, ErrUnavailable
	}
	dir, paths, err := r.stageImages(images)
	if err != nil {
		r.mu.Unlock()
		return Evidence{}, err
	}
	prior, cwd, space := b.proof.Thread, b.proof.CWD, b.proof.Space
	b.startingTurn = true
	r.mu.Unlock()
	accepted := make(chan Evidence, 1)
	exited := make(chan error, 1)
	runCtx, stop := context.WithTimeout(r.ctx, 10*time.Minute)
	args := append([]string{"exec", "--skip-git-repo-check", "--ignore-user-config", "--ignore-rules"}, readOnlyPolicy...)
	if prior != "" {
		args = append(args, "resume", "--json")
	} else {
		args = append(args, "--json")
	}
	for _, path := range paths {
		args = append(args, "--image="+path)
	}
	if prior != "" {
		args = append(args, prior)
	}
	args = append(args, "-")
	cmd, err := r.command(runCtx, cwd, args...)
	if err != nil {
		os.RemoveAll(dir)
		stop()
		r.execFailed(b)
		return Evidence{}, err
	}
	tools, _ := json.Marshal(specs(toolKeys))
	if prior == "" {
		text = skills.Guidance(space, "Router") + "\n\n" + text
	}
	cmd.Stdin = strings.NewReader("Answer with one JSON object containing operation and arguments, or operation none. Available tools: " + string(tools) + "\nInput: " + text)
	cmd.Stderr = io.Discard
	pipe, err := cmd.StdoutPipe()
	if err != nil {
		os.RemoveAll(dir)
		stop()
		r.execFailed(b)
		return Evidence{}, err
	}
	if err = cmd.Start(); err != nil {
		os.RemoveAll(dir)
		pipe.Close()
		stop()
		r.execFailed(b)
		return Evidence{}, err
	}
	go func() {
		defer stop()
		defer os.RemoveAll(dir)

		scanner := bufio.NewScanner(pipe)
		scanner.Buffer(make([]byte, 4096), agentadapter.FrameLimit)
		thread, answer := "", ""
		confirmed, terminal := false, false
		for scanner.Scan() {
			var f execFrame
			if json.Unmarshal(scanner.Bytes(), &f) != nil {
				break
			}
			switch f.Type {
			case "thread.started":
				if !nativeID.MatchString(f.Thread) || prior != "" && prior != f.Thread || thread != "" {
					stop()
					break
				}
				thread = f.Thread
			case "turn.started":
				if thread == "" || confirmed {
					stop()
					break
				}
				confirmed = true
				r.mu.Lock()
				b.proof.Thread, b.proof.State, b.proof.Source = thread, "running", "codex_exec"
				b.proof.Verified, b.proof.Owned, b.active, b.startingTurn = true, true, true, false
				proof := b.proof
				r.mu.Unlock()
				accepted <- proof
			case "item.completed":
				if f.Item.Type == "agent_message" && len(f.Item.Text) <= 24000 {
					answer = f.Item.Text
				}
			case "turn.completed":
				terminal = true
			}
			if runCtx.Err() != nil {
				break
			}
		}
		if scanner.Err() != nil || !terminal {
			stop()
		}
		err := cmd.Wait()
		if !confirmed || !terminal || err != nil {
			r.execFailed(b)
			if err == nil {
				err = ErrUnavailable
			}
			exited <- err
			return
		}
		r.mu.Lock()
		proof, token := b.proof, b.token
		r.mu.Unlock()
		var result struct {
			Operation string
			Arguments map[string]string
		}
		if proof.Verified && token != "" && r.tools != nil && json.Unmarshal([]byte(answer), &result) == nil {
			if validToolArgs(toolKeys, result.Operation, result.Arguments) {
				_, _ = r.tools(runCtx, proof, token, identity.ID(), result.Operation, result.Arguments)
			}
		}
		r.mu.Lock()
		b.active, b.startingTurn = false, false
		if b.retired {
			r.closeBindingLocked(b)
		}
		r.mu.Unlock()
		exited <- nil
	}()
	select {
	case proof := <-accepted:
		return proof, nil
	case err := <-exited:
		if err == nil {
			select {
			case proof := <-accepted:
				return proof, nil
			default:
				err = ErrUnavailable
			}
		}
		return Evidence{}, err
	case <-ctx.Done():
		stop()
		return Evidence{}, ctx.Err()
	case <-runCtx.Done():
		return Evidence{}, errors.New("exec turn was not confirmed")
	}
}

func (r *Runtime) execFailed(b *binding) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if b.active || b.startingTurn {
		b.active, b.startingTurn, b.proof.Verified = false, false, false
		b.proof.State = "unknown"
	}
}
