package host

import (
	"bufio"
	"context"
	"errors"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"time"
	"unicode"

	"connie/internal/local/identity"
	"connie/internal/local/ipc"
	"connie/internal/pkg/privatefs"
	"golang.org/x/sys/unix"
)

type terminalLauncher struct {
	path   string
	prefix []string
	shell  bool
}

var tmuxTarget = regexp.MustCompile(`^[A-Za-z0-9_.-]+$`)

func findTerminal(ctx context.Context) terminalLauncher {
	if runtime.GOOS == "darwin" {
		script := "on run argv\ntell application \"Terminal\"\ndo script (item 1 of argv)\nactivate\nend tell\nend run"
		if info, err := os.Lstat("/Applications/iTerm.app"); err == nil && info.IsDir() {
			script = "on run argv\ntell application \"iTerm2\"\ncreate window with default profile command (item 1 of argv)\nactivate\nend tell\nend run"
		}
		return terminalLauncher{path: "/usr/bin/osascript", prefix: []string{"-e", script, "--"}, shell: true}
	}
	if os.Getenv("DISPLAY") != "" || os.Getenv("WAYLAND_DISPLAY") != "" {
		for _, candidate := range []terminalLauncher{{path: "gnome-terminal", prefix: []string{"--"}}, {path: "konsole", prefix: []string{"-e"}}, {path: "xterm", prefix: []string{"-e"}}} {
			if path, err := exec.LookPath(candidate.path); err == nil && filepath.IsAbs(path) {
				candidate.path = path
				return candidate
			}
		}
	}
	tmux, err := exec.LookPath("tmux")
	if err != nil || !filepath.IsAbs(tmux) {
		return terminalLauncher{}
	}
	deadline, cancel := context.WithTimeout(ctx, time.Second)
	defer cancel()
	cmd := exec.CommandContext(deadline, tmux, "list-clients", "-F", "#{client_session}")
	var out cappedOutput
	cmd.Stdout, cmd.Stderr = &out, io.Discard
	if cmd.Run() != nil {
		return terminalLauncher{}
	}
	session, _, _ := strings.Cut(strings.TrimSpace(out.String()), "\n")
	if !tmuxTarget.MatchString(session) {
		return terminalLauncher{}
	}
	return terminalLauncher{path: tmux, prefix: []string{"new-window", "-t", session + ":", "-n", "Connie Codex"}}
}

type terminalSession struct {
	conn   net.Conn
	output chan string
	ctx    context.Context
	cancel context.CancelFunc
}

func (t *terminalSession) close() {
	t.cancel()
	t.conn.Close()
}
func (t *terminalSession) send(text string) {
	if len(text) > 4000 {
		text = text[:4000]
	}
	text = strings.Map(func(r rune) rune {
		if r == '\n' || r == '\t' || !unicode.IsControl(r) {
			return r
		}
		return -1
	}, text)
	select {
	case t.output <- text:
	default:
	}
}

