// Package mcp runs MCP servers ([mcp_servers.*] in config.toml) and calls their tools: each is a
// program lobsta starts and talks to over its stdin and stdout, with JSON-RPC messages one per
// line. Only tools are used; the servers' prompts and resources are not.
//
// A server is started once and shared by every chat. If it dies, the next call starts it again.
package mcp

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/nochinsky/lobsta/internal/config"
	"github.com/nochinsky/lobsta/internal/version"
)

// Protocol versions: lobsta asks for Legacy with the initialize handshake, and falls back to
// Modern (stateless: the version in every request's _meta) if a server refuses that.
const (
	Legacy = "2025-11-25"
	Modern = "2026-07-28"
)

// Timeouts; tests shorten them.
var (
	StartTimeout = 30 * time.Second // to start and list the tools
	CallTimeout  = 2 * time.Minute  // per tool call
	CloseGrace   = 2 * time.Second  // after stdin closes, before the server is killed
)

// Tool is one of a server's tools, as it describes it.
type Tool struct {
	Name        string          `json:"name"`
	Description string          `json:"description"`
	InputSchema json.RawMessage `json:"inputSchema"`
}

// Server is a running MCP server.
type Server struct {
	cfg   config.MCP
	tools []Tool

	mu   sync.Mutex // guards proc
	proc *process
}

// Start starts a server and reads its tools.
func Start(ctx context.Context, cfg config.MCP) (*Server, error) {
	s := &Server{cfg: cfg}
	p, tools, err := s.launch(ctx, true)
	if err != nil {
		return nil, err
	}
	s.proc, s.tools = p, tools
	return s, nil
}

// StartAll starts the servers at once; errs[i] is servers' i failure, when servers[i] is nil.
func StartAll(ctx context.Context, cfgs []config.MCP) (servers []*Server, errs []error) {
	servers, errs = make([]*Server, len(cfgs)), make([]error, len(cfgs))
	var wg sync.WaitGroup
	for i, cfg := range cfgs {
		wg.Add(1)
		go func() {
			defer wg.Done()
			servers[i], errs[i] = Start(ctx, cfg)
		}()
	}
	wg.Wait()
	return servers, errs
}

// Running is the servers that started (StartAll's servers without the nils).
func Running(servers []*Server) []*Server {
	var out []*Server
	for _, s := range servers {
		if s != nil {
			out = append(out, s)
		}
	}
	return out
}

// CloseAll stops the servers that started.
func CloseAll(servers []*Server) {
	for _, s := range Running(servers) {
		s.Close()
	}
}

// Name is the server's name in config.toml.
func (s *Server) Name() string { return s.cfg.Name }

// Config is the server's [mcp_servers.NAME] table.
func (s *Server) Config() config.MCP { return s.cfg }

// Tools are the tools the server offered when it started.
func (s *Server) Tools() []Tool { return s.tools }

// Call runs a tool. Its text is what the tool answered; isError says the tool reported a
// failure (shown to the model like any answer). err is a failure to get an answer at all.
func (s *Server) Call(ctx context.Context, name string, args json.RawMessage) (text string, isError bool, err error) {
	p, err := s.running(ctx)
	if err != nil {
		return "", false, err
	}
	ctx, cancel := context.WithTimeout(ctx, CallTimeout)
	defer cancel()
	raw, err := p.request(ctx, "tools/call", map[string]any{"name": name, "arguments": args})
	if errors.Is(err, context.DeadlineExceeded) {
		return "", false, fmt.Errorf("the %s server didn't answer within %s", s.cfg.Name, CallTimeout)
	}
	if err != nil {
		return "", false, err
	}
	var result struct {
		Content []struct {
			Type     string
			Text     string
			Resource struct{ Text, URI string }
		}
		StructuredContent json.RawMessage
		IsError           bool
	}
	if err := json.Unmarshal(raw, &result); err != nil {
		return "", false, fmt.Errorf("the %s server answered something that isn't a tool result", s.cfg.Name)
	}
	var parts []string
	for _, c := range result.Content {
		switch {
		case c.Type == "text":
			parts = append(parts, c.Text)
		case c.Type == "resource" && c.Resource.Text != "":
			parts = append(parts, c.Resource.Text)
		case c.Type == "resource_link" || c.Type == "resource":
			parts = append(parts, fmt.Sprintf("[%s not shown: %s]", c.Type, c.Resource.URI))
		default:
			parts = append(parts, fmt.Sprintf("[%s not shown]", c.Type))
		}
	}
	if len(parts) == 0 && len(result.StructuredContent) > 0 {
		parts = append(parts, string(result.StructuredContent))
	}
	return strings.Join(parts, "\n\n"), result.IsError, nil
}

