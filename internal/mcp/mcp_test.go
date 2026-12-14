package mcp

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/nochinsky/lobsta/internal/config"
)

// The test binary doubles as a fake MCP server: LOBSTA_FAKE_MCP names how it behaves, and it
// writes what it was told into LOBSTA_FAKE_MCP_DIR.
func TestMain(m *testing.M) {
	switch mode := os.Getenv("LOBSTA_FAKE_MCP"); mode {
	case "":
		os.Exit(m.Run())
	case "sleep":
		time.Sleep(time.Minute)
	default:
		fakeServer(mode, os.Getenv("LOBSTA_FAKE_MCP_DIR"))
	}
	os.Exit(0)
}

func fakeServer(mode, dir string) {
	note := func(name, text string) {
		f, _ := os.OpenFile(filepath.Join(dir, name), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
		f.WriteString(text + "\n")
		f.Close()
	}
	var mu sync.Mutex
	send := func(msg map[string]any) {
		data, _ := json.Marshal(msg)
		mu.Lock()
		os.Stdout.Write(append(data, '\n'))
		mu.Unlock()
	}
	answer := func(id json.RawMessage, result any) {
		send(map[string]any{"jsonrpc": "2.0", "id": id, "result": result})
	}
	fail := func(id json.RawMessage, code int, msg string) {
		send(map[string]any{"jsonrpc": "2.0", "id": id, "error": map[string]any{"code": code, "message": msg}})
	}
	text := func(s string) []map[string]any { return []map[string]any{{"type": "text", "text": s}} }
	if mode == "group" { // leaves a child running and ignores the end of its input
		child := exec.Command(os.Args[0])
		child.Env = append(os.Environ(), "LOBSTA_FAKE_MCP=sleep")
		child.Start()
		note("pids", strconv.Itoa(os.Getpid())+" "+strconv.Itoa(child.Process.Pid))
	}
	fmt.Println("not JSON: a banner some servers print") // must be skipped
	send(map[string]any{"jsonrpc": "2.0", "id": "s1", "method": "roots/list"})
	in := bufio.NewScanner(os.Stdin)
	in.Buffer(nil, 1<<20)
	var calls sync.WaitGroup
	for in.Scan() {
		var m struct {
			ID     json.RawMessage
			Method string
			Params struct {
				Name      string
				Arguments map[string]any
				Cursor    string
				RequestID json.RawMessage `json:"requestId"`
				Meta      map[string]any  `json:"_meta"`
			}
			Error *struct{ Code int }
		}
		json.Unmarshal(in.Bytes(), &m)
		if m.Method == "" {
			if m.Error != nil {
				note("log", fmt.Sprintf("client answered %s with %d", m.ID, m.Error.Code))
			}
			continue
		}
		note("log", m.Method)
		if mode == "modern" && m.Params.Meta["io.modelcontextprotocol/protocolVersion"] != Modern && m.Method != "initialize" {
			fail(m.ID, -32602, "_meta needs the protocol version")
			continue
		}
		switch m.Method {
		case "initialize":
			switch mode {
			case "mute":
			case "modern":
				fail(m.ID, -32601, "unknown method initialize")
			case "ancient":
				fail(m.ID, -32602, "unsupported protocol version")
			default:
				answer(m.ID, map[string]any{"protocolVersion": Legacy, "capabilities": map[string]any{"tools": map[string]any{}},
					"serverInfo": map[string]any{"name": "fake", "version": "1"}})
			}
		case "server/discover":
			if mode == "ancient" {
				fail(m.ID, -32601, "unknown method server/discover")
			} else {
				answer(m.ID, map[string]any{"supportedVersions": []string{Modern}, "capabilities": map[string]any{}})
			}
		case "notifications/cancelled":
			note("cancelled", string(m.Params.RequestID))
		case "tools/list":
			if m.Params.Cursor == "" {
				answer(m.ID, map[string]any{"tools": []map[string]any{{"name": "echo", "description": "Says it back",
					"inputSchema": map[string]any{"type": "object"}}}, "nextCursor": "2"})
			} else {
				answer(m.ID, map[string]any{"tools": []map[string]any{{"name": "slow", "inputSchema": map[string]any{"type": "object"}}}})
			}
		case "tools/call":
			calls.Add(1)
			go func() {
				defer calls.Done()
				switch m.Params.Name {
				case "echo":
					data, _ := json.Marshal(m.Params.Arguments)
					answer(m.ID, map[string]any{"content": text(string(data))})
				case "fail":
					answer(m.ID, map[string]any{"content": text("no such title"), "isError": true})
				case "mixed":
					answer(m.ID, map[string]any{"content": []map[string]any{{"type": "text", "text": "a cover:"},
						{"type": "image", "data": "AAAA", "mimeType": "image/png"},
						{"type": "resource", "resource": map[string]any{"uri": "x://notes", "text": "the notes"}}}})
				case "structured":
					answer(m.ID, map[string]any{"content": []any{}, "structuredContent": map[string]any{"n": 1}})
				case "slow":
					time.Sleep(time.Duration(m.Params.Arguments["ms"].(float64)) * time.Millisecond)
					answer(m.ID, map[string]any{"content": text("slow done")})
				case "die":
					fmt.Fprintln(os.Stderr, "starting up\nboom: no token")
					os.Exit(3)
				}
			}()
		default:
			fail(m.ID, -32601, "unknown method "+m.Method)
		}
	}
	if mode == "group" {
		time.Sleep(time.Minute) // ignores the end of its input: it must be killed
	}
	calls.Wait()
}

func fake(t *testing.T, mode string) (config.MCP, string) {
	dir := t.TempDir()
	return config.MCP{Name: "fake", Command: os.Args[0],
		Env: map[string]string{"LOBSTA_FAKE_MCP": mode, "LOBSTA_FAKE_MCP_DIR": dir}}, dir
}

// quickClose shortens the wait for a server still busy with a slow call when the test ends.
func quickClose(t *testing.T) {
	grace := CloseGrace
	CloseGrace = 100 * time.Millisecond
	t.Cleanup(func() { CloseGrace = grace }) // after the server's own cleanup
}

func start(t *testing.T, cfg config.MCP) *Server {
	t.Helper()
	s, err := Start(context.Background(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Close)
	return s
}

func read(t *testing.T, dir, name string) string {
	data, _ := os.ReadFile(filepath.Join(dir, name))
	return string(data)
}

func call(t *testing.T, s *Server, name, args string) (string, bool, error) {
	t.Helper()
	return s.Call(context.Background(), name, json.RawMessage(args))
}

func TestStartAndCall(t *testing.T) {
	cfg, dir := fake(t, "ok")
	s := start(t, cfg)
	if tools := s.Tools(); len(tools) != 2 || tools[0].Name != "echo" || tools[0].Description != "Says it back" ||
		string(tools[0].InputSchema) != `{"type":"object"}` || tools[1].Name != "slow" {
		t.Errorf("tools (two pages) %+v", tools)
	}
	for _, c := range []struct {
		name, args, text string
		isError          bool
	}{
		{"echo", `{"title":"Frieren","ep":5}`, `{"ep":5,"title":"Frieren"}`, false},
		{"fail", `{}`, "no such title", true},
		{"mixed", `{}`, "a cover:\n\n[image not shown]\n\nthe notes", false},
		{"structured", `{}`, `{"n":1}`, false},
	} {
		text, isError, err := call(t, s, c.name, c.args)
		if err != nil || text != c.text || isError != c.isError {
			t.Errorf("%s: %q %v %v", c.name, text, isError, err)
		}
	}
	log := read(t, dir, "log")
	var methods []string
	for _, line := range strings.Split(log, "\n") {
		if line != "" && !strings.HasPrefix(line, "client answered") {
			methods = append(methods, line)
		}
	}
	if got := strings.Join(methods[:4], " "); got != "initialize notifications/initialized tools/list tools/list" {
		t.Errorf("messages:\n%s", log)
	}
	if !strings.Contains(log, `client answered "s1" with -32601`) {
		t.Errorf("the server's own request (roots/list) needs an answer:\n%s", log)
	}
}

func TestConcurrentCalls(t *testing.T) {
	cfg, _ := fake(t, "ok")
	s := start(t, cfg)
	var wg sync.WaitGroup
	for i := range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			text, _, err := call(t, s, "echo", fmt.Sprintf(`{"i":%d}`, i))
			if want := fmt.Sprintf(`{"i":%d}`, i); err != nil || text != want {
				t.Errorf("call %d got %q %v", i, text, err)
			}
		}()
	}
	wg.Wait()
}

