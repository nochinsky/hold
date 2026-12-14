package cli

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/nochinsky/lobsta/internal/config"
	"github.com/nochinsky/lobsta/internal/mcp"
	"github.com/nochinsky/lobsta/internal/setup"
	"github.com/nochinsky/lobsta/internal/store"
	"github.com/nochinsky/lobsta/internal/tools"
	"github.com/nochinsky/lobsta/internal/ui"
)

const mcpUsage = `usage:
  lobsta mcp                                  list the MCP servers and check that they start
  lobsta mcp add NAME [--env KEY=VALUE]... -- COMMAND [ARGUMENT]...
                                              add one, e.g.: lobsta mcp add time -- uvx mcp-server-time
  lobsta mcp remove NAME                      remove one
`

// manyTools is where tool choice gets noticeably worse for small models.
const manyTools = 12

var serverName = regexp.MustCompile(`^[A-Za-z0-9_-]{1,40}$`)

func mcpCommand(home string, args []string) (int, error) {
	if len(args) == 0 {
		return mcpList(home)
	}
	switch args[0] {
	case "add":
		return mcpAdd(home, args[1:])
	case "remove":
		if len(args) != 2 {
			fmt.Fprint(os.Stderr, mcpUsage)
			return 2, nil
		}
		return mcpRemove(home, args[1])
	case "help", "-h", "--help":
		fmt.Print(mcpUsage)
		return 0, nil
	}
	fmt.Fprintf(os.Stderr, "lobsta mcp: unknown %q\n\n%s", args[0], mcpUsage)
	return 2, nil
}

// startServers starts the configured MCP servers, printing a row for each; a server that
// fails is reported and left out. It returns the servers that started, and the problems.
func startServers(cfg *config.Config, row func(ok bool, detail string)) ([]*mcp.Server, int) {
	servers, errs := mcp.StartAll(context.Background(), cfg.MCP)
	problems := 0
	for i, s := range servers {
		if s == nil {
			row(false, fmt.Sprintf("%s: %v", cfg.MCP[i].Name, errs[i]))
			problems++
			continue
		}
		row(true, fmt.Sprintf("%s: %d tools", s.Name(), len(s.Tools())))
	}
	return mcp.Running(servers), problems
}

// toolWarnings are the tools left out, and with count, a warning when the model gets many.
func toolWarnings(cfg *config.Config, servers []*mcp.Server, count bool) []string {
	var box *tools.Sandbox // only counted here, not used
	if cfg.Sandbox.Enabled {
		box = tools.NewSandbox(cfg.Sandbox)
	}
	set, warnings := tools.WithMCP(tools.Build(cfg, box), servers)
	if count && len(set) > manyTools {
		warnings = append(warnings, fmt.Sprintf("the model gets %d tools: small models choose worse among many; "+
			"enabled_tools in config.toml picks fewer", len(set)))
	}
	return warnings
}

func mcpList(home string) (int, error) {
	cfg, err := config.Load(home)
	if err != nil {
		return 1, err
	}
	if len(cfg.MCP) == 0 {
		fmt.Println("No MCP servers. Add one with: lobsta mcp add NAME -- COMMAND")
		return 0, nil
	}
	servers, problems := startServers(cfg, func(ok bool, detail string) {
		mark := ui.OK()
		if !ok {
			mark = ui.Bad()
		}
		fmt.Println(ui.Row(mark, "mcp", detail))
	})
	defer mcp.CloseAll(servers)
	for _, s := range servers {
		fmt.Println(ui.Row(ui.None, "", strings.Join(names(s), ", ")))
	}
	for _, w := range toolWarnings(cfg, servers, true) {
		fmt.Println(ui.Row(ui.Warn(), "mcp", w))
	}
	if problems > 0 {
		return 1, nil
	}
	return 0, nil
}

// names are the server's tools that the model gets.
func names(s *mcp.Server) []string {
	var out []string
	for _, t := range s.Tools() {
		if enabled := s.Config().EnabledTools; len(enabled) == 0 || slices.Contains(enabled, t.Name) {
			out = append(out, t.Name)
		}
	}
	return out
}

