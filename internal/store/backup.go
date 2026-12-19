package store

import (
	"context"
	"errors"
	"net/url"
	"path/filepath"
)

// Snapshot includes committed WAL pages but not free pages or a separate WAL file.
func (s *Store) Snapshot(ctx context.Context, path string) error {
	_, err := s.db.ExecContext(ctx, "VACUUM INTO ?", path)
	return err
}

var ErrSnapshot = errors.New("invalid or incompatible Jumpdeck backup")

// Restore copies only data, never schema or triggers. On success the old service must restart:
// its pool, vault, sessions and pollers all belong to the previous installation.
func (s *Store) Restore(ctx context.Context, path string, verify func(User) error) error {
	abs, err := filepath.Abs(path)
	if err != nil {
		return err
	}
	conn, err := s.db.Conn(ctx)
	if err != nil {
		return err
	}
	defer conn.Close()
	file := url.URL{Scheme: "file", Path: abs, RawQuery: "mode=ro&immutable=1"}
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
	var valid bool
	err = conn.QueryRowContext(ctx, `SELECT
		NOT EXISTS (SELECT type, name, sql FROM main.sqlite_schema EXCEPT SELECT type, name, sql FROM snapshot.sqlite_schema)
		AND NOT EXISTS (SELECT type, name, sql FROM snapshot.sqlite_schema EXCEPT SELECT type, name, sql FROM main.sqlite_schema)
		AND (SELECT count(*) FROM snapshot.host_sequence) = 1
		AND EXISTS (SELECT 1 FROM snapshot.ui_state WHERE id = 1 AND json_valid(data))`).Scan(&valid)
	if err != nil || !valid {
		return ErrSnapshot
	}
	var check string
	if err := conn.QueryRowContext(ctx, "PRAGMA snapshot.integrity_check").Scan(&check); err != nil || check != "ok" {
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
