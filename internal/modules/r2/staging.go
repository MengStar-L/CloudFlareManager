package r2

import (
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
)

// CleanupStagedUploads removes upload staging files left behind by a crashed
// or force-killed process. Normal request paths always clean up after
// themselves, so at startup every remaining staging file is an orphan.
func CleanupStagedUploads(dir string, logger *slog.Logger) {
	if dir == "" {
		return
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	removed := 0
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasPrefix(entry.Name(), ".r2-upload-") {
			continue
		}
		if os.Remove(filepath.Join(dir, entry.Name())) == nil {
			removed++
		}
	}
	if removed > 0 && logger != nil {
		logger.Info("removed stale staged uploads", "count", removed, "dir", dir)
	}
}

var ErrStagingLimit = errors.New("上传分片过大或临时存储空间不足，请减小分片或稍后重试")

func (s Service) partLimit() int64 {
	if s.MaxPartBytes > 0 {
		return s.MaxPartBytes
	}
	return 5 << 30
}

type stagedFile struct {
	*os.File
	service                  Service
	limit, reserved, written int64
}

// Reserve known lengths up-front. For streamed bodies charge only bytes received.
// Parallel PUTs and S3 parts share one budget on the service's store.
func (f *stagedFile) reserve(n int64) error {
	if n <= f.reserved {
		return nil
	}
	if n > f.limit {
		return ErrStagingLimit
	}
	idx := f.service.Index
	idx.stagingMu.Lock()
	defer idx.stagingMu.Unlock()
	budget := f.service.StagingBytes
	if budget == 0 {
		budget = 8 << 30
	}
	delta := n - f.reserved
	if delta > budget-idx.stagedBytes {
		return ErrStagingLimit
	}
	if floor := f.service.MinFreeBytes; floor > 0 {
		free, err := diskAvailable(filepath.Dir(f.Name()))
		if err != nil {
			return err
		}
		if free < floor || delta > free-floor-idx.stagedPending {
			return ErrStagingLimit
		}
	}
	idx.stagedBytes += delta
	idx.stagedPending += delta
	f.reserved = n
	return nil
}

func (f *stagedFile) Write(b []byte) (int, error) {
	if err := f.reserve(f.written + int64(len(b))); err != nil {
		return 0, err
	}
	n, err := f.File.Write(b)
	idx := f.service.Index
	idx.stagingMu.Lock()
	idx.stagedPending -= int64(n)
	idx.stagingMu.Unlock()
	f.written += int64(n)
	return n, err
}

func removeStagedFile(f *stagedFile) {
	if f == nil {
		return
	}
	_ = f.Close()
	_ = os.Remove(f.Name())
	idx := f.service.Index
	idx.stagingMu.Lock()
	idx.stagedBytes -= f.reserved
	idx.stagedPending -= f.reserved - f.written
	f.written = 0
	f.reserved = 0
	idx.stagingMu.Unlock()
}

func (s Service) spool(source io.Reader, declared, limit int64) (*stagedFile, int64, []byte, error) {
	if declared > limit {
		return nil, 0, nil, ErrStagingLimit
	}
	directory := s.TempDir
	if directory == "" {
		directory = os.TempDir()
	}
	if err := os.MkdirAll(directory, 0750); err != nil {
		return nil, 0, nil, err
	}
	file, err := os.CreateTemp(directory, ".r2-upload-*")
	if err != nil {
		return nil, 0, nil, err
	}
	f := &stagedFile{File: file, service: s, limit: limit}
	if err := f.reserve(declared); err != nil {
		removeStagedFile(f)
		return nil, 0, nil, err
	}
	hash := sha256.New()
	// Hide promoted os.File.WriteString and ReadFrom, which bypass the budgeted Write method.
	size, err := io.Copy(io.MultiWriter(struct{ io.Writer }{f}, hash), source)
	if err != nil {
		removeStagedFile(f)
		return nil, 0, nil, fmt.Errorf("stage upload: %w", err)
	}
	return f, size, hash.Sum(nil), nil
}