// Close stops the server.
func (s *Server) Close() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.proc != nil {
		s.proc.close()
		s.proc = nil
	}
}

// running is the server's process, started again if it died.
func (s *Server) running(ctx context.Context) (*process, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.proc != nil && !s.proc.dead() {
		return s.proc, nil
	}
	if s.proc != nil {
		s.proc.close()
		s.proc = nil
	}
	p, _, err := s.launch(ctx, false)
	if err != nil {
		return nil, err
	}
	s.proc = p
	return p, nil
}

// launch starts the program and does the handshake; listTools also reads the tool list.
func (s *Server) launch(ctx context.Context, listTools bool) (*process, []Tool, error) {
	ctx, cancel := context.WithTimeout(ctx, StartTimeout)
	defer cancel()
	p, err := spawn(s.cfg)
	if err != nil {
		return nil, nil, err
	}
	fail := func(err error) (*process, []Tool, error) {
		p.close()
		if errors.Is(err, context.DeadlineExceeded) {
			err = fmt.Errorf("the %s server didn't answer within %s%s", s.cfg.Name, StartTimeout, p.stderr.last())
		}
		return nil, nil, err
	}
	if err := p.handshake(ctx); err != nil {
		return fail(err)
	}
	var tools []Tool
	cursor := ""
	for listTools {
		params := map[string]any{}
		if cursor != "" {
			params["cursor"] = cursor
		}
		raw, err := p.request(ctx, "tools/list", params)
		if err != nil {
			return fail(err)
		}
		var page struct {
			Tools      []Tool
			NextCursor string
		}
		if err := json.Unmarshal(raw, &page); err != nil {
			return fail(fmt.Errorf("the %s server's tool list is not valid: %v", s.cfg.Name, err))
		}
		tools = append(tools, page.Tools...)
		if cursor = page.NextCursor; cursor == "" || len(tools) > 1000 {
			break
		}
	}
	return p, tools, nil
}

// ---------- the process ----------

type process struct {
	name   string
	cmd    *exec.Cmd
	stdin  io.WriteCloser
	stderr *tail
	modern bool // speaks 2026-07-28: every request carries the version in _meta

	wmu     sync.Mutex // one message at a time on stdin
	pmu     sync.Mutex // guards pending and next
	pending map[int64]chan reply
	next    int64
	exited  chan struct{} // closed once the program has ended
	exitErr error
}

type reply struct {
	Result json.RawMessage
	Error  *struct {
		Code    int
		Message string
	}
}

// errMethod is JSON-RPC's "method not found".
const errMethod = -32601

// BasicEnv is what a server gets from lobsta's environment without asking (env_vars adds to
// it): enough to find programs, files and the locale, and none of lobsta's secrets, such as a
// model's API key in its api_key_env variable.
var BasicEnv = []string{"HOME", "USER", "LOGNAME", "PATH", "SHELL", "LANG", "LANGUAGE", "LC_ALL", "LC_CTYPE",
	"TERM", "TMPDIR", "TZ", "XDG_CONFIG_HOME", "XDG_DATA_HOME", "XDG_CACHE_HOME", "XDG_STATE_HOME", "XDG_RUNTIME_DIR"}

// environment is the server's: the basic variables and its env_vars from lobsta's, then its env.
func environment(cfg config.MCP) []string {
	var env []string
	for _, name := range append(slices.Clone(BasicEnv), cfg.EnvVars...) {
		if v, ok := os.LookupEnv(name); ok {
			env = append(env, name+"="+v)
		}
	}
	for k, v := range cfg.Env {
		env = append(env, k+"="+v)
	}
	return env
}

