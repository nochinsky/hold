// Package config reads hold's configuration. Everything lives in one folder, HOLD_HOME
// (default ~/.hold):
//
//	~/.hold/
//	  config.toml          models, search, sandbox, MCP servers (all options: data/config.example.toml)
//	  telegram-token       bot token (private)
//	  allowed-users        Telegram user IDs allowed to talk to the bot (written by /pair)
//	  pairing-code         one-time code while nobody is paired
//	  exa-key              optional Exa API key (written by hold setup)
//	  system.md            optional: replaces the built-in system prompt
//	  chats/<chat>/        per-chat state and one folder per conversation
package config

import (
	"bufio"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/BurntSushi/toml"
)

// ExaKey is the file in the home folder that holds the Exa API key; hold setup writes it.
const ExaKey = "exa-key"

// DefaultImage is the sandbox image this version of hold runs.
const DefaultImage = "hold-sandbox:2"

// Error is a problem with the configuration, explained for the user.
type Error struct{ Msg string }

func (e *Error) Error() string { return e.Msg }

func errorf(format string, args ...any) error { return &Error{fmt.Sprintf(format, args...)} }

// Model is one [models.NAME] table.
type Model struct {
	Name    string
	BaseURL string
	Model   string // the id the server uses
	APIKey  string
	Context int            // tokens
	Vision  bool           // the model reads images
	Extra   map[string]any // request fields sent every time
	Timeout int            // seconds per request (includes loading a sleeping model)
}

// Sandbox is the [sandbox] table: the python tool's Podman container.
type Sandbox struct {
	Enabled     bool
	Image       string
	Memory      string
	Disk        string // /workspace's limit
	CPUs        float64
	Timeout     int // seconds per python call
	IdleMinutes int
}

// DefaultSandbox is the [sandbox] table when config.toml leaves it out.
func DefaultSandbox() Sandbox {
	return Sandbox{Enabled: true, Image: DefaultImage, Memory: "2g", Disk: "5g", CPUs: 2, Timeout: 120, IdleMinutes: 15}
}

// Search is the [search] table.
type Search struct {
	Provider  string // exa | none
	ExaAPIKey string // optional: without it Exa's free tier is rate-limited
}

// MCP is one [mcp_servers.NAME] table: an MCP server hold starts and talks to over its stdin
// and stdout. The keys are Codex's, so a Codex table can be pasted as it is (other Codex keys are
// ignored).
type MCP struct {
	Name         string
	Command      string
	Args         []string
	Env          map[string]string // set for the server (redacted like keys)
	EnvVars      []string          // variables passed on from hold's environment, besides the basic ones
	EnabledTools []string          // only these of its tools; empty: all
	Note         string            // optional line for the system prompt
}

// Config is the whole configuration.
type Config struct {
	Home          string
	TelegramToken string
	Models        []*Model // in the file's order; the first is the default
	Sandbox       Sandbox
	Search        Search
	MCP           []MCP // [mcp_servers.*], in the file's order
	MaxSteps      int
}

// DefaultModel is the first model in config.toml.
func (c *Config) DefaultModel() *Model { return c.Models[0] }

// ModelNamed is the model called name, or nil.
func (c *Config) ModelNamed(name string) *Model {
	for _, m := range c.Models {
		if m.Name == name {
			return m
		}
	}
	return nil
}

// ModelNames lists the models in the file's order.
func (c *Config) ModelNames() []string {
	names := make([]string, len(c.Models))
	for i, m := range c.Models {
		names[i] = m.Name
	}
	return names
}

// Secrets are the values that must never appear in a log line or a reply.
func (c *Config) Secrets() []string {
	var out []string
	all := append([]string{c.TelegramToken, c.Search.ExaAPIKey}, c.modelKeys()...)
	for _, server := range c.MCP {
		for _, v := range server.Env {
			if len(v) >= 8 { // a key or a token; not DEBUG=1, which would hide every "1"
				all = append(all, v)
			}
		}
	}
	for _, s := range all {
		if s != "" {
			out = append(out, s)
		}
	}
	return out
}

func (c *Config) modelKeys() []string {
	var keys []string
	for _, m := range c.Models {
		keys = append(keys, m.APIKey)
	}
	return keys
}

// Home is the data folder: $HOLD_HOME, $LOBSTA_HOME (hold was called lobsta before 0.9), or
// DefaultHome.
func Home() string {
	for _, name := range []string{"HOLD_HOME", "LOBSTA_HOME"} {
		if h := os.Getenv(name); h != "" {
			return ExpandUser(h)
		}
	}
	return DefaultHome()
}

// DefaultHome is ~/.hold.
func DefaultHome() string { return filepath.Join(userHome(), ".hold") }

// OldHome is ~/.lobsta, the data folder before 0.9, when hold was called lobsta.
func OldHome() string { return filepath.Join(userHome(), ".lobsta") }

func userHome() string {
	home, err := os.UserHomeDir()
	if err != nil {
		return "."
	}
	return home
}

