package cli

import (
	"bufio"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/nochinsky/lobsta/internal/config"
)

// With LOBSTA_FAKE_MCP set, the test binary is a minimal MCP server with two tools.
func TestMain(m *testing.M) {
	if os.Getenv("LOBSTA_FAKE_MCP") == "" {
		os.Exit(m.Run())
	}
	in := bufio.NewScanner(os.Stdin)
	for in.Scan() {
		var msg struct {
			ID     json.RawMessage
			Method string
		}
		json.Unmarshal(in.Bytes(), &msg)
		var result any
		switch msg.Method {
		case "initialize":
			result = map[string]any{"protocolVersion": "2025-11-25", "capabilities": map[string]any{}}
		case "tools/list":
			result = map[string]any{"tools": []map[string]any{{"name": "anilist_library"}, {"name": "anilist_save"}}}
		default:
			continue
		}
		data, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": msg.ID, "result": result})
		os.Stdout.Write(append(data, '\n'))
	}
	os.Exit(0)
}

func TestMCPAddAndRemove(t *testing.T) {
	home := t.TempDir()
	os.WriteFile(filepath.Join(home, "telegram-token"), []byte("t"), 0o600)
	original := "# mine\n[models.q]\nbase_url = \"http://x/v1\"\nmodel = \"q\"\n"
	path := filepath.Join(home, "config.toml")
	os.WriteFile(path, []byte(original), 0o600)

	if code, err := mcpCommand(home, []string{"add", "anilist", "--env", "LOBSTA_FAKE_MCP=1", "--", os.Args[0], "--flag"}); code != 0 || err != nil {
		t.Fatalf("add: %d %v", code, err)
	}
	cfg, err := config.Load(home)
	if err != nil {
		t.Fatal(err)
	}
	want := []config.MCP{{Name: "anilist", Command: os.Args[0], Args: []string{"--flag"}, Env: map[string]string{"LOBSTA_FAKE_MCP": "1"}}}
	if !reflect.DeepEqual(cfg.MCP, want) {
		t.Errorf("added %+v", cfg.MCP)
	}
	if code, _ := mcpCommand(home, []string{"add", "anilist", "--env", "LOBSTA_FAKE_MCP=1", "--", os.Args[0]}); code == 0 {
		t.Error("a second anilist was added")
	}
	before, _ := os.ReadFile(path)
	if code, _ := mcpCommand(home, []string{"add", "broken", "/nonexistent/server"}); code == 0 {
		t.Error("a server that doesn't start was added")
	}
	if after, _ := os.ReadFile(path); string(after) != string(before) {
		t.Errorf("a failed add changed config.toml:\n%s", after)
	}
	for _, args := range [][]string{{"add"}, {"add", "x"}, {"add", "bad name", "--", "x"}, {"add", "x", "--env", "NOEQUALS", "--", "y"},
		{"add", "x", "--weird", "--", "y"}, {"remove"}, {"frobnicate"}} {
		if code, _ := mcpCommand(home, args); code != 2 {
			t.Errorf("%q: exit %d, want 2 (usage)", args, code)
		}
	}
	if code, err := mcpCommand(home, nil); code != 0 || err != nil {
		t.Errorf("list: %d %v", code, err)
	}

	if code, err := mcpCommand(home, []string{"remove", "anilist"}); code != 0 || err != nil {
		t.Fatalf("remove: %d %v", code, err)
	}
	if text, _ := os.ReadFile(path); string(text) != original {
		t.Errorf("after remove:\n%q\nwant\n%q", text, original)
	}
	if bak, _ := os.ReadFile(path + ".bak"); !strings.Contains(string(bak), "[mcp_servers.anilist]") {
		t.Error("no backup")
	}
	if code, _ := mcpCommand(home, []string{"remove", "anilist"}); code != 1 {
		t.Error("removed a server that isn't there")
	}
}
