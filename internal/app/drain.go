package app

import (
	"context"
	"errors"
	"net/http"
	"sync"
	"time"
)

// Drain admits no new protocol operations or background jobs after the
// verified replacement is ready. Existing transfers retain their contexts.
type drainGate struct {
	mu      sync.Mutex
	active  int
	waiting chan struct{}
}

func (g *drainGate) enter() (func(), bool) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.waiting != nil {
		return nil, false
	}
	g.active++
	return func() {
		g.mu.Lock()
		defer g.mu.Unlock()
		g.active--
		if g.active == 0 && g.waiting != nil {
			close(g.waiting)
		}
	}, true
}

func (g *drainGate) begin(ctx context.Context) error {
	g.mu.Lock()
	if g.waiting != nil {
		g.mu.Unlock()
		return errors.New("更新已在进行中")
	}
	drained := make(chan struct{})
	g.waiting = drained
	if g.active == 0 {
		close(drained)
	}
	g.mu.Unlock()
	ctx, cancel := context.WithTimeout(ctx, 90*time.Second)
	defer cancel()
	select {
	case <-drained:
		if ctx.Err() == nil {
			return nil
		}
	case <-ctx.Done():
	}
	g.resume()
	return errors.New("等待上传或后台任务结束超时，已保留原版本，请稍后重试")
}

func (g *drainGate) resume() { g.mu.Lock(); g.waiting = nil; g.mu.Unlock() }
func (g *drainGate) wrap(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		release, ok := g.enter()
		if !ok {
			w.Header().Set("Retry-After", "10")
			http.Error(w, "服务正在更新，请稍后重试", http.StatusServiceUnavailable)
			return
		}
		defer release()
		next.ServeHTTP(w, r)
	})
}