func mcpAdd(home string, args []string) (int, error) {
	server := config.MCP{Env: map[string]string{}}
	var command []string
	for i := 0; i < len(args); i++ {
		switch a := args[i]; {
		case a == "--":
			command = args[i+1:]
			i = len(args)
		case a == "--env" || a == "-e":
			if i+1 == len(args) || !strings.Contains(args[i+1], "=") {
				return mcpBadUsage("--env needs KEY=VALUE")
			}
			i++
			k, v, _ := strings.Cut(args[i], "=")
			server.Env[k] = v
		case strings.HasPrefix(a, "--env="):
			k, v, ok := strings.Cut(strings.TrimPrefix(a, "--env="), "=")
			if !ok {
				return mcpBadUsage("--env needs KEY=VALUE")
			}
			server.Env[k] = v
		case strings.HasPrefix(a, "-"):
			return mcpBadUsage("unknown option " + a + " (the server's own options go after --)")
		case server.Name == "":
			server.Name = a
		default: // no --: the rest is the command
			command = args[i:]
			i = len(args)
		}
	}
	if server.Name == "" || len(command) == 0 {
		return mcpBadUsage("add needs a name and a command")
	}
	if !serverName.MatchString(server.Name) {
		return mcpBadUsage("the name may have letters, digits, _ and - only")
	}
	if len(server.Env) == 0 {
		server.Env = nil
	}
	server.Command, server.Args = command[0], command[1:]
	cfg, err := config.Load(home)
	if err != nil {
		return 1, err
	}
	if slices.ContainsFunc(cfg.MCP, func(m config.MCP) bool { return m.Name == server.Name }) {
		fmt.Fprintf(os.Stderr, "There is already an MCP server called %s (lobsta mcp remove %[1]s first).\n", server.Name)
		return 1, nil
	}

	fmt.Printf("Starting %s to check it...\n", strings.Join(command, " "))
	s, err := mcp.Start(context.Background(), server)
	if err != nil {
		fmt.Fprintf(os.Stderr, "%v\nNothing was added.\n", err)
		return 1, nil
	}
	s.Close()
	fmt.Printf("%s: %d tools: %s\n", server.Name, len(s.Tools()), strings.Join(names(s), ", "))

	path := filepath.Join(home, "config.toml")
	text, err := os.ReadFile(path)
	if err != nil {
		return 1, err
	}
	updated := strings.TrimRight(string(text), "\n") + "\n\n" + setup.MCPSection(server)
	if err := store.WriteAtomic(path, []byte(updated), 0o600); err != nil {
		return 1, err
	}
	if cfg, err = config.Load(home); err != nil {
		store.WriteAtomic(path, text, 0o600)
		return 1, fmt.Errorf("the new table broke config.toml, so it was left as it was: %v", err)
	}
	for _, w := range toolWarnings(cfg, []*mcp.Server{s}, false) {
		fmt.Println(ui.Row(ui.Warn(), "mcp", w))
	}
	fmt.Printf("Added to %s. Restart lobsta to use it.\n", path)
	return 0, nil
}

func mcpBadUsage(problem string) (int, error) {
	fmt.Fprintf(os.Stderr, "lobsta mcp: %s\n\n%s", problem, mcpUsage)
	return 2, nil
}

func mcpRemove(home, name string) (int, error) {
	path := filepath.Join(home, "config.toml")
	text, err := os.ReadFile(path)
	if err != nil {
		return 1, err
	}
	updated, found := setup.WithoutMCP(string(text), name)
	if !found {
		fmt.Fprintf(os.Stderr, "No [mcp_servers.%s] table in %s.\n", name, path)
		return 1, nil
	}
	if err := store.WriteAtomic(path+".bak", text, 0o600); err != nil {
		return 1, err
	}
	if err := store.WriteAtomic(path, []byte(updated), 0o600); err != nil {
		return 1, err
	}
	cfg, err := config.Load(home)
	if err == nil && slices.ContainsFunc(cfg.MCP, func(m config.MCP) bool { return m.Name == name }) {
		err = fmt.Errorf("%s is still configured in a way lobsta can't remove", name)
	}
	if err != nil {
		store.WriteAtomic(path, text, 0o600)
		return 1, fmt.Errorf("%v; config.toml was left as it was: edit it with  lobsta config", err)
	}
	fmt.Printf("Removed %s (the old config is in config.toml.bak). Restart lobsta to apply it.\n", name)
	return 0, nil
}
