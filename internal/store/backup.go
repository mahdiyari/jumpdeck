package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
)

// Snapshot includes committed WAL pages but not free pages or a separate WAL file.
func (s *Store) Snapshot(ctx context.Context, path string) error {
	_, err := s.db.ExecContext(ctx, "VACUUM INTO ?", path)
	return err
}

var ErrSnapshot = errors.New("invalid or incompatible Jumpdeck backup")

func checkSnapshot(ctx context.Context, conn *sql.Conn) error {
	var valid bool
	err := conn.QueryRowContext(ctx, `SELECT
		NOT EXISTS (SELECT type, name, tbl_name, sql FROM main.sqlite_schema EXCEPT SELECT type, name, tbl_name, sql FROM snapshot.sqlite_schema)
		AND NOT EXISTS (SELECT type, name, tbl_name, sql FROM snapshot.sqlite_schema EXCEPT SELECT type, name, tbl_name, sql FROM main.sqlite_schema)
		AND NOT EXISTS (SELECT 1 FROM pragma_foreign_key_check(NULL, 'snapshot'))`).Scan(&valid)
	if err != nil || !valid {
		return ErrSnapshot
	}
	var check string
	if err := conn.QueryRowContext(ctx, "PRAGMA snapshot.integrity_check").Scan(&check); err != nil || check != "ok" {
		return ErrSnapshot
	}
	return nil
}

// Rebuild the historical schema from trusted migrations before running anything that
// could fire triggers in the uploaded database.
func checkOldSnapshot(ctx context.Context, file string, names []os.DirEntry) error {
	db, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		return err
	}
	defer db.Close()
	db.SetMaxOpenConns(1)
	if err := migrate(ctx, db, names); err != nil {
		return err
	}
	conn, err := db.Conn(ctx)
	if err != nil {
		return err
	}
	defer conn.Close()
	if _, err := conn.ExecContext(ctx, "ATTACH DATABASE ? AS snapshot", file); err != nil {
		return ErrSnapshot
	}
	return checkSnapshot(ctx, conn)
}

func migrateSnapshot(ctx context.Context, file url.URL) error {
	names, err := migrations.ReadDir("migrations")
	if err != nil {
		return err
	}
	readOnly := file.String()
	file.RawQuery = "mode=rw&_pragma=foreign_keys(1)"
	db, err := sql.Open("sqlite", file.String())
	if err != nil {
		return err
	}
	defer db.Close()
	var version int
	if err := db.QueryRowContext(ctx, "PRAGMA user_version").Scan(&version); err != nil || version < 1 || version > len(names) {
		return ErrSnapshot
	}
	if version == len(names) {
		return nil
	}
	if err := checkOldSnapshot(ctx, readOnly, names[:version]); err != nil {
		return err
	}
	if err := migrate(ctx, db, names); err != nil {
		return ErrSnapshot
	}
	return nil
}

