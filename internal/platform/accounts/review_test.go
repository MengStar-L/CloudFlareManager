package accounts

import (
	"bytes"
	"context"
	"fmt"
	"path/filepath"
	"testing"
	"time"

	"github.com/cf-r2-manager/cf-r2-manager/internal/platform/database"
	"github.com/cf-r2-manager/cf-r2-manager/internal/platform/secret"
)

func TestReviewPool(t *testing.T) {
	db, err := database.Open(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	c, _ := secret.NewCipher(bytes.Repeat([]byte{3}, secret.KeySize))
	s := NewStore(db, secret.NewRepository(db, c))
	for i := 0; i < 6; i++ {
		_, err := s.Create(context.Background(), CreateInput{Name: fmt.Sprint(i), CloudflareAccountID: fmt.Sprint(i), APIToken: "token"})
		if err != nil {
			t.Fatal(err)
		}
	}
	for _, n := range []int{1, 16} {
		start := time.Now()
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		out := make(chan error, n)
		run := make(chan struct{})
		for i := 0; i < n; i++ {
			go func() { <-run; _, err := s.List(ctx); out <- err }()
		}
		close(run)
		nn := 0
		for j := 0; j < n; j++ {
			if err := <-out; err != nil {
				nn++
				if nn == 1 {
					t.Log("first err", err)
				}
			}
		}
		cancel()
		t.Logf("n=%d failures=%d duration=%v waitCount=%v waitDuration=%v", n, nn, time.Since(start), db.Stats().WaitCount, db.Stats().WaitDuration)
		if nn > 0 {
			t.Error("concurrent lists blocked")
		}
	}
}
