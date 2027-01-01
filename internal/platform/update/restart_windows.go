//go:build windows

package update

import (
	"os"
	"os/exec"
)

// Restart starts the new executable as a detached process and exits.
// Windows has no exec(2); the old process must terminate so the new one can
// take over the listeners.
func (u *Updater) Restart() {
	exe, err := u.executable()
	if err == nil {
		command := exec.Command(exe, os.Args[1:]...)
		command.Stdout, command.Stderr, command.Stdin = os.Stdout, os.Stderr, os.Stdin
		if err := command.Start(); err != nil && os.Getenv("CFM_PENDING_VERSION") != "" {
			_ = os.Unsetenv("CFM_PENDING_VERSION")
			if u.Rollback() == nil {
				u.Restart()
			}
			os.Exit(1)
		}
	}
	os.Exit(0)
}
