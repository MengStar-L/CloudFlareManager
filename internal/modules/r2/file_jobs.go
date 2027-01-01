package r2

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/cf-r2-manager/cf-r2-manager/internal/platform/jobs"
)

const (
	FileMoveJobType   = "r2.files.move"
	FileDeleteJobType = "r2.files.delete"
)

type FileJobPayload struct {
	Source      string `json:"source"`
	Destination string `json:"destination,omitempty"`
	Overwrite   bool   `json:"overwrite,omitempty"`
	Prepared    bool   `json:"prepared,omitempty"`
}

type FileJobs struct {
	Service Service
	Jobs    *jobs.Store
}

func (h FileJobs) HandleMove(ctx context.Context, job jobs.Job) error {
	return h.runTreeJob(ctx, job, true)
}

func (h FileJobs) HandleDelete(ctx context.Context, job jobs.Job) error {
	return h.runTreeJob(ctx, job, false)
}

// Snapshot both trees and persist the retry boundary before the first mutation.
// A retry must never treat a new directory listing as permission to delete it.
func (h FileJobs) snapshot(ctx context.Context, job jobs.Job, p FileJobPayload) error {
	tx, err := h.Service.Index.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for i, prefix := range []string{p.Source, p.Destination} {
		if prefix == "" {
			continue
		}
		res, err := tx.ExecContext(ctx, `INSERT INTO r2_file_job_items(job_id,destination,object_key,object_id)
          SELECT ?,?,object_key,object_id FROM r2_objects WHERE state='committed' AND object_key>=? AND object_key<?`, job.ID, i, prefix, prefixEnd(prefix))
		if err != nil {
			return err
		}
		n, err := res.RowsAffected()
		if err != nil {
			return err
		}
		if i == 0 && n == 0 {
			return ErrObjectNotFound
		}
		if i == 1 && n > 0 && !p.Overwrite {
			return ErrFileConflict
		}
	}
	p.Prepared = true
	payload, err := json.Marshal(p)
	if err != nil {
		return err
	}
	res, err := tx.ExecContext(ctx, `UPDATE jobs SET payload_json=? WHERE id=? AND status='running' AND attempts=?`, string(payload), job.ID, job.Attempts)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n != 1 {
		return jobs.ErrNotFound
	}
	return tx.Commit()
}

type treeItem struct{ key, id, copied string }