// ExpandUser replaces a leading ~ with the home folder.
func ExpandUser(path string) string {
	if path == "~" || strings.HasPrefix(path, "~/") {
		if home, err := os.UserHomeDir(); err == nil {
			return filepath.Join(home, path[1:])
		}
	}
	return path
}

// ReadSecret is the first line of a file (relative to base) that is not empty or a comment,
// or "" for an empty value.
func ReadSecret(value, base string) (string, error) {
	if value == "" {
		return "", nil
	}
	path := ExpandUser(value)
	if !filepath.IsAbs(path) {
		path = filepath.Join(base, path)
	}
	f, err := os.Open(path)
	if errors.Is(err, fs.ErrNotExist) {
		return "", errorf("secret file not found: %s", path)
	}
	if err != nil {
		return "", errorf("cannot read %s: %v", path, err)
	}
	defer f.Close()
	scanner := bufio.NewScanner(f)
	for scanner.Scan() {
		line := strings.TrimSuffix(scanner.Text(), "\r")
		if strings.TrimSpace(line) != "" && !strings.HasPrefix(line, "#") {
			return strings.TrimSpace(line), nil
		}
	}
	return "", scanner.Err()
}

// table is a TOML table as decoded.
type table = map[string]any

// secret reads name = "...", name_env = "VAR" or name_file = "path" from t.
func secret(t table, name, base, what string) (string, error) {
	if v, ok := t[name]; ok && v != "" {
		return fmt.Sprint(v), nil
	}
	if v, ok := t[name+"_env"].(string); ok && v != "" {
		value := os.Getenv(v)
		if value == "" {
			return "", errorf("%s: environment variable %s is empty", what, v)
		}
		return value, nil
	}
	file, _ := t[name+"_file"].(string)
	return ReadSecret(file, base)
}

// Load reads <home>/config.toml.
func Load(home string) (*Config, error) {
	path := filepath.Join(home, "config.toml")
	text, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, errorf("no configuration at %s; run: hold setup", path)
	}
	if err != nil {
		return nil, errorf("cannot read %s: %v", path, err)
	}
	var raw table
	meta, err := toml.Decode(string(text), &raw)
	if err != nil {
		return nil, errorf("%s: %v", path, err)
	}
	order := keyOrder(meta)

	tg, _ := raw["telegram"].(table)
	tokenFile := "telegram-token"
	if v, ok := tg["token_file"].(string); ok {
		tokenFile = v
	}
	token, err := ReadSecret(tokenFile, home)
	if err != nil {
		return nil, err
	}
	if token == "" {
		return nil, errorf("Telegram token is empty; run: hold setup")
	}

	cfg := &Config{Home: home, TelegramToken: token, MaxSteps: 20}
	models, _ := raw["models"].(table)
	for _, name := range order.children("models") {
		t, ok := models[name].(table)
		if !ok {
			return nil, errorf("[models.%s] must be a table", name)
		}
		m, err := model(name, t, home)
		if err != nil {
			return nil, err
		}
		cfg.Models = append(cfg.Models, m)
	}
	if len(cfg.Models) == 0 {
		return nil, errorf("no [models.*] in config.toml; run: hold setup")
	}

	if cfg.Sandbox, err = sandbox(raw); err != nil {
		return nil, err
	}
	if cfg.Search, err = search(raw, home); err != nil {
		return nil, err
	}
	servers, _ := raw["mcp_servers"].(table)
	for _, name := range order.children("mcp_servers") {
		t, ok := servers[name].(table)
		if !ok {
			return nil, errorf("[mcp_servers.%s] must be a table", name)
		}
		server, err := mcp(name, t)
		if err != nil {
			return nil, err
		}
		cfg.MCP = append(cfg.MCP, server)
	}
	if agent, ok := raw["agent"].(table); ok {
		if cfg.MaxSteps, err = intOf(agent, "max_steps", 20, "[agent]"); err != nil {
			return nil, err
		}
	}
	return cfg, nil
}

func model(name string, t table, home string) (*Model, error) {
	what := fmt.Sprintf("[models.%s]", name)
	for _, required := range []string{"base_url", "model"} {
		if _, ok := t[required]; !ok {
			return nil, errorf("%s needs %s", what, required)
		}
	}
	baseURL, ok1 := t["base_url"].(string)
	id, ok2 := t["model"].(string)
	if !ok1 || !ok2 {
		return nil, errorf("%s: base_url and model must be text", what)
	}
	apiKey, err := secret(t, "api_key", home, what)
	if err != nil {
		return nil, err
	}
	m := &Model{Name: name, BaseURL: strings.TrimRight(baseURL, "/"), Model: id, APIKey: apiKey}
	if m.Context, err = intOf(t, "context", 32768, what); err != nil {
		return nil, err
	}
	if m.Timeout, err = intOf(t, "timeout", 900, what); err != nil {
		return nil, err
	}
	if v, ok := t["vision"]; ok {
		if m.Vision, ok = v.(bool); !ok {
			return nil, errorf("%s: vision must be true or false", what)
		}
	}
	// Thinking and sampling are the server's settings; extra is for request fields a cloud API needs.
	m.Extra = map[string]any{}
	if extra, ok := t["extra"].(table); ok {
		for k, v := range extra {
			m.Extra[k] = v
		}
	}
	return m, nil
}