// Restore upgrades a disposable copy of the backup in isolation and copies only data,
// never schema or triggers. On success the service must restart: its pool, vault,
// sessions and pollers all belong to the previous installation.
func (s *Store) Restore(ctx context.Context, path string, verify func(User) error) error {
	abs, err := filepath.Abs(path)
	if err != nil {
		return err
	}
	file := url.URL{Scheme: "file", Path: abs, RawQuery: "mode=ro&immutable=1"}
	if err := migrateSnapshot(ctx, file); err != nil {
		return err
	}
	conn, err := s.db.Conn(ctx)
	if err != nil {
		return err
	}
	defer conn.Close()
	if _, err := conn.ExecContext(ctx, "ATTACH DATABASE ? AS snapshot", file.String()); err != nil {
		return ErrSnapshot
	}
	defer conn.ExecContext(context.Background(), "DETACH DATABASE snapshot")
	var version, snapshotVersion int
	if err := conn.QueryRowContext(ctx, "PRAGMA main.user_version").Scan(&version); err != nil {
		return err
	}
	if err := conn.QueryRowContext(ctx, "PRAGMA snapshot.user_version").Scan(&snapshotVersion); err != nil || version != snapshotVersion {
		return ErrSnapshot
	}
	if err := checkSnapshot(ctx, conn); err != nil {
		return err
	}
	var valid bool
	err = conn.QueryRowContext(ctx, `SELECT
		(SELECT count(*) FROM snapshot.host_sequence) = 1
		AND (SELECT typeof(last_id) = 'integer' AND last_id >= coalesce((SELECT max(id) FROM snapshot.hosts), 0) FROM snapshot.host_sequence)
		AND NOT EXISTS (SELECT 1 FROM snapshot.hosts WHERE NOT json_valid(tags))
		AND EXISTS (SELECT 1 FROM snapshot.ui_state WHERE id = 1 AND json_valid(data) AND typeof(version) = 'integer' AND version >= 0)`).Scan(&valid)
	if err != nil || !valid {
		return ErrSnapshot
	}
	var u User
	if err := conn.QueryRowContext(ctx, "SELECT kdf_salt, wrapped_dek, dek_check, totp_secret_enc FROM snapshot.user WHERE id = 1").
		Scan(&u.KDFSalt, &u.WrappedDEK, &u.DEKCheck, &u.TOTPSecretEnc); err != nil {
		return ErrSnapshot
	}
	if err := verify(u); err != nil {
		return err
	}
	tx, err := conn.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	// Jump hosts can appear after their clients. Check all references at commit.
	if _, err := tx.ExecContext(ctx, "PRAGMA defer_foreign_keys = ON"); err != nil {
		return err
	}
	tables := [...]string{"user", "credentials", "known_hosts", "hosts", "tunnels", "term_sessions", "metrics", "snippets", "command_history"}
	for i := len(tables) - 1; i >= 0; i-- {
		if _, err := tx.ExecContext(ctx, "DELETE FROM main."+tables[i]); err != nil {
			return err
		}
	}
	for _, table := range tables {
		if _, err := tx.ExecContext(ctx, "INSERT INTO main."+table+" SELECT * FROM snapshot."+table); err != nil {
			return err
		}
	}
	// Neither a queued autosave nor a deleted host ID should be valid again after rolling back.
	if _, err := tx.ExecContext(ctx, `UPDATE main.host_sequence SET last_id = max(last_id, (SELECT last_id FROM snapshot.host_sequence));
		UPDATE main.ui_state SET data = (SELECT data FROM snapshot.ui_state), write_id = '',
		version = max(version, (SELECT version FROM snapshot.ui_state)) + 1`); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	// We still hold the only connection. Don't admit any old requests after committing.
	s.db.Close()
	return nil
}

// Downgrade copies the data of the database current to a new one at to, in the layout of old: a database last used by
// an earlier version. What that layout has no place for is left out. It fails when a later migration removed or renamed
// something the earlier version needs.
func Downgrade(current, old, to string) error {
	odb, err := sql.Open("sqlite", "file:"+old+"?mode=ro&immutable=1")
	if err != nil {
		return err
	}
	defer odb.Close()
	var version int
	if err := odb.QueryRow("PRAGMA user_version").Scan(&version); err != nil {
		return err
	}
	names, err := migrations.ReadDir("migrations")
	if err != nil {
		return err
	}
	if version < 1 || version > len(names) {
		return fmt.Errorf("unsupported database version %d", version)
	}
	ctx := context.Background()
	db, err := sql.Open("sqlite", "file:"+to+"?_pragma=foreign_keys(1)&_pragma=busy_timeout(5000)&_pragma=temp_store(2)") // as in Open
	if err != nil {
		return err
	}
	defer db.Close()
	db.SetMaxOpenConns(1)
	if err := migrate(ctx, db, names[:version]); err != nil {
		return err
	}
	if _, err := db.ExecContext(ctx, "ATTACH DATABASE ? AS current", current); err != nil {
		return err
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	// Hosts can come before the jump hosts they name. All references are checked at commit.
	if _, err := tx.ExecContext(ctx, "PRAGMA defer_foreign_keys = ON"); err != nil {
		return err
	}
	// Brackets, as SQLite reads an unknown name in double quotes as text.
	rows, err := tx.QueryContext(ctx, `SELECT name, (SELECT group_concat('[' || name || ']') FROM pragma_table_info(t.name, 'main'))
		FROM main.sqlite_schema t WHERE type = 'table' AND name NOT LIKE 'sqlite%'`)
	if err != nil {
		return err
	}
	defer rows.Close()
	var copies []string
	for rows.Next() {
		var table, columns string
		if err := rows.Scan(&table, &columns); err != nil {
			return err
		}
		copies = append(copies, fmt.Sprintf("DELETE FROM main.[%s]; INSERT INTO main.[%[1]s] (%s) SELECT %[2]s FROM current.[%[1]s]", table, columns))
	}
	if err := rows.Err(); err != nil {
		return err
	}
	for _, q := range copies {
		if _, err := tx.ExecContext(ctx, q); err != nil {
			return err
		}
	}
	return tx.Commit()
}