func (t terminalLauncher) launch(ctx, lifetime context.Context, dir string) (*terminalSession, error) {
	if t.path == "" {
		return nil, ErrUnavailable
	}
	if err := privatefs.CheckDirectory(dir); err != nil {
		return nil, err
	}
	path := filepath.Join(dir, "t-"+identity.ID()[:12]+".sock")
	l, err := net.ListenUnix("unix", &net.UnixAddr{Name: path, Net: "unix"})
	if err != nil {
		return nil, err
	}
	defer l.Close()
	if err = os.Chmod(path, 0600); err != nil {
		return nil, err
	}
	exe, err := os.Executable()
	if err != nil {
		return nil, err
	}
	exe, err = filepath.EvalSymlinks(exe)
	if err != nil {
		return nil, err
	}
	argv := []string{exe, "worker-terminal", path}
	if t.shell {
		for j, arg := range argv {
			argv[j] = "'" + strings.ReplaceAll(arg, "'", "'\\''") + "'"
		}
		argv = []string{strings.Join(argv, " ")}
	}
	args := append(append([]string{}, t.prefix...), argv...)
	cmd := exec.Command(t.path, args...)
	cmd.Env = []string{}
	for _, key := range []string{"PATH", "HOME", "LANG", "LC_ALL", "TERM", "DISPLAY", "WAYLAND_DISPLAY", "XDG_RUNTIME_DIR", "DBUS_SESSION_BUS_ADDRESS", "TMUX"} {
		if value, ok := os.LookupEnv(key); ok {
			cmd.Env = append(cmd.Env, key+"="+value)
		}
	}
	if err = cmd.Start(); err != nil {
		return nil, err
	}
	go func() { _ = cmd.Wait() }()
	deadline := time.Now().Add(7500 * time.Millisecond)
	if limit, ok := ctx.Deadline(); ok && limit.Before(deadline) {
		deadline = limit
	}
	l.SetDeadline(deadline)
	stop := context.AfterFunc(ctx, func() { l.SetDeadline(time.Now()) })
	defer stop()
	conn, err := l.AcceptUnix()
	if err != nil {
		return nil, err
	}
	if err := conn.SetReadDeadline(deadline); err != nil {
		conn.Close()
		return nil, err
	}
	var handshake [1]byte
	if _, err = io.ReadFull(conn, handshake[:]); err != nil || handshake[0] != 1 {
		conn.Close()
		return nil, ErrBinding
	}
	conn.SetReadDeadline(time.Time{})
	sessionCtx, cancel := context.WithCancel(lifetime)
	session := &terminalSession{conn: conn, output: make(chan string, 32), ctx: sessionCtx, cancel: cancel}
	go func() {
		defer session.close()
		for {
			select {
			case <-session.ctx.Done():
				return
			case text := <-session.output:
				if conn.SetWriteDeadline(time.Now().Add(2*time.Second)) != nil {
					return
				}
				if _, err := io.WriteString(conn, text); err != nil {
					return
				}
			}
		}
	}()
	return session, nil
}

// RunTerminal is the narrow entry point executed by the terminal launcher.
func RunTerminal(path string) error {
	if _, err := unix.IoctlGetWinsize(int(os.Stdin.Fd()), unix.TIOCGWINSZ); err != nil {
		return errors.New("visible terminal required")
	}
	if _, err := unix.IoctlGetWinsize(int(os.Stdout.Fd()), unix.TIOCGWINSZ); err != nil {
		return errors.New("visible terminal required")
	}
	if err := ipc.CheckSocket(path); err != nil {
		return err
	}
	conn, err := net.DialTimeout("unix", path, 2*time.Second)
	if err != nil {
		return err
	}
	defer conn.Close()
	if _, err = conn.Write([]byte{1}); err != nil {
		return err
	}
	go func() { _, _ = io.Copy(conn, os.Stdin); conn.Close() }()
	_, err = io.Copy(os.Stdout, conn)
	return err
}

