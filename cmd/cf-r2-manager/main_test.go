package main

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"testing"

	"github.com/cf-r2-manager/cf-r2-manager/internal/platform/database"
	"github.com/cf-r2-manager/cf-r2-manager/internal/platform/secret"
)

func TestInitRetryAndRestoreChecks(t *testing.T) {
	t.Setenv("CREDENTIALS_DIRECTORY", "")
	dir := t.TempDir()
	data := filepath.Join(dir, "data")
	config := filepath.Join(dir, "config.yaml")
	if err := os.WriteFile(config, []byte(fmt.Sprintf("data_dir: %s\n", filepath.ToSlash(data))), 0600); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	command := func(success bool, cmd string, args ...string) string {
		t.Helper()
		out.Reset()
		err := run(append([]string{cmd, "--config", config}, args...), &out, io.Discard)
		if (err == nil) != success {
			t.Fatalf("%s: %v %s", cmd, err, out.String())
		}
		return out.String()
	}
	t.Setenv("CF_R2_MANAGER_ADMIN_PASSWORD", "short")
	command(false, "init")
	if _, err := os.Stat(data); !os.IsNotExist(err) {
		t.Fatal("failed initialization created data")
	}
	if command(true, "init", "--check") != "empty\n" {
		t.Fatal("expected fresh state")
	}
	t.Setenv("CF_R2_MANAGER_ADMIN_PASSWORD", "temporary test password")
	command(true, "init")
	command(false, "init")
	if command(true, "init", "--check") != "initialized\n" {
		t.Fatal("expected initialized state")
	}
	keyPath := filepath.Join(data, "master.key")
	key, err := secret.LoadMasterKey(keyPath)
	if err != nil {
		t.Fatal(err)
	}
	cipher, err := secret.NewCipher(key)
	if err != nil {
		t.Fatal(err)
	}
	dbPath := filepath.Join(data, "manager.db")
	db, err := database.Open(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := secret.NewRepository(db, cipher).Put(context.Background(), "test", "fixture", "sample"); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	backup := filepath.Join(dir, "backup.db")
	command(true, "backup", "--output", backup)
	if err := os.WriteFile(keyPath, bytes.Repeat([]byte{42}, secret.KeySize), 0600); err != nil {
		t.Fatal(err)
	}
	command(false, "restore", "--input", backup, "--force")
	if matches, _ := filepath.Glob(dbPath + ".before-restore-*"); len(matches) != 0 {
		t.Fatal("changed database despite key mismatch")
	}
	if err := os.WriteFile(keyPath, key, 0600); err != nil {
		t.Fatal(err)
	}
	command(true, "restore", "--input", backup, "--force")
	command(true, "doctor")
	db, err = database.Open(backup)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec("DROP TABLE ai_request_logs"); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	command(false, "restore", "--input", backup, "--force")
}
