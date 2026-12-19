package config

import (
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
)

func write(t *testing.T, home, text string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(home, "telegram-token"), []byte("# c\n123:abc\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(home, "config.toml"), []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
}

func load(t *testing.T, home string) *Config {
	t.Helper()
	c, err := Load(home)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func TestLoad(t *testing.T) {
	home := t.TempDir()
	os.WriteFile(filepath.Join(home, "key"), []byte("secret-key\r\n"), 0o600)
	write(t, home, `[models.a]
base_url = "http://x/v1/"
model = "m"
api_key_file = "key"
[models.b]
base_url = "http://y"
model = "n"
[sandbox]
enabled = false
`)
	c := load(t, home)
	if c.TelegramToken != "123:abc" {
		t.Errorf("token %q", c.TelegramToken)
	}
	a := c.DefaultModel()
	if a.Name != "a" || a.BaseURL != "http://x/v1" || a.APIKey != "secret-key" {
		t.Errorf("model %+v", a)
	}
	if len(a.Extra) != 0 || len(c.ModelNamed("b").Extra) != 0 {
		t.Errorf("b extra %v", c.ModelNamed("b").Extra)
	}
	if !slices.Contains(c.Secrets(), "secret-key") || c.Sandbox.Enabled || c.Search.Provider != "exa" {
		t.Errorf("config %+v", c)
	}
	if c.MaxSteps != 20 || c.Sandbox.Image != DefaultImage || a.Context != 32768 || a.Timeout != 900 {
		t.Errorf("defaults %+v %+v", c, a)
	}
}

func TestModelsKeepTheFilesOrder(t *testing.T) {
	home := t.TempDir()
	write(t, home, "[models.zeta]\nbase_url = \"http://x\"\nmodel = \"z\"\n[models.alpha]\nbase_url = \"http://x\"\nmodel = \"a\"\n"+
		"[models.mid]\nbase_url = \"http://x\"\nmodel = \"m\"\n")
	if names := load(t, home).ModelNames(); !reflect.DeepEqual(names, []string{"zeta", "alpha", "mid"}) {
		t.Errorf("order %v: the first is the default", names)
	}
}

func TestExtra(t *testing.T) {
	home := t.TempDir()
	write(t, home, "[models.q]\nbase_url = \"http://x\"\nmodel = \"q\"\nextra = { reasoning_effort = \"low\", temperature = 0.5 }\n")
	want := map[string]any{"reasoning_effort": "low", "temperature": 0.5}
	if got := load(t, home).DefaultModel().Extra; !reflect.DeepEqual(got, want) {
		t.Errorf("extra %v", got)
	}
}

func TestErrors(t *testing.T) {
	home := t.TempDir()
	var cerr *Error
	if _, err := Load(home); !errors.As(err, &cerr) {
		t.Errorf("no config: %v", err)
	}
	write(t, home, "[models.a]\nbase_url = \"http://x\"\nmodel = \"m\"\n[search]\nprovider = \"bing\"\n")
	if _, err := Load(home); err == nil || !strings.Contains(err.Error(), "exa or none") {
		t.Errorf("bad provider: %v", err)
	}
	write(t, home, "[models.a]\nmodel = \"m\"\n")
	if _, err := Load(home); err == nil || !strings.Contains(err.Error(), "needs base_url") {
		t.Errorf("no base_url: %v", err)
	}
	write(t, home, "[telegram]\n")
	if _, err := Load(home); err == nil || !strings.Contains(err.Error(), "no [models.*]") {
		t.Errorf("no models: %v", err)
	}
}

func TestSearchKeyFile(t *testing.T) {
	home := t.TempDir()
	write(t, home, "[models.a]\nbase_url = \"http://x\"\nmodel = \"m\"\n")
	if c := load(t, home); c.Search.Provider != "exa" || c.Search.ExaAPIKey != "" {
		t.Errorf("search %+v", c.Search)
	}
	os.WriteFile(filepath.Join(home, "exa-key"), []byte("# Exa\nek-123\n"), 0o600) // written by hold setup
	if c := load(t, home); c.Search.ExaAPIKey != "ek-123" || !slices.Contains(c.Secrets(), "ek-123") {
		t.Errorf("search %+v", c.Search)
	}
	write(t, home, "[models.a]\nbase_url = \"http://x\"\nmodel = \"m\"\n[search]\nexa_api_key = \"inline\"\n")
	if c := load(t, home); c.Search.ExaAPIKey != "inline" {
		t.Errorf("search %+v", c.Search)
	}
	t.Setenv("MY_KEY", "from-env")
	write(t, home, "[models.a]\nbase_url = \"http://x\"\nmodel = \"m\"\napi_key_env = \"MY_KEY\"\n")
	if c := load(t, home); c.DefaultModel().APIKey != "from-env" {
		t.Errorf("model %+v", c.DefaultModel())
	}
}

func TestSandboxSettings(t *testing.T) {
	home := t.TempDir()
	write(t, home, "[models.m]\nbase_url = \"http://x/v1\"\nmodel = \"m\"\n[sandbox]\nimage = \"my-image\"\ncpus = 3\nmemory = \"4g\"\n")
	c := load(t, home)
	if c.Sandbox.Image != "my-image" || c.Sandbox.CPUs != 3 || c.Sandbox.Memory != "4g" || !c.Sandbox.Enabled {
		t.Errorf("sandbox %+v", c.Sandbox)
	}
}

func TestHome(t *testing.T) {
	t.Setenv("HOME", "/h")
	for _, c := range []struct{ hold, lobsta, want string }{
		{"", "", "/h/.hold"},
		{"", "/old", "/old"}, // set for lobsta, hold's name before 0.9
		{"/new", "/old", "/new"},
	} {
		t.Setenv("HOLD_HOME", c.hold)
		t.Setenv("LOBSTA_HOME", c.lobsta)
		if got := Home(); got != c.want {
			t.Errorf("HOLD_HOME=%q LOBSTA_HOME=%q: %s, want %s", c.hold, c.lobsta, got, c.want)
		}
	}
}

func TestLobstasImageNameIsHolds(t *testing.T) {
	home := t.TempDir()
	write(t, home, "[models.m]\nbase_url = \"http://x/v1\"\nmodel = \"m\"\n[sandbox]\nimage = \"lobsta-sandbox:2\"\n")
	if c := load(t, home); c.Sandbox.Image != DefaultImage {
		t.Errorf("image %s, want %s", c.Sandbox.Image, DefaultImage)
	}
}

func TestMCP(t *testing.T) {
	home := t.TempDir()
	write(t, home, `[models.q]
base_url = "http://x"
model = "q"
[mcp_servers.zeta]
command = "~/bin/server"
args = ["--stdio"]
startup_timeout_sec = 20
[mcp_servers.anilist]
command = "mcp-for-anilist"
enabled_tools = ["anilist_library", "anilist_save"]
env_vars = ["ANILIST_TOKEN"]
note = " Use the anilist tools for the user's anime list. "
[mcp_servers.anilist.env]
ANILIST_TOKEN = "a-long-secret-token"
DEBUG = "1"
`)
	c := load(t, home)
	userHome, _ := os.UserHomeDir()
	want := []MCP{
		{Name: "zeta", Command: filepath.Join(userHome, "bin/server"), Args: []string{"--stdio"}},
		{Name: "anilist", Command: "mcp-for-anilist", EnabledTools: []string{"anilist_library", "anilist_save"}, EnvVars: []string{"ANILIST_TOKEN"},
			Env:  map[string]string{"ANILIST_TOKEN": "a-long-secret-token", "DEBUG": "1"},
			Note: "Use the anilist tools for the user's anime list."},
	}
	if !reflect.DeepEqual(c.MCP, want) {
		t.Errorf("mcp %+v", c.MCP)
	}
	secrets := strings.Join(c.Secrets(), " ")
	if !strings.Contains(secrets, "a-long-secret-token") || strings.Contains(" "+secrets+" ", " 1 ") {
		t.Errorf("secrets %q: the token, not DEBUG=1", secrets)
	}
	for text, problem := range map[string]string{
		"[mcp_servers.a]\n": "needs command",
		"[mcp_servers.a]\ncommand = [\"node\", \"x.js\"]\n":       "needs command",
		"[mcp_servers.a]\ncommand = \" \"\n":                      "needs command",
		"[mcp_servers.a]\ncommand = \"x\"\nargs = \"y\"\n":        "args must be a list",
		"[mcp_servers.a]\ncommand = \"x\"\nenabled_tools = [1]\n": "enabled_tools must be a list",
		"[mcp_servers.a]\ncommand = \"x\"\nenv = \"K=V\"\n":       "env must be a table",
		"[mcp_servers.a]\ncommand = \"x\"\nenv = { K = 1 }\n":     "env.K must be text",
		"[mcp_servers.a]\ncommand = \"x\"\nnote = \"a\\nb\"\n":    "note must be one line",
	} {
		write(t, home, "[models.q]\nbase_url = \"http://x\"\nmodel = \"q\"\n"+text)
		if _, err := Load(home); err == nil || !strings.Contains(err.Error(), problem) {
			t.Errorf("%q: error %v, want %q", text, err, problem)
		}
	}
}