func (r *Runtime) terminalInput(b *binding, t *terminalSession) {
	defer r.closeBinding(b)
	input := bufio.NewScanner(t.conn)
	input.Buffer(make([]byte, 4096), 16*1024)
	for input.Scan() {
		text := strings.TrimSpace(input.Text())
		r.mu.Lock()
		switch text {
		case "quit":
			r.mu.Unlock()
			return
		case "/delegate", "delegate":
			if !b.active && !b.startingTurn && b.reserved == "" {
				b.delegate = true
				t.send("Delegated input enabled.\n")
			}
			r.mu.Unlock()
		case "/takeover", "takeover":
			b.delegate = false
			b.interrupting = b.active || b.startingTurn
			proof, rpc, active := b.proof, b.rpc, b.active
			r.mu.Unlock()
			if active {
				ctx, cancel := context.WithTimeout(r.ctx, 5*time.Second)
				_ = rpc.InterruptTurn(ctx, proof.Thread, proof.Turn)
				cancel()
			}
			t.send("Human input enabled after the active turn stops.\n")
		default:
			canInput := text != "" && !b.delegate && b.reserved == ""
			session := b.proof.Session
			r.mu.Unlock()
			if projectName, ok := strings.CutPrefix(text, "start "); ok && r.bootstrap != nil {
				ctx, cancel := context.WithTimeout(r.ctx, 15*time.Second)
				err := r.bootstrap(ctx, session, projectName)
				cancel()
				if err != nil {
					t.send("Collaboration start was not confirmed.\n")
				} else {
					t.send("Collaboration wake accepted. Type delegate to accept tasks.\n")
				}
				continue
			}
			if canInput {
				if prompt, ok := strings.CutPrefix(text, "say "); ok {
					text = prompt
				}
				if _, err := r.startTurn(r.ctx, b, text, Spec{}); err != nil {
					t.send("Input was not confirmed.\n")
				}
			}
		}
	}
}

func (r *Runtime) closeBinding(b *binding) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.closeBindingLocked(b)
}

func (r *Runtime) closeBindingLocked(b *binding) {
	if b.closed {
		return
	}
	b.closed = true
	b.sessionApprovalID = ""
	b.routerSessionKey = ""
	if b.commandApproval != nil {
		b.commandApproval.cancel()
	}
	b.clearImages()
	b.replyMessageID = ""
	b.clearReplyText()
	for key, candidate := range r.binding {
		if candidate == b {
			delete(r.binding, key)
		}
	}
	if b.deadline != nil {
		b.deadline.Stop()
	}
	if b.terminal != nil {
		b.terminal.close()
	}
	if b.rpc != nil {
		b.rpc.Close()
	}
	b.active, b.startingTurn, b.proof.Verified = false, false, false
}

func (r *Runtime) EnableWorker(home, workspace string) {
	if r.mode == "mock" {
		return
	}
	worker := newRuntime(r.ctx, home, r.cwd, "app-server", "worker", false)
	worker.tools, worker.store, worker.bootstrap = r.tools, r.store, r.bootstrap
	worker.serverOrigin, worker.workerApprovalRequest = r.serverOrigin, r.workerApprovalRequest
	r.worker = worker
	r.workspace = workspace
	r.publishProfiles(nil, nil)
}

// Keep the previous complete capability set visible until both probes finish.
// A Router-only snapshot would cause the daemon to discard Worker deliveries.
func (r *Runtime) publishProfiles(router, worker *Runtime) {
	r.capsMu.Lock()
	defer r.capsMu.Unlock()
	if router != nil {
		r.binary, r.binaryInfo, r.caps = router.binary, router.binaryInfo, router.caps
	}
	if r.worker == nil {
		return
	}
	w := r.worker
	w.capsMu.Lock()
	defer w.capsMu.Unlock()
	if worker != nil {
		w.binary, w.binaryInfo, w.caps = worker.binary, worker.binaryInfo, worker.caps
	}
	r.caps.BackgroundSpawn, r.caps.BindExisting, r.caps.InputBusy = false, false, false
	r.caps.Exclusive, r.caps.Steer = false, false
	if w.caps.Resume {
		r.caps.BackgroundSpawn = true
		r.caps.BindExisting, r.caps.InputBusy = true, true
		r.caps.Exclusive, r.caps.Steer = true, true
		if r.caps.Resume {
			r.caps.State, r.caps.Reason = "ready", ""
		}
	} else if r.caps.Resume {
		r.caps.State = "degraded"
		r.caps.Reason = w.caps.Reason
	}
}

func (r *Runtime) Launch(ctx context.Context, s Spec) (Evidence, error) {
	return r.launchWorker(ctx, s, nil)
}

