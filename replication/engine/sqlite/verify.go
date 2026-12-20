package sqlite

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/LeanFoundry/pqlite/replication/engine"
	_ "github.com/LeanFoundry/pqlite/third_party/liustack-sqlite"
)

// VerifyCopied validates a finalized SQLite copy without using Open, which may
// create a database or run application migrations. The copy is opened through
// a read-only, query-only connector and is checked before its application
// schema/table inventory is recorded.
func (s *Store) VerifyCopied(ctx context.Context, dir string, files []engine.File) (engine.Verification, error) {
	if err := ctx.Err(); err != nil {
		return engine.Verification{}, err
	}
	if s.closed.Load() {
		return engine.Verification{}, errClosed
	}
	return VerifyFile(ctx, dir, files)
}

// VerifyFile checks the one SQLite file of a finalized copy as VerifyCopied
// does, for other engines whose copy is a SQLite file.
func VerifyFile(ctx context.Context, dir string, files []engine.File) (engine.Verification, error) {
	if err := safeCaptureDir(dir); err != nil {
		return engine.Verification{}, err
	}
	if len(files) != 1 {
		return engine.Verification{}, fmt.Errorf("sqlite: verify needs exactly one file, got %d", len(files))
	}
	name := files[0].Name
	if err := safeCaptureName(name); err != nil {
		return engine.Verification{}, err
	}
	p := filepath.Join(dir, filepath.FromSlash(name))
	if err := safeCaptureFile(dir, p); err != nil {
		return engine.Verification{}, err
	}
	db, err := sql.Open("sqlite", fileDSN(p,
		"mode=ro", "immutable=1", "_pragma=busy_timeout(10000)", "_pragma=query_only(1)", "_pragma=foreign_keys(1)"))
	if err != nil {
		return engine.Verification{}, err
	}
	defer db.Close()
	db.SetMaxOpenConns(1)
	if err := db.PingContext(ctx); err != nil {
		return engine.Verification{}, fmt.Errorf("sqlite: verify open: %w", err)
	}
	if err := sqliteIntegrity(ctx, db); err != nil {
		return engine.Verification{}, err
	}
	return sqliteInventory(ctx, db)
}

func sqliteIntegrity(ctx context.Context, db *sql.DB) error {
	rows, err := db.QueryContext(ctx, `PRAGMA quick_check`)
	if err != nil {
		return fmt.Errorf("sqlite: quick_check: %w", err)
	}
	defer rows.Close()
	var result string
	count := 0
	for rows.Next() {
		if err := rows.Scan(&result); err != nil {
			return fmt.Errorf("sqlite: quick_check scan: %w", err)
		}
		count++
		if !strings.EqualFold(strings.TrimSpace(result), "ok") {
			return fmt.Errorf("sqlite: quick_check: %s", result)
		}
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("sqlite: quick_check: %w", err)
	}
	if count != 1 {
		return fmt.Errorf("sqlite: quick_check returned %d rows", count)
	}
	if err := rows.Close(); err != nil {
		return fmt.Errorf("sqlite: quick_check close: %w", err)
	}
	rows, err = db.QueryContext(ctx, `PRAGMA foreign_key_check`)
	if err != nil {
		return fmt.Errorf("sqlite: foreign_key_check: %w", err)
	}
	defer rows.Close()
	if rows.Next() {
		return errors.New("sqlite: foreign_key_check reported a violation")
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("sqlite: foreign_key_check: %w", err)
	}
	return nil
}

func sqliteInventory(ctx context.Context, db *sql.DB) (engine.Verification, error) {
	rows, err := db.QueryContext(ctx, `SELECT name, sql FROM sqlite_master
 WHERE type = 'table' AND name NOT GLOB 'sqlite_*'
   AND name NOT GLOB '_pqlite_*'
 ORDER BY name`)
	if err != nil {
		return engine.Verification{}, fmt.Errorf("sqlite: schema inventory: %w", err)
	}
	var tables []engine.TableVerification
	for rows.Next() {
		var name, schema string
		if err := rows.Scan(&name, &schema); err != nil {
			rows.Close()
			return engine.Verification{}, fmt.Errorf("sqlite: schema inventory scan: %w", err)
		}
		if err := safeSQLiteIdentifier(name); err != nil {
			rows.Close()
			return engine.Verification{}, err
		}
		tables = append(tables, engine.TableVerification{Name: name, SQL: schema})
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return engine.Verification{}, fmt.Errorf("sqlite: schema inventory: %w", err)
	}
	if err := rows.Close(); err != nil {
		return engine.Verification{}, fmt.Errorf("sqlite: schema inventory close: %w", err)
	}
	out := engine.Verification{Tables: make([]engine.TableVerification, len(tables))}
	copy(out.Tables, tables)
	for i := range out.Tables {
		q := `SELECT COUNT(*) FROM "` + strings.ReplaceAll(out.Tables[i].Name, `"`, `""`) + `"`
		if err := db.QueryRowContext(ctx, q).Scan(&out.Tables[i].Rows); err != nil {
			return engine.Verification{}, fmt.Errorf("sqlite: count %q: %w", out.Tables[i].Name, err)
		}
	}
	return out, nil
}

func safeCaptureDir(dir string) error {
	if dir == "" || !filepath.IsAbs(dir) {
		return fmt.Errorf("sqlite: unsafe copy directory %q", dir)
	}
	st, err := os.Lstat(dir)
	if err != nil {
		return fmt.Errorf("sqlite: copy directory: %w", err)
	}
	if st.Mode()&os.ModeSymlink != 0 || !st.IsDir() {
		return fmt.Errorf("sqlite: unsafe copy directory %q", dir)
	}
	return nil
}

func safeCaptureName(name string) error {
	if name == "" || strings.ContainsAny(name, "\\\x00") || filepath.IsAbs(name) || filepath.Clean(name) != name || name == "." || name == ".." || strings.HasPrefix(name, ".."+string(filepath.Separator)) {
		return fmt.Errorf("sqlite: unsafe copy file name %q", name)
	}
	return nil
}

func safeCaptureFile(dir, p string) error {
	cur := dir
	rel, err := filepath.Rel(dir, p)
	if err != nil || filepath.IsAbs(rel) || filepath.Clean(rel) != rel {
		return fmt.Errorf("sqlite: unsafe copy path %q", p)
	}
	parts := strings.Split(rel, string(filepath.Separator))
	for _, part := range parts {
		cur = filepath.Join(cur, part)
		st, err := os.Lstat(cur)
		if err != nil {
			return fmt.Errorf("sqlite: copy file %q: %w", rel, err)
		}
		if st.Mode()&os.ModeSymlink != 0 {
			return fmt.Errorf("sqlite: symlink in copy path %q", rel)
		}
	}
	st, err := os.Stat(p)
	if err != nil {
		return err
	}
	if !st.Mode().IsRegular() {
		return fmt.Errorf("sqlite: copy file %q is not regular", rel)
	}
	return nil
}

func safeSQLiteIdentifier(name string) error {
	if name == "" || strings.ContainsRune(name, 0) {
		return fmt.Errorf("sqlite: unsafe table name %q", name)
	}
	return nil
}
