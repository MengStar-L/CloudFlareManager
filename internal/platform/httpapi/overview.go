package httpapi

import (
	"net/http"
	"sync"
	"time"
)

// Summaries are independent of the recent-object page and task history window.
func (a *API) overview(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	var objects, active, duplicates int64
	if err := a.deps.DB.QueryRowContext(ctx, `SELECT
    (SELECT count(*) FROM r2_objects WHERE state='committed'),
    (SELECT count(*) FROM jobs WHERE status IN ('running','pending')),
    (SELECT count(*) FROM (SELECT 1 FROM r2_objects GROUP BY physical_bucket_id,physical_key HAVING count(*)>1))`).Scan(&objects, &active, &duplicates); err != nil {
		writeError(w, 500, "overview_error", "读取概览统计失败")
		return
	}
	recent, err := a.deps.R2.RecentObjects(ctx, 8)
	if err != nil {
		writeError(w, 500, "overview_error", "读取最近对象失败")
		return
	}
	writeJSON(w, 200, map[string]any{"object_count": objects, "active_jobs": active, "duplicate_mappings": duplicates, "recent": recent})
}

type loginAttempt struct {
	first time.Time
	count int
}
type loginLimiter struct {
	mu    sync.Mutex
	peers map[string]loginAttempt
}

func (l *loginLimiter) allow(peer string, now time.Time) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.peers == nil {
		l.peers = make(map[string]loginAttempt)
	}
	entry := l.peers[peer]
	if entry.first.IsZero() || now.Sub(entry.first) >= time.Minute {
		if len(l.peers) >= 4096 {
			for id, item := range l.peers {
				if now.Sub(item.first) >= time.Minute {
					delete(l.peers, id)
				}
			}
			if len(l.peers) >= 4096 {
				return false
			}
		}
		entry = loginAttempt{first: now}
	}
	if entry.count >= 8 {
		return false
	}
	entry.count++
	l.peers[peer] = entry
	return true
}
func (l *loginLimiter) reset(peer string) { l.mu.Lock(); defer l.mu.Unlock(); delete(l.peers, peer) }
