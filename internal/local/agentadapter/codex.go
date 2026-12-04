package agentadapter

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os/exec"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"
)

const FrameLimit = 1024 * 1024
const concurrency = 16
const CommandApprovalMethod = "item/commandExecution/requestApproval"

type Handler func(ctx context.Context, method string, raw json.RawMessage) (any, error)

// Notifications selects the native events a caller consumes. Accept runs on
// the reader and must return promptly without waiting for an RPC.
type Notifications struct {
	Accept func(method string, raw json.RawMessage) bool
	Handle func(method string, raw json.RawMessage)
}

type frame struct {
	Version string          `json:"jsonrpc,omitempty"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method,omitempty"`
	Params  json.RawMessage `json:"params,omitempty"`
	Result  json.RawMessage `json:"result,omitempty"`
	Error   *rpcError       `json:"error,omitempty"`
}
type rpcError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

var ErrClosed = errors.New("Codex RPC closed")
var ErrRejected = errors.New("Codex rejected RPC request")
var ErrBeforeSend = errors.New("Codex RPC request was not queued")

type Client struct {
	readDone  chan struct{}
	ctx       context.Context
	cancel    context.CancelFunc
	stdout    io.ReadCloser
	stdin     io.WriteCloser
	output    chan []byte
	reverse   chan frame
	notify    chan frame
	slots     chan struct{}
	next      atomic.Uint64
	mu        sync.Mutex
	pending   map[string]chan frame
	onRequest Handler
	events    Notifications
}

func start(ctx context.Context, cmd *exec.Cmd, handler Handler, events Notifications) (*Client, error) {
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	stdin, err := cmd.StdinPipe()
	if err != nil {
		stdout.Close()
		return nil, err
	}
	cmd.Stderr = io.Discard
	if err := cmd.Start(); err != nil {
		stdout.Close()
		stdin.Close()
		return nil, err
	}
	c := New(ctx, stdout, stdin, handler, events)
	go func() { <-c.ctx.Done(); _ = cmd.Process.Kill() }()
	go func() { <-c.readDone; _ = cmd.Wait(); c.Close() }()
	return c, nil
}

func New(ctx context.Context, stdout io.ReadCloser, stdin io.WriteCloser, handler Handler, events Notifications) *Client {
	ctx, cancel := context.WithCancel(ctx)
	c := &Client{ctx: ctx, cancel: cancel, stdout: stdout, stdin: stdin, output: make(chan []byte, 32),
		reverse: make(chan frame, concurrency), notify: make(chan frame, 64), slots: make(chan struct{}, concurrency),
		pending: make(map[string]chan frame), readDone: make(chan struct{}), onRequest: handler, events: events}
	go c.read()
	go c.write()
	if events.Handle != nil {
		go c.handleNotifications()
	}
	for range 4 {
		go c.handleReverse()
	}
	go func() { <-ctx.Done(); stdout.Close(); stdin.Close() }()
	return c
}

func (c *Client) Close()                { c.cancel() }
func (c *Client) Done() <-chan struct{} { return c.ctx.Done() }

func (c *Client) enqueue(ctx context.Context, f frame) error {
	if ctx.Err() != nil || c.ctx.Err() != nil {
		return ErrBeforeSend
	}
	raw, err := json.Marshal(f)
	if err != nil {
		return err
	}
	if len(raw) > FrameLimit {
		return ErrBeforeSend
	}
	select {
	case c.output <- append(raw, '\n'):
		return nil
	case <-ctx.Done():
		return ErrBeforeSend
	case <-c.ctx.Done():
		return ErrBeforeSend
	}
}

func (c *Client) Notify(ctx context.Context, method string, params any) error {
	raw, err := json.Marshal(params)
	if err != nil {
		return err
	}
	return c.enqueue(ctx, frame{Method: method, Params: raw})
}

func (c *Client) Call(ctx context.Context, method string, params, out any) error {
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	select {
	case c.slots <- struct{}{}:
	case <-c.ctx.Done():
		return ErrBeforeSend
	case <-ctx.Done():
		return ErrBeforeSend
	}
	defer func() { <-c.slots }()
	id, _ := json.Marshal(c.next.Add(1))
	key := string(id)
	reply := make(chan frame, 1)
	c.mu.Lock()
	c.pending[key] = reply
	c.mu.Unlock()
	defer func() { c.mu.Lock(); delete(c.pending, key); c.mu.Unlock() }()
	raw, err := json.Marshal(params)
	if err != nil {
		return err
	}
	if err = c.enqueue(ctx, frame{ID: id, Method: method, Params: raw}); err != nil {
		return err
	}
	var response frame
	select {
	case response = <-reply:
	case <-ctx.Done():
		c.Close()
		return ctx.Err()
	case <-c.ctx.Done():
		// A complete reply may have arrived just before native stdout closed.
		select {
		case response = <-reply:
		default:
			return ErrClosed
		}
	}
	if response.Error != nil {
		return ErrRejected
	}
	if out == nil {
		return nil
	}
	return json.Unmarshal(response.Result, out)
}

func validID(raw json.RawMessage) bool {
	if len(raw) == 0 || len(raw) > 256 {
		return false
	}
	var n uint64
	var s string
	return raw[0] == '"' && json.Unmarshal(raw, &s) == nil && s != "" ||
		raw[0] >= '0' && raw[0] <= '9' && json.Unmarshal(raw, &n) == nil
}

