package ai

import (
	"bytes"
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/cf-r2-manager/cf-r2-manager/internal/platform/accounts"
	"github.com/cf-r2-manager/cf-r2-manager/internal/platform/database"
	"github.com/cf-r2-manager/cf-r2-manager/internal/platform/secret"
)

func TestReviewAI(t *testing.T) {
	db, err := database.Open(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	cipher, _ := secret.NewCipher(bytes.Repeat([]byte{3}, secret.KeySize))
	s := accounts.NewStore(db, secret.NewRepository(db, cipher))
	a, err := s.Create(context.Background(), accounts.CreateInput{Name: "test", CloudflareAccountID: "test", APIToken: "token"})
	if err != nil {
		t.Fatal(err)
	}
	g := Gateway{DB: db, Accounts: s}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	g.record(ctx, "", a.ID, "model", 200, UsageMeasurement{Neurons: 2}, time.Second, context.Canceled)
	var total, logs int
	count := func() {
		if err := db.QueryRow("SELECT (SELECT COALESCE(SUM(requests),0) FROM ai_usage_daily),(SELECT count(*) FROM ai_request_logs)").Scan(&total, &logs); err != nil {
			t.Fatal(err)
		}
	}
	count()
	t.Logf("canceled totals=%d logs=%d", total, logs)
	if total != 1 || logs != 1 {
		t.Error("no usage recorded")
	}
	if _, err := db.Exec("CREATE TRIGGER fail_log BEFORE INSERT ON ai_request_logs BEGIN SELECT RAISE(ABORT,'log error'); END"); err != nil {
		t.Fatal(err)
	}
	g.record(context.Background(), "", a.ID, "model", 200, UsageMeasurement{Neurons: 2}, time.Second, nil)
	count()
	t.Logf("log error totals=%d logs=%d", total, logs)
	if total != 1 || logs != 1 {
		t.Error("mismatched counts")
	}
}
