//go:build !windows

package update

import (
	"os"
	"syscall"
)

// Restart replaces the current process with the (freshly installed)
// executable. Under systemd with Restart=always, exiting would also work;
// exec keeps the same PID and works without a supervisor too.
func (u *Updater) Restart() {
	exe, err := u.executable()
	if err != nil {
		os.Exit(0)
	}
	if err := syscall.Exec(exe, os.Args, os.Environ()); err != nil && os.Getenv("CFM_PENDING_VERSION") != "" {
		_ = os.Unsetenv("CFM_PENDING_VERSION")
		if u.Rollback() == nil {
			_ = syscall.Exec(exe, os.Args, os.Environ())
		}
	}
	os.Exit(1)
}
