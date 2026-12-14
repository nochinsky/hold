package tools

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"testing"

	"github.com/nochinsky/lobsta/internal/config"
	"github.com/nochinsky/lobsta/internal/mcp"
)

// stubServer stands in for a running MCP server.
type stubServer struct {
	cfg   config.MCP
	tools []mcp.Tool
	calls []string
	ctx   context.Context
}

func (s *stubServer) Name() string       { return s.cfg.Name }
func (s *stubServer) Config() config.MCP { return s.cfg }
func (s *stubServer) Tools() []mcp.Tool  { return s.tools }
func (s *stubServer) Call(ctx context.Context, name string, args json.RawMessage) (string, bool, error) {
	s.calls = append(s.calls, name+" "+string(args))
	s.ctx = ctx
	switch name {
	case "fails":
		return "no such title", true, nil
	case "silent_fail":
		return "", true, nil
	case "dies":
		return "", false, errors.New("the anilist server stopped: no token")
	case "long":
		return strings.Repeat("x", MaxResult*2), false, nil
	}
	return "ok", false, nil
}

func tool(name string) mcp.Tool {
	return mcp.Tool{Name: name, Description: "does " + name, InputSchema: json.RawMessage(`{"type":"object"}`)}
}

func TestWithMCP(t *testing.T) {
	anilist := &stubServer{cfg: config.MCP{Name: "anilist", EnabledTools: []string{"save", "library", "gone"}},
		tools: []mcp.Tool{tool("library"), tool("save"), tool("remove")}}
	other := &stubServer{cfg: config.MCP{Name: "other"},
		tools: []mcp.Tool{tool("web_search"), tool("library"), tool("bad name"), {Name: "bare"}}}
	set, warnings := WithMCP(Set{Calc(), {Name: "web_search"}}, []*stubServer{anilist, other})
	if got := set.Names(); !reflect.DeepEqual(got, []string{"calc", "web_search", "library", "save", "bare"}) {
		t.Errorf("tools %v", got)
	}
	want := []string{
		"anilist: enabled_tools names gone, which the server doesn't have",
		"other: tool web_search left out: lobsta has one by that name",
	}
	if len(warnings) != 4 || warnings[0] != want[0] || !strings.Contains(warnings[1], "left out") {
		t.Fatalf("warnings %q", warnings)
	}
	joined := strings.Join(warnings, "\n")
	for _, w := range []string{want[1], "other: tool library left out: anilist has one by that name",
		`other: tool "bad name" left out`} {
		if !strings.Contains(joined, w) {
			t.Errorf("no warning %q in:\n%s", w, joined)
		}
	}
	bare, _ := set.Get("bare")
	if bare.Parameters != `{"type": "object", "properties": {}}` || bare.Server != "other" {
		t.Errorf("a tool without a schema: %+v", bare)
	}
	if got := set.Servers(); !reflect.DeepEqual(got, []ServerTools{{"anilist", 2}, {"other", 1}}) {
		t.Errorf("servers %v", got)
	}
	if schemas := set.Schemas(); string(schemas[2].Function.Parameters) != `{"type":"object"}` ||
		schemas[2].Function.Description != "does library" {
		t.Errorf("schema %+v", schemas[2])
	}
}

func TestMCPToolCalls(t *testing.T) {
	server := &stubServer{cfg: config.MCP{Name: "anilist"},
		tools: []mcp.Tool{tool("save"), tool("fails"), tool("silent_fail"), tool("dies"), tool("long")}}
	set, _ := WithMCP(nil, []*stubServer{server})
	turn := NewTurn(1, t.TempDir(), "1", nil)
	for _, c := range []struct{ name, args, want string }{
		{"save", `{"media_id": 5, "status": "CURRENT"}`, "ok"},
		{"fails", `{}`, "Error: no such title"},
		{"silent_fail", `{}`, "Error: the tool failed without saying why"},
		{"dies", `{}`, "Error: the anilist server stopped: no token"},
	} {
		if got := Call(set, c.name, c.args, turn); got != c.want {
			t.Errorf("%s: %q, want %q", c.name, got, c.want)
		}
	}
	if server.calls[0] != `save {"media_id":5,"status":"CURRENT"}` {
		t.Errorf("sent %q", server.calls[0])
	}
	if server.ctx != turn.Context() {
		t.Error("the call doesn't end with the turn (/stop)")
	}
	if got := Call(set, "long", `{}`, turn); len([]rune(got)) > MaxResult+200 || !strings.Contains(got, "ask the tool for less") {
		t.Errorf("long output not clipped: %d characters", len(got))
	}
}