func (h FileJobs) runTreeJob(ctx context.Context, job jobs.Job, move bool) error {
	p, err := decodeFileJob(job)
	if err != nil {
		return err
	}
	if _, err = validateDirectoryPath(p.Source, false); err != nil {
		return err
	}
	paths := []string{p.Source}
	if move {
		if _, err = validateDirectoryPath(p.Destination, false); err != nil {
			return err
		}
		if strings.HasPrefix(p.Source, p.Destination) || strings.HasPrefix(p.Destination, p.Source) {
			return ErrInvalidPath
		}
		paths = append(paths, p.Destination)
	} else {
		p.Destination = ""
	}
	ctx, guard, err := h.Service.BeginWebDAVTreeMutation(ctx, paths...)
	if err != nil {
		return err
	}
	if guard != nil {
		defer guard.Release()
	}
	if !p.Prepared {
		if move {
			if err := h.Service.ValidateDirectoryMove(ctx, p.Source, p.Destination, p.Overwrite); err != nil {
				return err
			}
		}
		if job.Attempts > 1 {
			return jobs.NewFailure("missing_snapshot", errors.New("任务缺少原始文件清单，请核对目录后重新发起"), true)
		}
		if err := h.snapshot(ctx, job, p); err != nil {
			return err
		}
	}
	db := h.Service.Index.db
	var total int
	if err := db.QueryRowContext(ctx, "SELECT COUNT(*) FROM r2_file_job_items WHERE job_id=? AND destination=0", job.ID).Scan(&total); err != nil {
		return err
	}
	if total == 0 {
		return jobs.NewFailure("missing_snapshot", errors.New("旧版任务缺少文件清单，请核对后重新发起"), true)
	}
	conflict := func(key string) error {
		return jobs.NewFailure("file_changed", fmt.Errorf("文件已更改，任务停止以保护新内容 %q: %w", key, ErrFileConflict), true)
	}
	// Close the query before processing a page so network I/O never holds a DB connection.
	each := func(destination bool, fn func(treeItem) error) error {
		prefix := p.Source
		if destination {
			prefix = p.Destination
		}
		after := ""
		for {
			rows, err := db.QueryContext(ctx, `SELECT object_key,object_id,copied_id FROM r2_file_job_items
              WHERE job_id=? AND destination=? AND object_key>? ORDER BY object_key LIMIT 256`, job.ID, destination, after)
			if err != nil {
				return err
			}
			var page []treeItem
			for rows.Next() {
				var it treeItem
				if err := rows.Scan(&it.key, &it.id, &it.copied); err != nil {
					rows.Close()
					return err
				}
				page = append(page, it)
			}
			rows.Close()
			if err := rows.Err(); err != nil {
				return err
			}
			for _, it := range page {
				if !strings.HasPrefix(it.key, prefix) {
					return ErrInvalidPath
				}
				if err := fn(it); err != nil {
					return err
				}
				after = it.key
			}
			if len(page) < 256 {
				return nil
			}
		}
	}
	target := func(it treeItem) string { return p.Destination + strings.TrimPrefix(it.key, p.Source) }
	if move {
		if p.Overwrite {
			if err := each(true, func(it treeItem) error {
				e := h.Service.DeleteConditional(ctx, it.key, MutationConditions{expectedID: it.id})
				if errors.Is(e, ErrObjectNotFound) {
					e = nil
				}
				if e != nil {
					return e
				}
				_, e = db.ExecContext(ctx, "DELETE FROM r2_file_job_items WHERE job_id=? AND destination=1 AND object_key=?", job.ID, it.key)
				return e
			}); err != nil {
				return err
			}
		}
		copied := 0
		if err := each(false, func(it treeItem) error {
			dest := target(it)
			copied++
			if it.copied != "" {
				obj, e := h.Service.Stat(ctx, dest)
				if e != nil && !errors.Is(e, ErrObjectNotFound) {
					return e
				}
				if obj.ObjectID != it.copied {
					return conflict(dest)
				}
				return nil
			}
			obj, e := h.Service.Stat(ctx, it.key)
			if e != nil {
				return e
			}
			if obj.ObjectID != it.id {
				return conflict(it.key)
			}
			result, e := h.Service.copyVersion(ctx, obj, dest, MutationConditions{IfNoneMatch: &EntityTagSet{Wildcard: true}})
			if errors.Is(e, ErrPreconditionFailed) {
				return conflict(dest)
			}
			if e != nil {
				return e
			}
			_, e = db.ExecContext(ctx, "UPDATE r2_file_job_items SET copied_id=? WHERE job_id=? AND object_key=? AND destination=0", result.Object.ObjectID, job.ID, it.key)
			if e != nil {
				return e
			}
			return h.progress(ctx, job.ID, .60*float64(copied)/float64(total))
		}); err != nil {
			return err
		}
	}
	done := 0
	return each(false, func(it treeItem) error {
		cond := MutationConditions{expectedID: it.id}
		start := 0.0
		if move {
			if it.copied == "" {
				return conflict(it.key)
			}
			cond.copiedKey, cond.copiedID = target(it), it.copied
			start = .60
		}
		e := h.Service.DeleteConditional(ctx, it.key, cond)
		if errors.Is(e, ErrFileConflict) {
			return conflict(it.key)
		}
		if e != nil && !errors.Is(e, ErrObjectNotFound) {
			return e
		}
		done++
		return h.progress(ctx, job.ID, start+(.95-start)*float64(done)/float64(total))
	})
}

func (h FileJobs) progress(ctx context.Context, jobID string, value float64) error {
	if h.Jobs == nil {
		return nil
	}
	return h.Jobs.SetProgress(ctx, jobID, value)
}

func decodeFileJob(job jobs.Job) (FileJobPayload, error) {
	var payload FileJobPayload
	if err := json.Unmarshal(job.Payload, &payload); err != nil {
		return FileJobPayload{}, fmt.Errorf("decode file job: %w", err)
	}
	if payload.Source == "" {
		return FileJobPayload{}, errors.New("source is required")
	}
	return payload, nil
}
