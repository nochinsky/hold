package cli

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"syscall"

	"github.com/nochinsky/hold/internal/config"
	"github.com/nochinsky/hold/internal/tools"
)

// fromLobsta moves lobsta's data folder (~/.lobsta) to hold's: hold was called lobsta before
// 0.9. Only into the default folder, once (while it doesn't exist), and never while lobsta
// runs. Its sandbox image gets hold's name and its containers are removed.
func fromLobsta(home string, box *tools.Sandbox) error {
	old := config.OldHome()
	if home != config.DefaultHome() || exists(home) || !exists(old) {
		return nil
	}
	if lock, err := os.Open(filepath.Join(old, "lobsta.lock")); err == nil {
		defer lock.Close()
		if syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB) != nil {
			return errors.New("lobsta is now called hold, and lobsta is still running: stop it " +
				"(Ctrl+C in its terminal, or  systemctl --user stop lobsta), then start hold again")
		}
	}
	if err := os.Rename(old, home); err != nil {
		return fmt.Errorf("lobsta is now called hold, but its folder couldn't be moved: %w", err)
	}
	os.Remove(filepath.Join(home, "lobsta.lock"))
	box.FromLobsta()
	fmt.Printf("lobsta is now called hold: moved %s to %s.\n\n", old, home)
	return nil
}

func exists(path string) bool {
	_, err := os.Lstat(path)
	return err == nil
}
