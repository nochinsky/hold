// Package cli is hold's command line.
//
//	hold            run the bot in this terminal (Ctrl+C stops); runs setup first if needed
//	hold setup      configure Telegram, a model, web search and the sandbox
//	hold doctor     check everything and explain how to fix problems
//	hold eval       check that a model works with hold (realistic messages)
//	hold config     open the configuration in your editor (--path: print its path)
//	hold mcp        list, add and remove MCP servers (their tools join hold's)
//	hold sandbox    build the sandbox image / remove sandbox containers
package cli

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"time"

	"github.com/nochinsky/hold/internal/access"
	"github.com/nochinsky/hold/internal/bot"
	"github.com/nochinsky/hold/internal/config"
	"github.com/nochinsky/hold/internal/evals"
	"github.com/nochinsky/hold/internal/llm"
	"github.com/nochinsky/hold/internal/mcp"
	"github.com/nochinsky/hold/internal/setup"
	"github.com/nochinsky/hold/internal/telegram"
	"github.com/nochinsky/hold/internal/tools"
	"github.com/nochinsky/hold/internal/ui"
	"github.com/nochinsky/hold/internal/update"
	"github.com/nochinsky/hold/internal/version"
)

const usage = `usage: hold [--home PATH] [command]

Your own AI assistant on Telegram, with any OpenAI-compatible model.
Run without a command to start it.

commands:
  setup      configure Telegram, a model, web search and the sandbox
  doctor     check everything and explain how to fix problems
  eval       check that a model works with hold
             [--model NAME] [--only CASE,...] [--runs N]
  config     open config.toml in your editor [--path: only print its path]
  mcp        list the MCP servers; add one: mcp add NAME -- COMMAND; remove one: mcp remove NAME
  sandbox    build the sandbox image, or remove its containers: sandbox build | clean

options:
  --home PATH   data folder (default %s; env HOLD_HOME)
  --version     show the version
`

// Main runs the command line and returns the exit code.
func Main(args []string) int {
	if runtime.GOOS != "linux" {
		fmt.Fprintln(os.Stderr, "hold runs on Linux. On Windows, run it inside WSL2: see docs/windows.md.")
		return 1
	}
	global := flag.NewFlagSet("hold", flag.ContinueOnError)
	global.SetOutput(io.Discard)
	home := global.String("home", config.Home(), "")
	showVersion := global.Bool("version", false, "")
	if err := global.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			fmt.Printf(usage, config.Home())
			return 0
		}
		fmt.Fprintf(os.Stderr, "hold: %v\n\n"+usage, err, config.Home())
		return 2
	}
	if *showVersion {
		fmt.Println("hold " + version.Version)
		return 0
	}
	h, err := filepath.Abs(config.ExpandUser(*home))
	if err != nil {
		fmt.Fprintf(os.Stderr, "hold: %v\n", err)
		return 1
	}
	rest := global.Args()
	command := ""
	if len(rest) > 0 {
		command, rest = rest[0], rest[1:]
	}
	if command != "help" {
		if err := fromLobsta(h, tools.NewSandbox(config.DefaultSandbox())); err != nil {
			fmt.Fprintf(os.Stderr, "hold: %v\n", err)
			return 1
		}
	}
	var code int
	switch command {
	case "":
		if len(rest) > 0 {
			return badUsage("unexpected " + rest[0])
		}
		code, err = run(h)
	case "setup":
		code = setupCommand(h, rest)
	case "doctor":
		code, err = doctor(h)
	case "eval":
		code, err = evalCommand(h, rest)
	case "config":
		code, err = configCommand(h, rest)
	case "mcp":
		code, err = mcpCommand(h, rest)
	case "sandbox":
		code, err = sandboxCommand(h, rest)
	case "help":
		fmt.Printf(usage, config.Home())
	default:
		return badUsage("unknown command " + command)
	}
	if err != nil {
		fmt.Fprintf(os.Stderr, "hold: %v\n", err)
		return 1
	}
	return code
}

func badUsage(problem string) int {
	fmt.Fprintf(os.Stderr, "hold: %s\n\n"+usage, problem, config.Home())
	return 2
}

// flags parses a command's flags, reporting problems like the rest of hold.
func flags(fs *flag.FlagSet, args []string) bool {
	fs.SetOutput(os.Stderr)
	return fs.Parse(args) == nil
}