func spawn(cfg config.MCP) (*process, error) {
	cmd := exec.Command(cfg.Command, cfg.Args...)
	cmd.Env = environment(cfg)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true} // so close() also ends its children
	cmd.WaitDelay = time.Second                           // a child left holding stderr doesn't block Wait
	p := &process{name: cfg.Name, cmd: cmd, stderr: &tail{}, pending: map[int64]chan reply{}, exited: make(chan struct{})}
	cmd.Stderr = p.stderr
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, err
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	if err := cmd.Start(); errors.Is(err, exec.ErrNotFound) {
		return nil, fmt.Errorf("cannot start the %s server: %s isn't installed, or isn't on lobsta's PATH "+
			"(then give its full path, such as ~/go/bin/%[2]s after go install)", cfg.Name, cfg.Command)
	} else if err != nil {
		return nil, fmt.Errorf("cannot start the %s server (%s): %v", cfg.Name, cfg.Command, err)
	}
	p.stdin = stdin
	go p.read(stdout)
	return p, nil
}

// read delivers the server's answers until its output ends, then waits for it to exit.
func (p *process) read(stdout io.Reader) {
	in := bufio.NewReader(stdout)
	for {
		line, err := in.ReadBytes('\n')
		if line = bytes.TrimSpace(line); len(line) > 0 {
			p.handle(line)
		}
		if err != nil {
			break
		}
	}
	p.exitErr = p.cmd.Wait()
	syscall.Kill(-p.cmd.Process.Pid, syscall.SIGKILL) // whatever it left running
	close(p.exited)
	p.pmu.Lock()
	for id, ch := range p.pending {
		close(ch)
		delete(p.pending, id)
	}
	p.pmu.Unlock()
}

func (p *process) handle(line []byte) {
	var m struct {
		ID     json.RawMessage
		Method string
		reply
	}
	if json.Unmarshal(line, &m) != nil {
		return // not a message: some servers print other things on stdout
	}
	if m.Method != "" {
		if len(m.ID) > 0 && string(m.ID) != "null" { // a request from the server
			if m.Method == "ping" {
				p.send(map[string]any{"jsonrpc": "2.0", "id": m.ID, "result": map[string]any{}})
			} else {
				p.send(map[string]any{"jsonrpc": "2.0", "id": m.ID,
					"error": map[string]any{"code": errMethod, "message": "lobsta does not support " + m.Method}})
			}
		}
		return // notifications need nothing: the tools are read once, at the start
	}
	var id int64
	if json.Unmarshal(m.ID, &id) != nil {
		return
	}
	p.pmu.Lock()
	ch := p.pending[id]
	delete(p.pending, id)
	p.pmu.Unlock()
	if ch != nil {
		ch <- m.reply
	}
}

func (p *process) send(msg map[string]any) error {
	data, err := json.Marshal(msg)
	if err != nil {
		return err
	}
	p.wmu.Lock()
	defer p.wmu.Unlock()
	_, err = p.stdin.Write(append(data, '\n'))
	return err
}

// meta adds what a modern request carries in _meta.
func (p *process) meta(params map[string]any) map[string]any {
	if p.modern {
		params["_meta"] = map[string]any{
			"io.modelcontextprotocol/protocolVersion":    Modern,
			"io.modelcontextprotocol/clientCapabilities": map[string]any{},
		}
	}
	return params
}

