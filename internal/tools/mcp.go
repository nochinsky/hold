package tools

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"

	"github.com/nochinsky/lobsta/internal/config"
	"github.com/nochinsky/lobsta/internal/mcp"
)

// validName is what OpenAI-compatible servers accept as a function's name.
var validName = regexp.MustCompile(`^[a-zA-Z0-9_-]{1,64}$`)

// MCPServer is a running MCP server (an *mcp.Server; tests use stand-ins).
type MCPServer interface {
	Name() string
	Config() config.MCP
	Tools() []mcp.Tool
	Call(ctx context.Context, name string, args json.RawMessage) (text string, isError bool, err error)
}

// WithMCP adds the tools of the running MCP servers to s, in the config's order: each server's
// enabled_tools, or all of them. The warnings say what was left out and why.
func WithMCP[S MCPServer](s Set, servers []S) (Set, []string) {
	set := slices.Clone(s)
	var warnings []string
	for _, server := range servers {
		cfg := server.Config()
		offered := map[string]bool{}
		for _, t := range server.Tools() {
			offered[t.Name] = true
			switch {
			case len(cfg.EnabledTools) > 0 && !slices.Contains(cfg.EnabledTools, t.Name):
			case !validName.MatchString(t.Name):
				warnings = append(warnings, fmt.Sprintf("%s: tool %q left out: models accept only letters, digits, _ and - (64 at most)",
					cfg.Name, t.Name))
			case set.Has(t.Name):
				other, _ := set.Get(t.Name)
				warnings = append(warnings, fmt.Sprintf("%s: tool %s left out: %s has one by that name", cfg.Name, t.Name,
					cmp.Or(other.Server, "lobsta")))
			default:
				set = append(set, mcpTool(server, t))
			}
		}
		for _, name := range cfg.EnabledTools {
			if !offered[name] {
				warnings = append(warnings, fmt.Sprintf("%s: enabled_tools names %s, which the server doesn't have", cfg.Name, name))
			}
		}
	}
	return set, warnings
}

func mcpTool(server MCPServer, t mcp.Tool) Tool {
	schema := strings.TrimSpace(string(t.InputSchema))
	if schema == "" || schema == "null" {
		schema = `{"type": "object", "properties": {}}`
	}
	return Tool{Name: t.Name, Description: t.Description, Parameters: schema, Server: server.Name(),
		Run: func(args map[string]any, turn *Turn) (string, error) {
			raw, err := json.Marshal(args)
			if err != nil {
				return "", err
			}
			text, isError, err := server.Call(turn.Context(), t.Name, raw)
			if err != nil {
				return "", err
			}
			if isError {
				return "", errors.New(cmp.Or(text, "the tool failed without saying why"))
			}
			return text, nil
		}}
}

// ServerTools is how many tools an MCP server has in a set.
type ServerTools struct {
	Name  string
	Tools int
}

// Servers lists the MCP servers with tools in the set, in order.
func (s Set) Servers() []ServerTools {
	var out []ServerTools
	for _, t := range s {
		switch {
		case t.Server == "":
		case len(out) > 0 && out[len(out)-1].Name == t.Server:
			out[len(out)-1].Tools++
		default:
			out = append(out, ServerTools{t.Server, 1})
		}
	}
	return out
}