func mcp(name string, t table) (MCP, error) {
	what := fmt.Sprintf("[mcp_servers.%s]", name)
	command, _ := t["command"].(string)
	if strings.TrimSpace(command) == "" {
		return MCP{}, errorf(`%s needs command = "program" (and args = ["argument", ...] if it takes any)`, what)
	}
	server := MCP{Name: name, Command: ExpandUser(command)}
	var ok bool
	for key, list := range map[string]*[]string{"args": &server.Args, "enabled_tools": &server.EnabledTools, "env_vars": &server.EnvVars} {
		if v, present := t[key]; present {
			if *list, ok = texts(v); !ok {
				return MCP{}, errorf(`%s: %s must be a list of text, like ["a", "b"]`, what, key)
			}
		}
	}
	if v, present := t["env"]; present {
		env, ok := v.(table)
		if !ok {
			return MCP{}, errorf(`%s: env must be a table, like env = { API_KEY = "..." }`, what)
		}
		server.Env = map[string]string{}
		for k, v := range env {
			if server.Env[k], ok = v.(string); !ok {
				return MCP{}, errorf("%s: env.%s must be text", what, k)
			}
		}
	}
	if v, present := t["note"]; present {
		server.Note, ok = v.(string)
		if !ok || strings.ContainsAny(server.Note, "\r\n") {
			return MCP{}, errorf("%s: note must be one line of text", what)
		}
		server.Note = strings.TrimSpace(server.Note)
	}
	return server, nil
}

// texts is a TOML list of strings.
func texts(v any) ([]string, bool) {
	list, ok := v.([]any)
	if !ok {
		return nil, false
	}
	out := make([]string, len(list))
	for i, item := range list {
		if out[i], ok = item.(string); !ok {
			return nil, false
		}
	}
	return out, true
}

func sandbox(raw table) (Sandbox, error) {
	sb := DefaultSandbox()
	t, _ := raw["sandbox"].(table)
	if t == nil {
		return sb, nil
	}
	var err error
	if v, ok := t["enabled"]; ok {
		if sb.Enabled, ok = v.(bool); !ok {
			return sb, errorf("[sandbox] enabled must be true or false")
		}
	}
	if image, ok := t["image"].(string); ok && image != "lobsta-sandbox:2" { // its name before 0.9
		sb.Image = image
	}
	for key, dest := range map[string]*string{"memory": &sb.Memory, "disk": &sb.Disk} {
		if v, ok := t[key]; ok {
			*dest = fmt.Sprint(v)
		}
	}
	if v, ok := t["cpus"]; ok {
		if sb.CPUs, err = number(v); err != nil {
			return sb, errorf("[sandbox] cpus must be a number")
		}
	}
	if sb.Timeout, err = intOf(t, "timeout", sb.Timeout, "[sandbox]"); err != nil {
		return sb, err
	}
	if sb.IdleMinutes, err = intOf(t, "idle_minutes", sb.IdleMinutes, "[sandbox]"); err != nil {
		return sb, err
	}
	return sb, nil
}

func search(raw table, home string) (Search, error) {
	t, _ := raw["search"].(table)
	provider := "exa"
	if v, ok := t["provider"].(string); ok {
		provider = v
	}
	if provider != "exa" && provider != "none" {
		return Search{}, errorf("[search] provider must be exa or none (got %q)", provider)
	}
	key, err := secret(t, "exa_api_key", home, "[search]")
	if err != nil {
		return Search{}, err
	}
	if key == "" {
		if _, statErr := os.Stat(filepath.Join(home, ExaKey)); statErr == nil {
			if key, err = ReadSecret(ExaKey, home); err != nil {
				return Search{}, err
			}
		}
	}
	return Search{Provider: provider, ExaAPIKey: key}, nil
}

func number(v any) (float64, error) {
	switch n := v.(type) {
	case int64:
		return float64(n), nil
	case float64:
		return n, nil
	case string:
		return strconv.ParseFloat(strings.TrimSpace(n), 64)
	}
	return 0, fmt.Errorf("not a number: %v", v)
}

// intOf reads a whole number (also written as 8192.0 or "8192"), or def if it's absent.
func intOf(t table, key string, def int, what string) (int, error) {
	v, ok := t[key]
	if !ok {
		return def, nil
	}
	n, err := number(v)
	if err != nil {
		return 0, errorf("%s %s must be a number", what, key)
	}
	return int(n), nil
}

// keys is the order in which config.toml lists its keys (Go maps don't keep it).
type keys []toml.Key

func keyOrder(meta toml.MetaData) keys { return meta.Keys() }

// children lists the keys directly under a path, in the file's order.
func (ks keys) children(path ...string) []string {
	var out []string
	seen := map[string]bool{}
next:
	for _, k := range ks {
		if len(k) != len(path)+1 {
			continue
		}
		for i, p := range path {
			if k[i] != p {
				continue next
			}
		}
		if name := k[len(path)]; !seen[name] {
			seen[name] = true
			out = append(out, name)
		}
	}
	return out
}