// ResumeWorker reopens a proven native thread for an existing background Worker.
func (r *Runtime) ResumeWorker(ctx context.Context, s Spec, thread string) (proof Evidence, err error) {
	if r.worker != nil && s.Space != "" {
		defer func() { r.worker.recordRecovery(s.Space, err == nil) }()
	}

	if !nativeID.MatchString(s.Session) || !nativeID.MatchString(thread) || s.Space == "" {
		return Evidence{}, ErrBinding
	}
	return r.bindWorker(ctx, s, nil, &thread)
}

func (r *Runtime) launchWorker(ctx context.Context, s Spec, launchTerminal func() (*terminalSession, error)) (Evidence, error) {
	return r.bindWorker(ctx, s, launchTerminal, nil)
}

func (r *Runtime) bindWorker(ctx context.Context, s Spec, launchTerminal func() (*terminalSession, error), resume *string) (Evidence, error) {
	if r.worker == nil || (launchTerminal == nil && !r.Probe().BackgroundSpawn) || !nativeID.MatchString(s.Launch) || !r.WithinWorkspace(s.CWD) {
		return Evidence{}, ErrUnavailable
	}
	wr := r.worker
	if s.Session == "" {
		s.Session = identity.ID()
	}
	if s.Claim == "" {
		s.Claim = s.Launch
	}
	b := &binding{pendingRole: s.WorkerRole, proof: Evidence{Spec: s, State: "starting"}, attachProof: identity.ID() + identity.ID()}
	if s.ApprovedSpawn && launchTerminal == nil {
		b.workspace = s.CWD
	}
	wr.mu.Lock()
	if wr.closed || wr.binding[s.Session] != nil || wr.binding[s.Claim] != nil || len(wr.binding) >= 48 {
		wr.mu.Unlock()
		return Evidence{}, ErrBinding
	}
	wr.binding[s.Session], wr.binding[s.Claim] = b, b
	wr.mu.Unlock()
	if launchTerminal != nil {
		term, err := launchTerminal()
		if err != nil {
			wr.closeBinding(b)
			return Evidence{}, err
		}
		wr.mu.Lock()
		if b.closed {
			wr.mu.Unlock()
			term.close()
			return Evidence{}, ErrUnavailable
		}
		b.terminal = term
		wr.mu.Unlock()
	}
	_, err := wr.openBinding(ctx, b, s.CWD, "worker", resume)
	if err != nil {
		wr.closeBinding(b)
		return Evidence{}, err
	}
	wr.mu.Lock()
	if !b.workerBinding(s.Session) {
		wr.closeBindingLocked(b)
		wr.mu.Unlock()
		return Evidence{}, ErrUnavailable
	}
	term := b.terminal
	b.delegate = term == nil
	b.proof.Visible, b.proof.Intervenable = term != nil, term != nil
	proof := b.proof
	wr.mu.Unlock()
	if term != nil {
		go wr.terminalInput(b, term)
		term.send("Connie Codex Worker. Type /delegate to accept tasks or /takeover for human input.\n")
	}
	return proof, nil
}

func (r *Runtime) WithinWorkspace(path string) bool {
	if !filepath.IsAbs(path) {
		return false
	}
	resolved, err := filepath.EvalSymlinks(path)
	if err != nil || path != resolved {
		return false
	}
	info, err := os.Stat(path)
	if err != nil || !info.IsDir() {
		return false
	}
	rel, err := filepath.Rel(r.workspace, path)
	return err == nil && rel != ".." && !strings.HasPrefix(rel, "../")
}

func (r *Runtime) Reserve(ctx context.Context, s Spec) error {
	if r.worker == nil || s.Task == "" {
		return ErrUnavailable
	}
	wr := r.worker
	wr.mu.Lock()
	defer wr.mu.Unlock()
	b := wr.binding[s.Session]
	if !b.workerBinding(s.Session) || !b.delegate || b.active || b.startingTurn || b.reserved != "" {
		return ErrBusy
	}
	b.reserved = s.Task
	return nil
}