func TestCancel(t *testing.T) {
	quickClose(t)
	cfg, dir := fake(t, "ok")
	s := start(t, cfg)
	ctx, cancel := context.WithCancel(context.Background())
	time.AfterFunc(100*time.Millisecond, cancel)
	began := time.Now()
	_, _, err := s.Call(ctx, "slow", json.RawMessage(`{"ms":5000}`))
	if !errors.Is(err, context.Canceled) || time.Since(began) > 2*time.Second {
		t.Fatalf("%v after %s", err, time.Since(began))
	}
	for deadline := time.Now().Add(2 * time.Second); read(t, dir, "cancelled") == "" && time.Now().Before(deadline); {
		time.Sleep(10 * time.Millisecond)
	}
	// Requests 1 to 3 were the handshake and the two pages of tools.
	if got := strings.TrimSpace(read(t, dir, "cancelled")); got != "4" {
		t.Errorf("the server was told %q, want request 4 cancelled", got)
	}
	if text, _, err := call(t, s, "echo", `{}`); err != nil || text != "{}" {
		t.Errorf("after a cancel: %q %v", text, err)
	}
}

func TestCallTimeout(t *testing.T) {
	defer func(d time.Duration) { CallTimeout = d }(CallTimeout)
	CallTimeout = 100 * time.Millisecond
	quickClose(t)
	cfg, _ := fake(t, "ok")
	s := start(t, cfg)
	if _, _, err := call(t, s, "slow", `{"ms":3000}`); err == nil || !strings.Contains(err.Error(), "didn't answer within 100ms") {
		t.Errorf("%v", err)
	}
}