// ---------- run ----------

func run(home string) (int, error) {
	if _, err := os.Stat(filepath.Join(home, "config.toml")); err != nil {
		fmt.Print("No configuration yet — let's set hold up.\n\n")
		if code := setup.Run(setup.Options{Home: home, Starting: true}); code != 0 {
			return code, nil
		}
		fmt.Println()
	}
	cfg, err := config.Load(home)
	if err != nil {
		return 1, err
	}
	lock, err := os.OpenFile(filepath.Join(home, "hold.lock"), os.O_WRONLY|os.O_CREATE, 0o644)
	if err != nil {
		return 1, err
	}
	defer lock.Close()
	if syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB) != nil {
		fmt.Fprintln(os.Stderr, "hold is already running (in another terminal, or as a service).")
		return 1, nil
	}

	fmt.Println(ui.Paint("hold "+version.Version, "1") + "\n")
	tg := telegram.New(cfg.TelegramToken)
	name, err := tg.Username()
	if err != nil {
		fmt.Fprintln(os.Stderr, ui.Row(ui.Bad(), "telegram", fmt.Sprintf("%v: check your connection and the token (hold setup)", err)))
		return 1, nil
	}
	fmt.Println(ui.Row(ui.OK(), "telegram", "@"+name))
	for _, m := range cfg.Models {
		state, ids := llm.Probe(m.BaseURL, m.APIKey, 3*time.Second)
		switch {
		case state == "ok" && contains(ids, m.Model):
			fmt.Println(ui.Row(ui.OK(), "model", m.Name+alias(m)))
		case state == "ok":
			fmt.Println(ui.Row(ui.Warn(), "model", fmt.Sprintf("%s: the server doesn't list '%s' (has: %s)", m.Name, m.Model, first(ids, 5))))
		case state == "key":
			fmt.Println(ui.Row(ui.Warn(), "model", fmt.Sprintf("%s (%s): wants an API key", m.Name, m.BaseURL)))
		default:
			fmt.Println(ui.Row(ui.Warn(), "model", fmt.Sprintf("%s (%s): not reachable yet; hold will use it once it's up", m.Name, m.BaseURL)))
		}
	}
	switch s := cfg.Search; {
	case s.Provider == "none":
		fmt.Println(ui.Row(ui.None, "search", "off"))
	case s.ExaAPIKey != "":
		fmt.Println(ui.Row(ui.OK(), "search", "Exa (your key)"))
	default:
		fmt.Println(ui.Row(ui.Warn(), "search", "Exa free tier, rate-limited; a free key avoids that: hold setup"))
	}
	var box *tools.Sandbox
	if cfg.Sandbox.Enabled {
		b := tools.NewSandbox(cfg.Sandbox)
		if problem := b.Check(); problem != "" {
			fmt.Println(ui.Row(ui.Warn(), "sandbox", problem+"; using calc instead of Python"))
		} else {
			box = b
			fmt.Println(ui.Row(ui.OK(), "sandbox", "Python in Podman"))
		}
	}
	servers, _ := startServers(cfg, func(ok bool, detail string) {
		if ok {
			fmt.Println(ui.Row(ui.OK(), "mcp", detail))
		} else {
			fmt.Println(ui.Row(ui.Warn(), "mcp", detail+"; its tools are off"))
		}
	})
	defer mcp.CloseAll(servers)
	for _, w := range toolWarnings(cfg, servers, false) {
		fmt.Println(ui.Row(ui.Warn(), "mcp", w))
	}
	if code, _ := access.New(home).EnsureCode(); code != "" {
		fmt.Println(ui.Row(ui.None, "pairing", fmt.Sprintf("send /pair %s to @%s in Telegram", code, name)))
	}
	if newer := update.Available(home, 2*time.Second, false); newer != "" {
		fmt.Println(ui.Row(ui.Warn(), "update", fmt.Sprintf("hold %s is out: stop hold, run  %s  then start it again", newer, update.Command)))
	}
	fmt.Print("\nReady. Messages appear below; Ctrl+C stops.\n\n")

	ui.SetLog(os.Stdout, cfg.Secrets())
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	err = bot.New(cfg, tg, box, servers).Run(ctx)
	if box != nil {
		box.RemoveAll()
	}
	if err != nil {
		fmt.Fprintf(os.Stderr, "\n%v\n", err)
		return 1, nil
	}
	fmt.Println("\nhold stopped.")
	return 0, nil
}

