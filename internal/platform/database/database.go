package database

import (
	"context"
	"database/sql"
	"embed"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/google/uuid"
	_ "modernc.org/sqlite"
)

//go:embed migrations/*.sql
var migrations embed.FS

func Open(path string) (*sql.DB, error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
		return nil, fmt.Errorf("create database directory: %w", err)
	}
	dsn := "file:" + filepath.ToSlash(path) + "?_txlock=immediate&_pragma=busy_timeout(5000)&_pragma=foreign_keys(1)&_pragma=journal_mode(WAL)"
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(8)
	db.SetMaxIdleConns(4)
	db.SetConnMaxLifetime(time.Hour)
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	if err := db.PingContext(ctx); err != nil {
		db.Close()
		return nil, fmt.Errorf("open database: %w", err)
	}
	if err := migrate(ctx, db); err != nil {
		db.Close()
		return nil, err
	}
	return db, nil
}

func migrate(ctx context.Context, db *sql.DB) error {
	if _, err := db.ExecContext(ctx, `CREATE TABLE IF NOT EXISTS schema_migrations (
		version TEXT PRIMARY KEY,
		applied_at INTEGER NOT NULL
	)`); err != nil {
		return fmt.Errorf("create migration table: %w", err)
	}
	entries, err := fs.ReadDir(migrations, "migrations")
	if err != nil {
		return err
	}
	sort.Slice(entries, func(i, j int) bool { return entries[i].Name() < entries[j].Name() })
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".sql") {
			continue
		}
		var applied int
		if err := db.QueryRowContext(ctx, "SELECT COUNT(*) FROM schema_migrations WHERE version = ?", entry.Name()).Scan(&applied); err != nil {
			return err
		}
		if applied != 0 {
			continue
		}
		script, err := migrations.ReadFile("migrations/" + entry.Name())
		if err != nil {
			return err
		}
		tx, err := db.BeginTx(ctx, nil)
		if err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, string(script)); err != nil {
			tx.Rollback()
			return fmt.Errorf("apply migration %s: %w", entry.Name(), err)
		}
		if _, err := tx.ExecContext(ctx, "INSERT INTO schema_migrations(version, applied_at) VALUES(?, ?)", entry.Name(), time.Now().Unix()); err != nil {
			tx.Rollback()
			return err
		}
		if err := tx.Commit(); err != nil {
			return err
		}
	}
	return nil
}

func Backup(ctx context.Context, db *sql.DB, destination string) error {
	if destination == "" {
		return fmt.Errorf("backup destination is required")
	}
	if err := os.MkdirAll(filepath.Dir(destination), 0o750); err != nil {
		return err
	}
	if _, err := os.Stat(destination); err == nil {
		return fmt.Errorf("backup destination already exists: %s", destination)
	}
	escaped := strings.ReplaceAll(filepath.ToSlash(destination), "'", "''")
	if _, err := db.ExecContext(ctx, "VACUUM INTO '"+escaped+"'"); err != nil {
		return fmt.Errorf("backup database: %w", err)
	}
	return nil
}

func Restore(ctx context.Context, source, destination string, replace bool, checks ...func(context.Context, *sql.DB) error) (string, error) {
	if source == "" || destination == "" {
		return "", errors.New("restore source and destination are required")
	}
	info, err := os.Stat(source)
	if err != nil {
		return "", err
	}
	if !info.Mode().IsRegular() || info.Size() == 0 {
		return "", errors.New("empty or non-regular backup")
	}
	for _, path := range []string{source, destination} {
		for _, suffix := range []string{"-wal", "-shm", "-journal"} {
			if _, e := os.Stat(path + suffix); e == nil {
				return "", fmt.Errorf("检测到 SQLite 日志 %s，请先停服并完成检查点，勿直接删除日志", path+suffix)
			} else if !errors.Is(e, os.ErrNotExist) {
				return "", e
			}
		}
	}
	if err := os.MkdirAll(filepath.Dir(destination), 0750); err != nil {
		return "", err
	}
	temporary := destination + ".restore-" + uuid.NewString()
	if err := copyFile(source, temporary, 0600); err != nil {
		return "", err
	}
	defer os.Remove(temporary)
	for _, suffix := range []string{"-wal", "-shm", "-journal"} {
		defer os.Remove(temporary + suffix)
	}
	if err := validateBackup(ctx, temporary); err != nil {
		return "", err
	}
	// Exercise pending migrations and verify secrets before moving the current DB.
	db, err := Open(temporary)
	if err != nil {
		return "", err
	}
	if err := checkRestoredSchema(ctx, db); err != nil {
		db.Close()
		return "", err
	}
	for _, check := range checks {
		if err := check(ctx, db); err != nil {
			db.Close()
			return "", err
		}
	}
	if _, err := db.ExecContext(ctx, "DELETE FROM sessions"); err != nil {
		db.Close()
		return "", err
	}
	if err := db.Close(); err != nil {
		return "", err
	}
	if err := validateBackup(ctx, temporary); err != nil {
		return "", err
	}
	var previous string
	if current, err := os.Stat(destination); err == nil {
		if !replace || !current.Mode().IsRegular() || os.SameFile(current, info) {
			return "", fmt.Errorf("database already exists: %s", destination)
		}
		previous = destination + ".before-restore-" + time.Now().Format("20060102T150405.000000000")
		if err := os.Rename(destination, previous); err != nil {
			return "", fmt.Errorf("preserve current database: %w", err)
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return "", err
	}
	if err := os.Rename(temporary, destination); err != nil {
		_ = os.Remove(temporary)
		if previous != "" {
			return previous, errors.Join(err, os.Rename(previous, destination))
		}
		return "", fmt.Errorf("activate restored database: %w", err)
	}
	return previous, nil
}

// Check the migrated copy against this build's tables and columns. An entry
// in schema_migrations alone cannot prove a migration completed intact.
func checkRestoredSchema(ctx context.Context, db *sql.DB) error {
	expected, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		return err
	}
	defer expected.Close()
	expected.SetMaxOpenConns(1)
	if err := migrate(ctx, expected); err != nil {
		return err
	}
	const query = `SELECT m.name,p.name FROM sqlite_master AS m,pragma_table_info(m.name) AS p
 WHERE m.type='table' AND m.name NOT GLOB 'sqlite_*'`
	type field struct{ table, column string }
	read := func(conn *sql.DB) (map[field]bool, error) {
		rows, err := conn.QueryContext(ctx, query)
		if err != nil {
			return nil, err
		}
		defer rows.Close()
		found := map[field]bool{}
		for rows.Next() {
			var f field
			if err := rows.Scan(&f.table, &f.column); err != nil {
				return nil, err
			}
			found[f] = true
		}
		return found, rows.Err()
	}
	required, err := read(expected)
	if err != nil {
		return err
	}
	actual, err := read(db)
	if err != nil {
		return err
	}
	for f := range required {
		if !actual[f] {
			return fmt.Errorf("备份结构不完整，缺少 %s.%s", f.table, f.column)
		}
	}
	return nil
}

