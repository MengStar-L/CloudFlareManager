//go:build !linux && !darwin && !freebsd && !windows

package r2

import "errors"

func diskAvailable(dir string) (int64, error) {
	return 0, errors.New("disk space check unsupported on this platform")
}
