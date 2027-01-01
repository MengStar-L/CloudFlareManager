package d1

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cf-r2-manager/cf-r2-manager/internal/modules/r2"
	"github.com/cf-r2-manager/cf-r2-manager/internal/platform/accounts"
	"github.com/cf-r2-manager/cf-r2-manager/internal/platform/database"
	"github.com/cf-r2-manager/cf-r2-manager/internal/platform/secret"
)

type reviewBackup struct{}

func (reviewBackup) Put(ctx context.Context, req r2.PutRequest) (r2.Object, error) {
	_, err := io.ReadAll(req.Body)
	return r2.Object{}, err
}

type cancelBackup struct{ cancel context.CancelFunc }

func (b cancelBackup) Put(ctx context.Context, req r2.PutRequest) (r2.Object, error) {
	b.cancel()
	return r2.Object{}, ctx.Err()
}

func TestReviewD1(t *testing.T) {
	db, err := database.Open(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	cipher, _ := secret.NewCipher(bytes.Repeat([]byte{3}, secret.KeySize))
	s := accounts.NewStore(db, secret.NewRepository(db, cipher))
	ctx := context.Background()
	a, err := s.Create(ctx, accounts.CreateInput{Name: "test", CloudflareAccountID: "test", APIToken: "token"})
	if err != nil {
		t.Fatal(err)
	}
	var restores, queries atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/accounts/test/d1/database":
			var items []Database
			start, end := 0, 100
			if r.URL.Query().Get("page") == "2" {
				start, end = 100, 101
			}
			for i := start; i < end; i++ {
				items = append(items, Database{UUID: fmt.Sprint(i)})
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"success": true, "result": items})
		case "/accounts/test/d1/database/db/export":
			fmt.Fprintf(w, "{\"success\":true,\"result\":{\"result\":{\"signed_url\":\"http://%s/download\"}}}", r.Host)
		case "/download":
			fmt.Fprint(w, "backup")
		case "/accounts/test/d1/database/db/time_travel/restore":
			restores.Add(1)
			body, _ := io.ReadAll(r.Body)
			t.Log("query", r.URL.RawQuery, "body", string(body))
			if r.URL.Query().Get("bookmark") != "sample+/ &" {
				w.WriteHeader(400)
				fmt.Fprint(w, "{\"success\":false}")
				return
			}
			fmt.Fprint(w, "{\"success\":true,\"result\":{}}")
		case "/accounts/test/d1/database/db/query":
			queries.Add(1)
			time.Sleep(5 * time.Millisecond)
			fmt.Fprint(w, "{\"success\":true,\"result\":[{\"success\":true,\"meta\":{\"rows_written\":1,\"duration\":3.5}}]}")
		default:
			w.WriteHeader(404)
		}
	}))
	defer server.Close()
	client := Client{BaseURL: server.URL, HTTPClient: server.Client(), Accounts: s, DB: db, Backups: reviewBackup{}}
	if items, e := client.ListDatabases(ctx, a.ID); e != nil || len(items) != 101 {
		t.Fatal(len(items), e)
	}
	if _, err := client.TimeTravelRestore(ctx, a.ID, "db", "sample+/ &"); err != nil {
		t.Error("D1 mock checking query param", err)
	}
	cancelCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	client.Backups = cancelBackup{cancel}
	if _, err := client.TimeTravelRestore(cancelCtx, a.ID, "db", "sample+/ &"); !errors.Is(err, context.Canceled) || restores.Load() != 1 {
		t.Fatal("restore was not blocked on failed backup", err, restores.Load())
	}
	backups, err := client.ListBackups(ctx, a.ID, "db", 10)
	if err != nil || len(backups) != 2 || backups[0].Status != "error" || backups[0].FailureReason == "" || backups[1].Status != "completed" {
		t.Fatal(backups, err)
	}
	if _, _, err := client.QueryWithStatus(ctx, a.ID, "db", QueryInput{SQL: "SELECT 1"}); err != nil {
		t.Fatal(err)
	}
	history, err := client.History(ctx, a.ID, "db", 1)
	if err != nil || len(history) != 1 || history[0].DurationMS != 3.5 || history[0].ElapsedMS < 4 {
		t.Fatal(history, err)
	}
	if _, err := db.Exec("CREATE TRIGGER fail_history BEFORE INSERT ON d1_query_history BEGIN SELECT RAISE(ABORT,'history unavailable'); END"); err != nil {
		t.Fatal(err)
	}
	result, warning, err := client.QueryWithStatus(ctx, a.ID, "db", QueryInput{SQL: "INSERT INTO sample VALUES(1)"})
	t.Logf("success from mock, result=%v err=%v", result, err)
	if err != nil || warning == "" || len(result) != 1 || queries.Load() != 2 {
		t.Error("expected upstream result and a history warning")
	}
}