// request sends a request and waits for its answer. When ctx ends first, the server is told
// to stop working on it.
func (p *process) request(ctx context.Context, method string, params map[string]any) (json.RawMessage, error) {
	if p.dead() {
		return nil, p.stopped()
	}
	ch := make(chan reply, 1)
	p.pmu.Lock()
	p.next++
	id := p.next
	p.pending[id] = ch
	p.pmu.Unlock()
	if err := p.send(map[string]any{"jsonrpc": "2.0", "id": id, "method": method, "params": p.meta(params)}); err != nil {
		p.forget(id)
		return nil, p.stopped()
	}
	answer := func(r reply, ok bool) (json.RawMessage, error) {
		if !ok {
			return nil, p.stopped()
		}
		if r.Error != nil {
			return nil, &rpcError{p.name, r.Error.Code, r.Error.Message}
		}
		return r.Result, nil
	}
	select {
	case r, ok := <-ch:
		return answer(r, ok)
	case <-p.exited: // it may have ended before this request was registered
		select {
		case r, ok := <-ch:
			return answer(r, ok)
		default:
			p.forget(id)
			return nil, p.stopped()
		}
	case <-ctx.Done():
		p.forget(id)
		p.send(map[string]any{"jsonrpc": "2.0", "method": "notifications/cancelled",
			"params": p.meta(map[string]any{"requestId": id, "reason": "stopped"})})
		return nil, ctx.Err()
	}
}

func (p *process) forget(id int64) {
	p.pmu.Lock()
	delete(p.pending, id)
	p.pmu.Unlock()
}

type rpcError struct {
	server  string
	Code    int
	Message string
}

func (e *rpcError) Error() string { return fmt.Sprintf("the %s server: %s", e.server, e.Message) }

// handshake opens the session: initialize, or for a server that refuses it, the modern
// stateless form.
func (p *process) handshake(ctx context.Context) error {
	_, err := p.request(ctx, "initialize", map[string]any{
		"protocolVersion": Legacy,
		"capabilities":    map[string]any{},
		"clientInfo":      map[string]any{"name": "lobsta", "version": version.Version},
	})
	var rpc *rpcError
	if errors.As(err, &rpc) {
		p.modern = true
		raw, discoverErr := p.request(ctx, "server/discover", map[string]any{})
		if errors.As(discoverErr, new(*rpcError)) {
			return err // it speaks neither: initialize's error says more
		}
		if discoverErr != nil {
			return discoverErr
		}
		var found struct{ SupportedVersions []string }
		json.Unmarshal(raw, &found)
		if !slices.Contains(found.SupportedVersions, Modern) {
			return fmt.Errorf("the %s server speaks none of lobsta's MCP versions (%s, %s): it supports %s",
				p.name, Legacy, Modern, strings.Join(found.SupportedVersions, ", "))
		}
		return nil
	}
	if err != nil {
		return err
	}
	return p.send(map[string]any{"jsonrpc": "2.0", "method": "notifications/initialized"})
}

func (p *process) dead() bool {
	select {
	case <-p.exited:
		return true
	default:
		return false
	}
}

// stopped is the error for a server that ended, with the last thing it wrote on stderr.
func (p *process) stopped() error {
	select {
	case <-p.exited:
	case <-time.After(time.Second): // its output closed; it is exiting
	}
	why := "stopped"
	if p.dead() && p.exitErr != nil {
		why += " (" + p.exitErr.Error() + ")"
	}
	return fmt.Errorf("the %s server %s%s", p.name, why, p.stderr.last())
}

// close ends the program: stdin closes (MCP's way to ask a server to stop), then it is killed.
func (p *process) close() {
	p.stdin.Close()
	select {
	case <-p.exited:
	case <-time.After(CloseGrace):
		syscall.Kill(-p.cmd.Process.Pid, syscall.SIGKILL)
		<-p.exited
	}
}

// tail keeps the end of what a server writes on stderr, for error messages. It is never
// logged: it can contain anything, message text included.
type tail struct {
	mu   sync.Mutex
	data []byte
}

const tailSize = 4096

func (t *tail) Write(b []byte) (int, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.data = append(t.data, b...)
	if len(t.data) > tailSize {
		t.data = t.data[len(t.data)-tailSize:]
	}
	return len(b), nil
}

// last is ": <the last line it wrote>", or "" if it wrote nothing.
func (t *tail) last() string {
	t.mu.Lock()
	defer t.mu.Unlock()
	lines := strings.Split(strings.TrimSpace(string(t.data)), "\n")
	line := strings.TrimSpace(lines[len(lines)-1])
	if line == "" {
		return ""
	}
	if r := []rune(line); len(r) > 300 {
		line = string(r[:300]) + "…"
	}
	return ": " + line
}