func validateBackup(ctx context.Context, path string) error {
	db, err := openReadOnly(path)
	if err != nil {
		return err
	}
	defer db.Close()
	var result string
	if err := db.QueryRowContext(ctx, "PRAGMA quick_check").Scan(&result); err != nil {
		return fmt.Errorf("validate backup: %w", err)
	}
	if result != "ok" {
		return fmt.Errorf("backup integrity check failed: %s", result)
	}
	var ok bool
	if err := db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM admin_users WHERE id=1 AND length(password_hash)>0)
       AND EXISTS(SELECT 1 FROM schema_migrations WHERE version='001_initial.sql')
       AND (SELECT count(*) FROM sqlite_master WHERE type='table' AND name IN ('accounts','encrypted_secrets','r2_objects','jobs','system_settings','sessions'))=6`).Scan(&ok); err != nil || !ok {
		return errors.New("备份缺少本程序数据表或管理员")
	}
	rows, err := db.QueryContext(ctx, "SELECT version FROM schema_migrations")
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			return err
		}
		if _, err := fs.Stat(migrations, "migrations/"+name); err != nil {
			return fmt.Errorf("不支持的备份版本 %q", name)
		}
	}
	if err := rows.Err(); err != nil {
		return err
	}
	if err := rows.Close(); err != nil {
		return err
	}
	var count int
	if err := db.QueryRowContext(ctx, "SELECT COUNT(*) FROM pragma_foreign_key_check").Scan(&count); err != nil {
		return err
	}
	if count != 0 {
		return errors.New("backup contains broken references")
	}
	return nil
}

func openReadOnly(path string) (*sql.DB, error) {
	u := url.URL{Path: filepath.ToSlash(path)}
	return sql.Open("sqlite", "file:"+u.EscapedPath()+"?mode=ro&_pragma=busy_timeout(5000)")
}

// InitializationState never creates a database or runs migrations.
func InitializationState(ctx context.Context, path string) (string, error) {
	if _, err := os.Stat(path); errors.Is(err, os.ErrNotExist) {
		return "empty", nil
	} else if err != nil {
		return "", err
	}
	db, err := openReadOnly(path)
	if err != nil {
		return "", err
	}
	defer db.Close()
	var initialized, hasData bool
	if err := db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM admin_users WHERE id=1), EXISTS(SELECT 1 FROM accounts) OR EXISTS(SELECT 1 FROM encrypted_secrets) OR EXISTS(SELECT 1 FROM r2_objects)`).Scan(&initialized, &hasData); err != nil {
		return "", err
	}
	if initialized {
		return "initialized", nil
	}
	if hasData {
		return "", errors.New("管理员缺失且数据库已有业务数据，请检查备份")
	}
	return "empty", nil
}

func copyFile(source, destination string, mode os.FileMode) error {
	input, err := os.Open(source)
	if err != nil {
		return fmt.Errorf("open backup: %w", err)
	}
	defer input.Close()
	output, err := os.OpenFile(destination, os.O_CREATE|os.O_EXCL|os.O_WRONLY, mode)
	if err != nil {
		return fmt.Errorf("create restored database: %w", err)
	}
	cleanup := true
	defer func() {
		_ = output.Close()
		if cleanup {
			_ = os.Remove(destination)
		}
	}()
	if _, err := io.Copy(output, input); err != nil {
		return fmt.Errorf("copy backup: %w", err)
	}
	if err := output.Sync(); err != nil {
		return err
	}
	if err := output.Close(); err != nil {
		return err
	}
	cleanup = false
	return nil
}
