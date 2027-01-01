// Package store is the SQLite persistence layer.
package store

import (
	"context"
	"database/sql"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	_ "modernc.org/sqlite"
)

//go:embed migrations/*.sql
var migrations embed.FS

var ErrNotFound = errors.New("not found")

type Store struct{ db *sql.DB }

func Open(dir string) (*Store, error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	names, err := migrations.ReadDir("migrations")
	if err != nil {
		return nil, err
	}
	// temp_store: temporary tables in memory, as the Docker image has no folder for them.
	dsn := "file:" + filepath.Join(dir, "jumpdeck.db") +
		"?_pragma=foreign_keys(1)&_pragma=journal_mode(WAL)&_pragma=busy_timeout(5000)&_pragma=temp_store(2)"
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	if err := migrate(context.Background(), db, names); err != nil {
		db.Close()
		return nil, err
	}
	return &Store{db}, nil
}

func (s *Store) Close() error { return s.db.Close() }

func migrate(ctx context.Context, db *sql.DB, names []os.DirEntry) error {
	var version int
	if err := db.QueryRowContext(ctx, "PRAGMA user_version").Scan(&version); err != nil {
		return err
	}
	if version < 0 || version > len(names) {
		return fmt.Errorf("unsupported database version %d", version)
	}
	for i := version; i < len(names); i++ {
		q, err := migrations.ReadFile("migrations/" + names[i].Name())
		if err != nil {
			return err
		}
		tx, err := db.BeginTx(ctx, nil)
		if err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, string(q)); err != nil {
			tx.Rollback()
			return fmt.Errorf("migration %s: %w", names[i].Name(), err)
		}
		if _, err := tx.ExecContext(ctx, fmt.Sprintf("PRAGMA user_version = %d", i+1)); err != nil {
			tx.Rollback()
			return err
		}
		if err := tx.Commit(); err != nil {
			return err
		}
	}
	return nil
}

func notFound(err error) error {
	if errors.Is(err, sql.ErrNoRows) {
		return ErrNotFound
	}
	return err
}