func (c *Client) read() {
	defer close(c.readDone)
	defer c.Close()
	reader := bufio.NewReaderSize(c.stdout, FrameLimit+2)
	for {
		line, err := reader.ReadSlice('\n')
		if err != nil || len(line) > FrameLimit+1 || !utf8.Valid(line) {
			return
		}
		var f frame
		if json.Unmarshal(line, &f) != nil || (f.Version != "" && f.Version != "2.0") {
			return
		}
		if f.Method != "" {
			if len(f.ID) == 0 {
				if c.events.Handle == nil || c.events.Accept != nil && !c.events.Accept(f.Method, f.Params) {
					continue
				}
				select {
				case c.notify <- f:
				default:
					return
				}
			} else {
				if !validID(f.ID) {
					return
				}
				select {
				case c.reverse <- f:
				default:
					return
				}
			}
			continue
		}
		if !validID(f.ID) || (f.Error == nil) == (len(f.Result) == 0) {
			return
		}
		c.mu.Lock()
		waiter := c.pending[string(f.ID)]
		delete(c.pending, string(f.ID))
		c.mu.Unlock()
		if waiter != nil {
			waiter <- f
		}
	}
}
func (c *Client) write() {
	defer c.Close()
	for {
		select {
		case <-c.ctx.Done():
			return
		case raw := <-c.output:
			if n, err := c.stdin.Write(raw); err != nil || n != len(raw) {
				return
			}
		}
	}
}
func (c *Client) handleNotifications() {
	for {
		select {
		case <-c.ctx.Done():
			return
		case f := <-c.notify:
			c.events.Handle(f.Method, f.Params)
		}
	}
}
func (c *Client) handleReverse() {
	for {
		select {
		case <-c.ctx.Done():
			return
		case f := <-c.reverse:
			timeout := 15 * time.Second
			if f.Method == CommandApprovalMethod {
				timeout = 2*time.Minute + 15*time.Second
			}
			ctx, cancel := context.WithTimeout(c.ctx, timeout)
			reply := frame{ID: f.ID}
			if c.onRequest == nil {
				reply.Error = &rpcError{-32601, "method unavailable"}
			} else {
				result, err := c.onRequest(ctx, f.Method, f.Params)
				if err == nil {
					reply.Result, err = json.Marshal(result)
				}
				if err != nil {
					reply.Error = &rpcError{-32603, "request failed"}
				}
			}
			err := c.enqueue(ctx, reply)
			cancel()
			if err != nil {
				c.Close()
				return
			}
		}
	}
}

func StartCodex(ctx context.Context, cmd *exec.Cmd, handler Handler, events Notifications) (Session, error) {
	return start(ctx, cmd, handler, events)
}

func (c *Client) Initialize(ctx context.Context) (Identity, error) {
	var result Identity
	err := c.Call(ctx, "initialize", map[string]any{
		"clientInfo":   map[string]string{"name": "connie", "title": "Connie", "version": "1.0.0"},
		"capabilities": map[string]bool{"experimentalApi": true},
	}, &result)
	return result, err
}

func (c *Client) Initialized(ctx context.Context) error {
	return c.Notify(ctx, "initialized", nil)
}

func (c *Client) ReadConfig(ctx context.Context, cwd string) (Config, error) {
	var response struct{ Config Config }
	err := c.Call(ctx, "config/read", map[string]any{"includeLayers": false, "cwd": cwd}, &response)
	return response.Config, err
}

func (c *Client) ListThreads(ctx context.Context, cwd string) (ThreadPage, error) {
	var page ThreadPage
	err := c.Call(ctx, "thread/list", map[string]any{"cwd": cwd, "limit": 2, "archived": false}, &page)
	return page, err
}

func (c *Client) StartThread(ctx context.Context, params map[string]any) (ThreadDetails, error) {
	var response ThreadDetails
	err := c.Call(ctx, "thread/start", params, &response)
	return response, err
}

func (c *Client) ResumeThread(ctx context.Context, params map[string]any) (ThreadDetails, error) {
	var response ThreadDetails
	err := c.Call(ctx, "thread/resume", params, &response)
	return response, err
}

func (c *Client) StartTurn(ctx context.Context, thread, text, localWorkspace string, paths ...string) (string, error) {
	input := textInput(text)
	if len(paths) != 0 && text == "" {
		input = nil
	}
	for _, path := range paths {
		input = append(input, map[string]any{"type": "localImage", "path": path})
	}
	var response struct{ Turn struct{ ID string } }
	params := map[string]any{"threadId": thread, "input": input}
	if localWorkspace != "" {
		// A resumed thread may have started with the local environment disabled.
		params["environments"] = []map[string]any{{
			"environmentId": "local", "cwd": localWorkspace, "runtimeWorkspaceRoots": []string{localWorkspace},
		}}
	}
	err := c.Call(ctx, "turn/start", params, &response)
	return response.Turn.ID, err
}

func (c *Client) SteerTurn(ctx context.Context, thread, turn, text string) (string, error) {
	var ack struct{ TurnID string }
	err := c.Call(ctx, "turn/steer", map[string]any{"threadId": thread, "expectedTurnId": turn, "input": textInput(text)}, &ack)
	return ack.TurnID, err
}

func (c *Client) InterruptTurn(ctx context.Context, thread, turn string) error {
	return c.Call(ctx, "turn/interrupt", map[string]string{"threadId": thread, "turnId": turn}, nil)
}

func textInput(text string) []map[string]any {
	return []map[string]any{{"type": "text", "text": text, "text_elements": []any{}}}
}