func (r *Runtime) Start(ctx context.Context, s Spec) (Evidence, error) {
	if r.worker == nil || s.Claim == "" || s.Task == "" {
		return Evidence{}, ErrUnavailable
	}
	wr := r.worker
	wr.mu.Lock()
	b := wr.binding[s.Session]
	if !b.workerBinding(s.Session) || b.reserved != s.Task || !b.delegate || b.active || b.startingTurn ||
		wr.binding[s.Claim] != nil || b.workspace != "" && s.CWD != b.workspace {
		wr.mu.Unlock()
		return Evidence{}, ErrBinding
	}
	s.Launch = b.proof.Launch
	b.token = s.Credential
	s.Credential = ""
	b.preserveWorkerSessionApproval(s)
	b.proof.Spec = s
	b.proof.State, b.proof.Turn, b.proof.Summary = "starting", "", ""
	wr.binding[s.Claim] = b
	wr.mu.Unlock()
	return wr.startTurn(ctx, b, s.Text, s)
}

func (r *Runtime) Release(s Spec) error {
	if r.worker == nil {
		return ErrUnavailable
	}
	wr := r.worker
	wr.mu.Lock()
	defer wr.mu.Unlock()
	b := wr.binding[s.Session]
	if b == nil {
		return nil
	}
	if b.reserved != s.Task || s.Task == "" {
		return nil
	}
	if b.active || b.startingTurn {
		return ErrBusy
	}
	b.reserved, b.proof.Task, b.proof.Turn = "", "", ""
	b.proof.State = "running"
	if s.Claim != "" && wr.binding[s.Claim] == b {
		delete(wr.binding, s.Claim)
	}
	return nil
}

func (r *Runtime) Attachment(session string) (Evidence, string, error) {
	if r.worker == nil {
		return Evidence{}, "", ErrUnavailable
	}
	wr := r.worker
	wr.mu.Lock()
	b := wr.binding[session]
	if !b.workerBinding(session) || b.active || b.startingTurn || b.reserved != "" {
		wr.mu.Unlock()
		return Evidence{}, "", ErrUnavailable
	}
	proof, secret := b.proof, b.attachProof
	wr.mu.Unlock()
	proof.SessionName = CodexThreadName(wr.home, proof.Thread)
	return proof, secret, nil
}

func (r *Runtime) Takeover(ctx context.Context, session string) error {
	if r.worker == nil {
		return ErrUnavailable
	}
	wr := r.worker
	wr.mu.Lock()
	b := wr.binding[session]
	if !b.workerBinding(session) || !b.proof.Intervenable {
		wr.mu.Unlock()
		return ErrUnavailable
	}
	b.delegate = false
	b.interrupting = b.active || b.startingTurn
	rpc, proof, active := b.rpc, b.proof, b.active
	wr.mu.Unlock()
	if active {
		return rpc.InterruptTurn(ctx, proof.Thread, proof.Turn)
	}
	return nil
}

func (r *Runtime) ConfigureBootstrap(fn func(ctx context.Context, session, goal string) error) {
	r.bootstrap = fn
}

func (r *Runtime) WorkerGrant(session string) (Evidence, string, error) {
	if r.worker == nil {
		return Evidence{}, "", ErrUnavailable
	}
	wr := r.worker
	wr.mu.Lock()
	defer wr.mu.Unlock()
	b := wr.binding[session]
	if !b.workerBinding(session) {
		return Evidence{}, "", ErrBinding
	}
	return b.proof, b.attachProof, nil
}

// workerBinding checks the live, owned session under the Worker runtime mutex.
func (b *binding) workerBinding(session string) bool {
	if b == nil || b.closed || b.retired || session == "" || b.proof.Session != session || !b.proof.Verified ||
		!b.proof.Owned || b.proof.Thread == "" || b.attachProof == "" || b.rpc == nil {
		return false
	}
	select {
	case <-b.rpc.Done():
		return false
	default:
		return true
	}
}