func contains(list []string, s string) bool {
	for _, x := range list {
		if x == s {
			return true
		}
	}
	return false
}

func first(list []string, n int) string { return strings.Join(list[:min(n, len(list))], ", ") }

// alias is " (model id)" when a model's name differs from its id.
func alias(m *config.Model) string {
	if m.Model != m.Name {
		return " (" + m.Model + ")"
	}
	return ""
}

// ---------- doctor ----------

func doctor(home string) (int, error) {
	problems := 0
	line := func(ok *bool, name, detail string) {
		mark := ui.Warn()
		if ok != nil && *ok {
			mark = ui.OK()
		} else if ok != nil {
			mark = ui.Bad()
			problems++
		}
		fmt.Println(ui.Row(mark, name, detail))
	}
	yes, no := true, false
	good, bad, warn := &yes, &no, (*bool)(nil)

	where := home
	if setup.InWSL() {
		where += " · WSL"
		if setup.WSLMirrored() == 1 {
			where += " (mirrored networking)"
		}
	}
	fmt.Println(ui.Paint("hold "+version.Version, "1") + "  " + ui.Paint(where, "2") + "\n")
	cfg, err := config.Load(home)
	if err != nil {
		line(bad, "config", err.Error())
		return 1, nil
	}
	line(good, "config", filepath.Join(home, "config.toml"))
	if name, err := telegram.New(cfg.TelegramToken).Username(); err == nil {
		line(good, "telegram", "@"+name)
	} else {
		line(bad, "telegram", fmt.Sprintf("%v: check the token (hold setup) and your connection", err))
	}
	acc := access.New(home)
	if n := len(acc.Allowed()); n > 0 {
		line(good, "pairing", fmt.Sprintf("%d account(s) paired", n))
	} else {
		code, _ := acc.EnsureCode()
		line(warn, "pairing", fmt.Sprintf("nobody paired yet: start hold and send /pair %s to the bot", code))
	}
	for _, m := range cfg.Models {
		state, ids := llm.Probe(m.BaseURL, m.APIKey, 5*time.Second)
		switch {
		case state == "ok" && contains(ids, m.Model):
			line(good, "model", m.Name+alias(m)+" at "+m.BaseURL)
		case state == "ok":
			line(bad, "model", fmt.Sprintf("%s: the server doesn't list '%s'; it has: %s", m.Name, m.Model, first(ids, 8)))
		case state == "key":
			line(bad, "model", m.Name+": the server rejected the API key")
		default:
			line(bad, "model", fmt.Sprintf("%s: %s not reachable: %s", m.Name, m.BaseURL, setup.NetworkHint(m.BaseURL)))
		}
	}
	if cfg.Search.Provider != "none" {
		ok, detail, err := tools.Check(cfg.Search)
		switch {
		case err != nil:
			line(bad, "search", err.Error())
		case ok:
			line(good, "search", detail)
		default:
			line(warn, "search", detail)
		}
	}
	if cfg.Sandbox.Enabled {
		if problem := tools.NewSandbox(cfg.Sandbox).Check(); problem != "" {
			line(bad, "sandbox", problem)
		} else {
			line(good, "sandbox", cfg.Sandbox.Image+" ready (Podman)")
		}
	}
	if len(cfg.MCP) > 0 {
		servers, _ := startServers(cfg, func(ok bool, detail string) {
			if ok {
				line(good, "mcp", detail)
			} else {
				line(bad, "mcp", detail)
			}
		})
		for _, w := range toolWarnings(cfg, servers, true) {
			line(warn, "mcp", w)
		}
		mcp.CloseAll(servers)
	}
	switch newer := update.Available(home, 3*time.Second, false); {
	case newer != "":
		line(warn, "version", fmt.Sprintf("hold %s is out: %s", newer, update.Command))
	case update.Latest(home, 3*time.Second, true) != "":
		line(good, "version", version.Version+" (newest)")
	default:
		line(good, "version", version.Version+" (couldn't check for updates)")
	}
	if problems == 0 {
		fmt.Println("\nAll good.")
		return 0, nil
	}
	fmt.Printf("\n%d problem(s).\n", problems)
	return 1, nil
}