func TestRestartAfterDeath(t *testing.T) {
	cfg, dir := fake(t, "ok")
	s := start(t, cfg)
	_, _, err := call(t, s, "die", `{}`)
	if err == nil || !strings.Contains(err.Error(), "the fake server stopped (exit status 3): boom: no token") {
		t.Fatalf("%v", err)
	}
	if text, _, err := call(t, s, "echo", `{"again":true}`); err != nil || text != `{"again":true}` {
		t.Fatalf("not started again: %q %v", text, err)
	}
	if n := strings.Count(read(t, dir, "log"), "initialize\n"); n != 2 {
		t.Errorf("%d handshakes", n)
	}
}

func TestStartFailures(t *testing.T) {
	defer func(d time.Duration) { StartTimeout = d }(StartTimeout)
	StartTimeout = 300 * time.Millisecond
	_, err := Start(context.Background(), config.MCP{Name: "gone", Command: "/nonexistent/server"})
	if err == nil || !strings.Contains(err.Error(), "cannot start the gone server (/nonexistent/server)") {
		t.Errorf("missing program: %v", err)
	}
	cfg, _ := fake(t, "mute")
	if _, err := Start(context.Background(), cfg); err == nil || !strings.Contains(err.Error(), "didn't answer within 300ms") {
		t.Errorf("silent server: %v", err)
	}
	cfg, _ = fake(t, "ancient")
	if _, err := Start(context.Background(), cfg); err == nil || !strings.Contains(err.Error(), "unsupported protocol version") {
		t.Errorf("a server that refuses both: %v", err)
	}
}

func TestModernServer(t *testing.T) {
	cfg, dir := fake(t, "modern")
	s := start(t, cfg)
	if len(s.Tools()) != 2 {
		t.Fatalf("tools %+v", s.Tools())
	}
	if text, _, err := call(t, s, "echo", `{"a":1}`); err != nil || text != `{"a":1}` {
		t.Errorf("%q %v", text, err)
	}
	if log := read(t, dir, "log"); strings.Contains(log, "notifications/initialized") || !strings.Contains(log, "server/discover") {
		t.Errorf("messages:\n%s", log)
	}
}

func TestCloseKillsTheGroup(t *testing.T) {
	quickClose(t)
	cfg, dir := fake(t, "group")
	s := start(t, cfg)
	pids := strings.Fields(read(t, dir, "pids"))
	if len(pids) != 2 {
		t.Fatalf("pids %q", pids)
	}
	s.Close()
	for _, p := range pids {
		pid, _ := strconv.Atoi(p)
		for deadline := time.Now().Add(2 * time.Second); syscall.Kill(pid, 0) == nil; {
			if time.Now().After(deadline) {
				t.Errorf("process %d still runs", pid)
				syscall.Kill(pid, syscall.SIGKILL)
				break
			}
			time.Sleep(20 * time.Millisecond)
		}
	}
}

func TestStartAll(t *testing.T) {
	ok, _ := fake(t, "ok")
	servers, errs := StartAll(context.Background(), []config.MCP{ok, {Name: "gone", Command: "/nonexistent/server"}, ok})
	defer CloseAll(servers)
	if servers[0] == nil || servers[1] != nil || errs[1] == nil || servers[2] == nil || len(Running(servers)) != 2 {
		t.Fatalf("%v %v", servers, errs)
	}
}

func TestEnvironment(t *testing.T) {
	t.Setenv("OPENAI_API_KEY", "sk-secret")
	t.Setenv("ANILIST_TOKEN", "tok")
	t.Setenv("HOME", "/home/me")
	env := environment(config.MCP{EnvVars: []string{"ANILIST_TOKEN", "UNSET_VAR"}, Env: map[string]string{"DEBUG": "1"}})
	joined := "\n" + strings.Join(env, "\n") + "\n"
	for _, want := range []string{"\nHOME=/home/me\n", "\nANILIST_TOKEN=tok\n", "\nDEBUG=1\n"} {
		if !strings.Contains(joined, want) {
			t.Errorf("no %q in %q", strings.TrimSpace(want), env)
		}
	}
	if strings.Contains(joined, "sk-secret") || strings.Contains(joined, "UNSET_VAR") {
		t.Errorf("passed on what it shouldn't: %q", env)
	}
}