func affected(res sql.Result, err error) error {
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

// --- user ---

type User struct {
	KDFSalt, WrappedDEK, DEKCheck, TOTPSecretEnc []byte
}

// User returns ErrNotFound before first-run setup.
func (s *Store) User() (User, error) {
	var u User
	err := s.db.QueryRow("SELECT kdf_salt, wrapped_dek, dek_check, totp_secret_enc FROM user WHERE id = 1").
		Scan(&u.KDFSalt, &u.WrappedDEK, &u.DEKCheck, &u.TOTPSecretEnc)
	return u, notFound(err)
}

// CreateUser fails if the user already exists.
func (s *Store) CreateUser(u User) error {
	_, err := s.db.Exec("INSERT INTO user (id, kdf_salt, wrapped_dek, dek_check) VALUES (1, ?, ?, ?)",
		u.KDFSalt, u.WrappedDEK, u.DEKCheck)
	return err
}

func (s *Store) SetPassword(salt, wrapped []byte) error {
	return affected(s.db.Exec("UPDATE user SET kdf_salt = ?, wrapped_dek = ? WHERE id = 1", salt, wrapped))
}

func (s *Store) SetTOTP(enc []byte) error {
	return affected(s.db.Exec("UPDATE user SET totp_secret_enc = ? WHERE id = 1", enc))
}

// BannedUntil is in the past, or zero, when key may log in.
func (s *Store) BannedUntil(key string) (time.Time, error) {
	var until int64
	err := s.db.QueryRow("SELECT until FROM bans WHERE key = ?", key).Scan(&until)
	if errors.Is(err, sql.ErrNoRows) {
		return time.Time{}, nil
	}
	return time.Unix(until, 0), err
}

// Ban bans key for an hour, or for a day if its last ban ended less than 30 days ago.
func (s *Store) Ban(key string) error {
	now := time.Now()
	if _, err := s.db.Exec("DELETE FROM bans WHERE until < ?", now.AddDate(0, 0, -30).Unix()); err != nil {
		return err
	}
	_, err := s.db.Exec("INSERT INTO bans (key, until) VALUES (?, ?) ON CONFLICT (key) DO UPDATE SET until = ?",
		key, now.Add(time.Hour).Unix(), now.Add(24*time.Hour).Unix())
	return err
}

// Unban forgets the bans of key, or all with "".
func (s *Store) Unban(key string) error {
	_, err := s.db.Exec("DELETE FROM bans WHERE ? IN ('', key)", key)
	return err
}

// --- credentials ---

type Credential struct {
	ID        int64  `json:"id"`
	Name      string `json:"name"`
	Kind      string `json:"kind"`
	PublicKey string `json:"publicKey"`
	SecretEnc []byte `json:"-"`
}

const credCols = "id, name, kind, public_key, secret_enc"

func scanCred(sc interface{ Scan(...any) error }) (Credential, error) {
	var c Credential
	err := sc.Scan(&c.ID, &c.Name, &c.Kind, &c.PublicKey, &c.SecretEnc)
	return c, err
}

func (s *Store) Credentials() ([]Credential, error) {
	rows, err := s.db.Query("SELECT " + credCols + " FROM credentials ORDER BY name")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Credential{}
	for rows.Next() {
		c, err := scanCred(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

func (s *Store) Credential(id int64) (Credential, error) {
	c, err := scanCred(s.db.QueryRow("SELECT "+credCols+" FROM credentials WHERE id = ?", id))
	return c, notFound(err)
}

func (s *Store) SaveCredential(c *Credential) error {
	if c.ID == 0 {
		res, err := s.db.Exec("INSERT INTO credentials (name, kind, public_key, secret_enc) VALUES (?, ?, ?, ?)",
			c.Name, c.Kind, c.PublicKey, c.SecretEnc)
		if err != nil {
			return err
		}
		c.ID, err = res.LastInsertId()
		return err
	}
	return affected(s.db.Exec("UPDATE credentials SET name = ?, kind = ?, public_key = ?, secret_enc = ? WHERE id = ?",
		c.Name, c.Kind, c.PublicKey, c.SecretEnc, c.ID))
}

var ErrInUse = errors.New("in use")

func (s *Store) DeleteCredential(id int64) error {
	var n int
	if err := s.db.QueryRow("SELECT count(*) FROM hosts WHERE credential_id = ?", id).Scan(&n); err != nil {
		return err
	}
	if n > 0 {
		return ErrInUse
	}
	return affected(s.db.Exec("DELETE FROM credentials WHERE id = ?", id))
}

// --- hosts ---

type Host struct {
	ID             int64    `json:"id"`
	Name           string   `json:"name"`
	Hostname       string   `json:"hostname"`
	Port           int      `json:"port"`
	Username       string   `json:"username"`
	Auth           string   `json:"auth"`
	CredentialID   *int64   `json:"credentialId"`
	JumpHostID     *int64   `json:"jumpHostId"`
	Group          string   `json:"group"`
	Tags           []string `json:"tags"`
	Sort           int      `json:"sort"`
	Favorite       bool     `json:"favorite"`
	Temporary      bool     `json:"temporary"`
	MetricsEnabled bool     `json:"metricsEnabled"`
	Persist        string   `json:"persist"` // terminal sessions: agent | tmux | off
	Color          string   `json:"color"`   // #rrggbb, or empty
}

const hostCols = "id, name, hostname, port, username, auth, credential_id, jump_host_id, group_name, tags, sort, metrics_enabled, persist, color, favorite, temporary"

func scanHost(sc interface{ Scan(...any) error }) (Host, error) {
	var h Host
	var tags string
	err := sc.Scan(&h.ID, &h.Name, &h.Hostname, &h.Port, &h.Username, &h.Auth, &h.CredentialID,
		&h.JumpHostID, &h.Group, &tags, &h.Sort, &h.MetricsEnabled, &h.Persist, &h.Color, &h.Favorite, &h.Temporary)
	if err == nil {
		err = json.Unmarshal([]byte(tags), &h.Tags)
	}
	return h, err
}

func (s *Store) Hosts() ([]Host, error) {
	rows, err := s.db.Query("SELECT " + hostCols + " FROM hosts ORDER BY group_name, sort, name")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Host{}
	for rows.Next() {
		h, err := scanHost(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, h)
	}
	return out, rows.Err()
}

func (s *Store) Host(id int64) (Host, error) {
	h, err := scanHost(s.db.QueryRow("SELECT "+hostCols+" FROM hosts WHERE id = ?", id))
	return h, notFound(err)
}

// SetFavorite is independent of connection settings, even when another window has the host form open.
func (s *Store) SetFavorite(id int64, favorite bool) error {
	return affected(s.db.Exec("UPDATE hosts SET favorite = ?, temporary = temporary AND NOT ? WHERE id = ?", favorite, favorite, id))
}

func (s *Store) SaveHost(h *Host) error {
	if h.Tags == nil {
		h.Tags = []string{}
	}
	tags, _ := json.Marshal(h.Tags)
	args := []any{h.Name, h.Hostname, h.Port, h.Username, h.Auth, h.CredentialID, h.JumpHostID,
		h.Group, string(tags), h.Sort, h.MetricsEnabled, h.Persist, h.Color}
	if h.ID == 0 {
		res, err := s.db.Exec(`INSERT INTO hosts (id, name, hostname, port, username, auth, credential_id,
			jump_host_id, group_name, tags, sort, metrics_enabled, persist, color, temporary)
			VALUES ((SELECT last_id + 1 FROM host_sequence), ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`, append(args, h.Temporary)...)
		if err != nil {
			return err
		}
		h.Favorite = false
		h.ID, err = res.LastInsertId()
		return err
	}
	h.Temporary = false // Saving can promote a Quick Connect host, never demote a saved host.
	return notFound(s.db.QueryRow(`UPDATE hosts SET temporary = 0, name = ?, hostname = ?, port = ?, username = ?, auth = ?,
		credential_id = ?, jump_host_id = ?, group_name = ?, tags = ?, sort = ?, metrics_enabled = ?, persist = ?, color = ?
		WHERE id = ? RETURNING favorite`, append(args, h.ID)...).Scan(&h.Favorite))
}

// ConnectionUsers includes every host that reaches SSH through the changed host or credential.
func (s *Store) ConnectionUsers(hostID, credentialID int64) ([]int64, error) {
	rows, err := s.db.Query(`WITH RECURSIVE affected(id) AS (
		SELECT id FROM hosts WHERE id = ? OR credential_id = ?
		UNION SELECT h.id FROM hosts h JOIN affected a ON h.jump_host_id = a.id
	) SELECT id FROM affected`, hostID, credentialID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var ids []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}

// JumpUsers names the hosts that connect through host id.
func (s *Store) JumpUsers(id int64) ([]string, error) {
	rows, err := s.db.Query("SELECT name FROM hosts WHERE jump_host_id = ? ORDER BY name", id)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var names []string
	for rows.Next() {
		var n string
		if err := rows.Scan(&n); err != nil {
			return nil, err
		}
		names = append(names, n)
	}
	return names, rows.Err()
}

func (s *Store) DeleteHost(id int64) error {
	return affected(s.db.Exec("DELETE FROM hosts WHERE id = ?", id))
}

// ForgetTemporary never cascades into saved work. Check references in the same
// statement as the delete, including panes and saved layouts in the latest workspace.
func (s *Store) ForgetTemporary(id int64) (bool, error) {
	res, err := s.db.Exec(`DELETE FROM hosts WHERE id = ? AND temporary
		AND NOT EXISTS (SELECT 1 FROM hosts h WHERE h.jump_host_id = hosts.id)
		AND NOT EXISTS (SELECT 1 FROM term_sessions WHERE host_id = hosts.id)
		AND NOT EXISTS (SELECT 1 FROM tunnels WHERE host_id = hosts.id)
		AND NOT EXISTS (SELECT 1 FROM snippets WHERE host_id = hosts.id)
		AND NOT EXISTS (SELECT 1 FROM command_history WHERE host_id = hosts.id)
		AND NOT EXISTS (SELECT 1 FROM ui_state, json_tree(data) j WHERE j.key = 'hostId' AND j.atom = hosts.id)`, id)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n != 0, err
}

// --- known hosts ---

type KnownHost struct {
	Host        string `json:"host"`
	Port        int    `json:"port"`
	KeyType     string `json:"keyType"`
	KeyB64      string `json:"-"`
	Fingerprint string `json:"fingerprint"`
	FirstSeen   int64  `json:"firstSeen"`
}

func (s *Store) KnownHosts() ([]KnownHost, error) {
	rows, err := s.db.Query("SELECT host, port, key_type, key_b64, fingerprint_sha256, first_seen FROM known_hosts ORDER BY host, port")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []KnownHost{}
	for rows.Next() {
		var k KnownHost
		if err := rows.Scan(&k.Host, &k.Port, &k.KeyType, &k.KeyB64, &k.Fingerprint, &k.FirstSeen); err != nil {
			return nil, err
		}
		out = append(out, k)
	}
	return out, rows.Err()
}

func (s *Store) KnownHost(host string, port int) (KnownHost, error) {
	k := KnownHost{Host: host, Port: port}
	err := s.db.QueryRow("SELECT key_type, key_b64, fingerprint_sha256, first_seen FROM known_hosts WHERE host = ? AND port = ?",
		host, port).Scan(&k.KeyType, &k.KeyB64, &k.Fingerprint, &k.FirstSeen)
	return k, notFound(err)
}

// AddKnownHost never replaces an existing key: a changed key must be deleted explicitly first.
func (s *Store) AddKnownHost(k KnownHost) error {
	_, err := s.db.Exec(`INSERT INTO known_hosts (host, port, key_type, key_b64, fingerprint_sha256, first_seen)
		VALUES (?, ?, ?, ?, ?, ?) ON CONFLICT (host, port) DO NOTHING`,
		k.Host, k.Port, k.KeyType, k.KeyB64, k.Fingerprint, time.Now().Unix())
	return err
}

func (s *Store) DeleteKnownHost(host string, port int) error {
	return affected(s.db.Exec("DELETE FROM known_hosts WHERE host = ? AND port = ?", host, port))
}

// --- tunnels ---

type Tunnel struct {
	ID        int64  `json:"id"`
	HostID    int64  `json:"hostId"`
	Kind      string `json:"kind"`
	BindAddr  string `json:"bindAddr"`
	BindPort  int    `json:"bindPort"`
	DestHost  string `json:"destHost"`
	DestPort  int    `json:"destPort"`
	Autostart bool   `json:"autostart"`
}

const tunnelCols = "id, host_id, kind, bind_addr, bind_port, dest_host, dest_port, autostart"

func scanTunnel(sc interface{ Scan(...any) error }) (Tunnel, error) {
	var t Tunnel
	err := sc.Scan(&t.ID, &t.HostID, &t.Kind, &t.BindAddr, &t.BindPort, &t.DestHost, &t.DestPort, &t.Autostart)
	return t, err
}

func (s *Store) Tunnels() ([]Tunnel, error) {
	rows, err := s.db.Query("SELECT " + tunnelCols + " FROM tunnels ORDER BY id")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Tunnel{}
	for rows.Next() {
		t, err := scanTunnel(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

func (s *Store) Tunnel(id int64) (Tunnel, error) {
	t, err := scanTunnel(s.db.QueryRow("SELECT "+tunnelCols+" FROM tunnels WHERE id = ?", id))
	return t, notFound(err)
}

func (s *Store) SaveTunnel(t *Tunnel) error {
	args := []any{t.HostID, t.Kind, t.BindAddr, t.BindPort, t.DestHost, t.DestPort, t.Autostart}
	if t.ID == 0 {
		res, err := s.db.Exec(`INSERT INTO tunnels (host_id, kind, bind_addr, bind_port, dest_host, dest_port, autostart)
			VALUES (?, ?, ?, ?, ?, ?, ?)`, args...)
		if err != nil {
			return err
		}
		t.ID, err = res.LastInsertId()
		return err
	}
	return affected(s.db.Exec(`UPDATE tunnels SET host_id = ?, kind = ?, bind_addr = ?, bind_port = ?,
		dest_host = ?, dest_port = ?, autostart = ? WHERE id = ?`, append(args, t.ID)...))
}

func (s *Store) DeleteTunnel(id int64) error {
	return affected(s.db.Exec("DELETE FROM tunnels WHERE id = ?", id))
}

// --- terminal sessions (agent or tmux, so they outlive Jumpdeck) ---

type TermSession struct {
	ID      string
	HostID  int64
	Title   string
	Created int64
	Kind    string // agent | tmux
	Cols    int    // last known size, 0 if none
	Rows    int
}

func (s *Store) TermSessions() ([]TermSession, error) {
	rows, err := s.db.Query("SELECT id, host_id, title, created, kind, cols, rows FROM term_sessions")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []TermSession
	for rows.Next() {
		var t TermSession
		if err := rows.Scan(&t.ID, &t.HostID, &t.Title, &t.Created, &t.Kind, &t.Cols, &t.Rows); err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

func (s *Store) AddTermSession(t TermSession) error {
	_, err := s.db.Exec("INSERT INTO term_sessions (id, host_id, title, created, kind) VALUES (?, ?, ?, ?, ?)",
		t.ID, t.HostID, t.Title, t.Created, t.Kind)
	return err
}

func (s *Store) SetTermSize(id string, cols, rows int) error {
	_, err := s.db.Exec("UPDATE term_sessions SET cols = ?, rows = ? WHERE id = ?", cols, rows, id)
	return err
}

// --- UI state: the browser's workspaces and saved layouts ---

func (s *Store) UIState() (string, int64, error) {
	var data string
	var version int64
	err := s.db.QueryRow("SELECT data, version FROM ui_state WHERE id = 1").Scan(&data, &version)
	return data, version, err
}

// SetUIState returns the new version, or zero on conflict. writeID is the window's ID, a dot and a zero-padded
// counter: a save may also follow this window's own earlier writes, whose responses can be lost or still under way,
// but never a write by another window.
func (s *Store) SetUIState(data string, version int64, writeID string) (int64, error) {
	window, _, _ := strings.Cut(writeID, ".")
	var next int64
	err := s.db.QueryRow(`UPDATE ui_state SET data = json_remove(?, '$.quick'), write_id = ?, version = version + 1
		WHERE id = 1 AND (version = ? OR (write_id > ? AND write_id < ?))
		RETURNING version`, data, writeID, version, window+".", writeID).Scan(&next)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, nil
	}
	return next, err
}

func (s *Store) DeleteTermSession(id string) error {
	_, err := s.db.Exec("DELETE FROM term_sessions WHERE id = ?", id)
	return err
}
