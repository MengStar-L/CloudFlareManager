//go:build linux || darwin || freebsd

package r2

import "golang.org/x/sys/unix"

func diskAvailable(dir string) (int64, error) {
	var stat unix.Statfs_t
	err := unix.Statfs(dir, &stat)
	return int64(stat.Bavail) * int64(stat.Bsize), err
}
