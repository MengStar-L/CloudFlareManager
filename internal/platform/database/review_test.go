package database

import (
	"context"
	"database/sql"
	"os"
	"path/filepath"
	"testing"
)

func TestReviewRestore(t *testing.T) {
	for _, mode := range []string{"empty", "unrelated"} {
		t.Run(mode, func(t *testing.T) {
			ctx := context.Background()
			dir := t.TempDir()
			src := filepath.Join(dir, "incoming.db")
			dst := filepath.Join(dir, "manager.db")
			db, err := Open(dst)
			if err != nil {
				t.Fatal(err)
			}
			db.Close()
			if err := os.WriteFile(src, []byte{}, 0600); err != nil {
				t.Fatal(err)
			}
			if mode == "unrelated" {
				b, err := sql.Open("sqlite", src)
				if err != nil {
					t.Fatal(err)
				}
				if _, err := b.Exec("CREATE TABLE unrelated (col TEXT)"); err != nil {
					t.Fatal(err)
				}
				b.Close()
			}
			prev, err := Restore(ctx, src, dst, true)
			t.Logf("preserved=%v err=%v", prev != "", err)
			if err == nil {
				t.Error("invalid application backup accepted")
			}
		})
	}
}

func TestRestorePreflight(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	src, dst := filepath.Join(dir, "valid.db"), filepath.Join(dir, "live.db")
	db, err := Open(src)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec("INSERT INTO admin_users VALUES(1,'test',1,1)"); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(dst, []byte("original"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := Restore(ctx, src, dst, true, func(context.Context, *sql.DB) error { return os.ErrInvalid }); err == nil {
		t.Fatal("ignored preflight error")
	}
	if b, _ := os.ReadFile(dst); string(b) != "original" {
		t.Fatal("preflight touched live data")
	}
	prev, err := Restore(ctx, src, dst, true)
	if err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(prev); string(b) != "original" {
		t.Fatal("lost previous database")
	}
	if state, err := InitializationState(ctx, dst); err != nil || state != "initialized" {
		t.Fatal(state, err)
	}
	if err := os.WriteFile(dst+"-wal", []byte("test"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := Restore(ctx, src, dst, true); err == nil {
		t.Fatal("accepted live WAL")
	}
}
