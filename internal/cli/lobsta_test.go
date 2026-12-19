package cli

import (
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"github.com/nochinsky/hold/internal/config"
	"github.com/nochinsky/hold/internal/tools"
)

func TestLobstasFolderMovesToHolds(t *testing.T) {
	h := t.TempDir()
	t.Setenv("HOME", h)
	old, home := filepath.Join(h, ".lobsta"), filepath.Join(h, ".hold")
	box := tools.NewSandbox(config.DefaultSandbox(), "false") // no image to rename
	if err := os.MkdirAll(filepath.Join(old, "chats"), 0o755); err != nil {
		t.Fatal(err)
	}
	os.WriteFile(filepath.Join(old, "config.toml"), []byte("x"), 0o600)
	lock, err := os.Create(filepath.Join(old, "lobsta.lock"))
	if err != nil {
		t.Fatal(err)
	}
	syscall.Flock(int(lock.Fd()), syscall.LOCK_EX) // lobsta is running

	if err := fromLobsta(home, box); err == nil || !strings.Contains(err.Error(), "still running") || exists(home) {
		t.Fatalf("moved while lobsta runs: %v", err)
	}
	lock.Close()
	if err := fromLobsta(filepath.Join(h, "other"), box); err != nil || exists(filepath.Join(h, "other")) || !exists(old) {
		t.Fatalf("moved into a folder given with --home or HOLD_HOME: %v", err)
	}
	if err := fromLobsta(home, box); err != nil {
		t.Fatal(err)
	}
	if exists(old) || !exists(filepath.Join(home, "config.toml")) || !exists(filepath.Join(home, "chats")) ||
		exists(filepath.Join(home, "lobsta.lock")) {
		t.Error("not moved as it was")
	}
	os.MkdirAll(old, 0o755) // once only: a ~/.lobsta made later is left alone
	if err := fromLobsta(home, box); err != nil || !exists(old) {
		t.Errorf("moved again: %v", err)
	}
}