// ---------- other commands ----------

func setupCommand(home string, args []string) int {
	fs := flag.NewFlagSet("hold setup", flag.ContinueOnError)
	o := setup.Options{Home: home}
	fs.StringVar(&o.TokenFile, "token-file", "", "file with the bot token")
	fs.StringVar(&o.BaseURL, "base-url", "", "model server address")
	fs.StringVar(&o.Model, "model", "", "model id")
	fs.StringVar(&o.Name, "name", "", "model name in Telegram")
	fs.StringVar(&o.APIKeyFile, "api-key-file", "", "file with the server's API key")
	fs.IntVar(&o.Context, "context", 0, "context length in tokens")
	vision := fs.Bool("vision", false, "the model reads images")
	noVision := fs.Bool("no-vision", false, "the model doesn't read images")
	fs.StringVar(&o.Search, "search", "", "exa or none")
	fs.BoolVar(&o.Yes, "yes", false, "answer every question with its default")
	if !flags(fs, args) {
		return 2
	}
	if *vision || *noVision {
		v := *vision
		o.Vision = &v
	}
	if o.Search != "" && o.Search != "exa" && o.Search != "none" {
		fmt.Fprintln(os.Stderr, "hold setup: --search must be exa or none")
		return 2
	}
	return setup.Run(o)
}

func evalCommand(home string, args []string) (int, error) {
	fs := flag.NewFlagSet("hold eval", flag.ContinueOnError)
	model := fs.String("model", "", "model name from config.toml (default: the first)")
	only := fs.String("only", "", "comma-separated case names")
	runs := fs.Int("runs", 1, "runs per case (3 tells a solid pass from a lucky one)")
	if !flags(fs, args) {
		return 2, nil
	}
	cfg, err := config.Load(home)
	if err != nil {
		return 1, err
	}
	var names []string
	for _, n := range strings.Split(*only, ",") {
		if n = strings.TrimSpace(n); n != "" {
			names = append(names, n)
		}
	}
	return evals.Run(cfg, *model, names, *runs), nil
}

func configCommand(home string, args []string) (int, error) {
	fs := flag.NewFlagSet("hold config", flag.ContinueOnError)
	pathOnly := fs.Bool("path", false, "only print its path")
	if !flags(fs, args) {
		return 2, nil
	}
	path := filepath.Join(home, "config.toml")
	if info, err := os.Stdin.Stat(); *pathOnly || err != nil || info.Mode()&os.ModeCharDevice == 0 {
		fmt.Println(path)
		return 0, nil
	}
	if _, err := os.Stat(path); err != nil {
		fmt.Fprintln(os.Stderr, "No configuration yet: hold setup")
		return 1, nil
	}
	editor := os.Getenv("VISUAL")
	if editor == "" {
		editor = os.Getenv("EDITOR")
	}
	for _, e := range []string{"nano", "vim", "vi"} {
		if editor != "" {
			break
		}
		if _, err := exec.LookPath(e); err == nil {
			editor = e
		}
	}
	if editor == "" {
		fmt.Println(path)
		return 0, nil
	}
	words := strings.Fields(editor)
	cmd := exec.Command(words[0], append(words[1:], path)...)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
	code := 0
	if err := cmd.Run(); err != nil {
		var exit *exec.ExitError
		if !errors.As(err, &exit) {
			return 1, err
		}
		code = exit.ExitCode()
	}
	if _, err := config.Load(home); err != nil {
		fmt.Fprintf(os.Stderr, "Config problem: %v\n", err)
		return 1, nil
	}
	fmt.Println("Config is valid. Restart hold to apply it.")
	return code, nil
}

func sandboxCommand(home string, args []string) (int, error) {
	if len(args) != 1 || (args[0] != "build" && args[0] != "clean") {
		return badUsage("sandbox needs build or clean"), nil
	}
	cfg, err := config.Load(home)
	if err != nil {
		return 1, err
	}
	box := tools.NewSandbox(cfg.Sandbox)
	if args[0] == "build" {
		if err := box.InstallImage(); err != nil {
			return 1, nil
		}
		return 0, nil
	}
	box.RemoveAll()
	fmt.Println("Removed all hold sandbox containers (workspace files are kept).")
	return 0, nil
}
