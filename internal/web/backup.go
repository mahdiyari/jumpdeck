package web

import (
	"bytes"
	"compress/gzip"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"time"

	"github.com/mahdiyari/jumpdeck/internal/store"
	"github.com/mahdiyari/jumpdeck/internal/vault"
)

// The whole compressed snapshot is authenticated before any of it is opened as SQLite.
const (
	backupMagic = "Jumpdeck\x01"
	saltSize    = 16
	maxBackup   = 128 << 20
	maxDatabase = 1 << 30
)

var tooLarge = errf(413, "backup too large for browser recovery (128 MiB encrypted, 1 GiB unpacked); use the offline backup procedure")

type compressedBackup struct{ bytes.Buffer }

func (b *compressedBackup) Write(p []byte) (int, error) {
	if b.Len()+len(p) > maxBackup-1024 {
		return 0, tooLarge
	}
	return b.Buffer.Write(p)
}

func (s *Server) backupPassword(r *http.Request, password string) error {
	ip := s.clientIP(r)
	if s.limited(ip) {
		return errf(429, "too many attempts; wait a minute")
	}
	if _, _, err := s.checkPassword(password); err != nil {
		var he httpError
		if errors.As(err, &he) && he.code == 401 {
			s.fail(ip)
			return errf(403, "incorrect current password")
		}
		return err
	}
	return nil
}

func (s *Server) backup(w http.ResponseWriter, r *http.Request) error {
	var b passwordBody
	if err := readJSON(r, &b); err != nil {
		return err
	}
	if !s.backupMu.TryLock() {
		return errf(409, "a backup or restore is already in progress")
	}
	defer s.backupMu.Unlock()
	if err := s.backupPassword(r, b.Password); err != nil {
		return err
	}
	dir, err := os.MkdirTemp(s.cfg.DataDir, ".backup-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(dir)
	path := filepath.Join(dir, "snapshot.db")
	if err := s.st.Snapshot(r.Context(), path); err != nil {
		return err
	}
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	var buf compressedBackup
	gz := gzip.NewWriter(&buf)
	if n, err := io.Copy(gz, io.LimitReader(f, maxDatabase+1)); err != nil {
		return err
	} else if n > maxDatabase {
		return tooLarge
	}
	if err := gz.Close(); err != nil {
		return err
	}
	salt := vault.NewKey()[:saltSize]
	sealed := vault.Seal(vault.KEK(b.Password, salt), buf.Bytes())
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("Content-Disposition", `attachment; filename="jumpdeck-`+time.Now().UTC().Format("2006-01-02-150405")+`.jumpdeck"`)
	w.Header().Set("Content-Length", strconv.Itoa(len(backupMagic)+saltSize+len(sealed)))
	io.WriteString(w, backupMagic)
	w.Write(salt)
	w.Write(sealed)
	return nil
}

func (s *Server) restore(w http.ResponseWriter, r *http.Request) error {
	if !s.backupMu.TryLock() {
		return errf(409, "a backup or restore is already in progress")
	}
	defer s.backupMu.Unlock()
	// Stream the parts in order. The scratch image has no /tmp for multipart spill files.
	r.Body = http.MaxBytesReader(w, r.Body, maxBackup+(64<<10))
	mr, err := r.MultipartReader()
	if err != nil {
		return errf(400, "expected a backup upload")
	}
	read := func(name string, limit int64) ([]byte, error) {
		part, err := mr.NextPart()
		if err != nil || part.FormName() != name {
			return nil, errf(400, "missing %s", name)
		}
		data, err := io.ReadAll(io.LimitReader(part, limit+1))
		if len(data) > int(limit) || errors.As(err, new(*http.MaxBytesError)) {
			return nil, tooLarge
		}
		if err != nil {
			return nil, errf(400, "incomplete backup upload")
		}
		return data, nil
	}
	current, err := read("currentPassword", 16<<10)
	if err != nil {
		return err
	}
	if err := s.backupPassword(r, string(current)); err != nil {
		return err
	}
	password, err := read("backupPassword", 16<<10)
	if err != nil {
		return err
	}
	data, err := read("backup", maxBackup)
	if err != nil {
		return err
	}
	const prefix = len(backupMagic) + saltSize
	if len(data) <= prefix || string(data[:len(backupMagic)]) != backupMagic {
		return errf(400, "not a supported Jumpdeck backup")
	}
	key := vault.KEK(string(password), data[len(backupMagic):prefix])
	plain, err := vault.Open(key, data[prefix:])
	if err != nil {
		return errf(400, "wrong backup password or damaged backup")
	}
	gz, err := gzip.NewReader(bytes.NewReader(plain))
	if err != nil {
		return errf(400, "invalid backup contents")
	}
	defer gz.Close()
	dir, err := os.MkdirTemp(s.cfg.DataDir, ".restore-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(dir)
	path := filepath.Join(dir, "snapshot.db")
	f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	n, err := io.Copy(f, io.LimitReader(gz, maxDatabase+1))
	closeErr := f.Close()
	if err != nil {
		return errf(400, "could not unpack backup: %v", err)
	}
	if closeErr != nil {
		return closeErr
	}
	if n > maxDatabase {
		return tooLarge
	}
	s.loginMu.Lock()
	defer s.loginMu.Unlock()
	var keyMismatch bool
	err = s.st.Restore(r.Context(), path, func(u store.User) error {
		dek, err := vault.Unwrap(string(password), u.KDFSalt, u.WrappedDEK)
		if err != nil || !vault.Check(dek, u.DEKCheck) {
			return errf(400, "backup password does not unlock the saved vault")
		}
		if u.TOTPSecretEnc != nil {
			if _, err := vault.Open(dek, u.TOTPSecretEnc); err != nil {
				return store.ErrSnapshot
			}
		}
		if s.cfg.KeyFile != "" {
			key, err := os.ReadFile(s.cfg.KeyFile)
			keyMismatch = !errors.Is(err, os.ErrNotExist) && !vault.Check(key, u.DEKCheck)
		}
		return nil
	})
	if errors.Is(err, store.ErrSnapshot) {
		return errf(400, "%v", err)
	}
	if err != nil {
		return err
	}
	s.revokeOthers("")
	writeJSON(w, http.StatusOK, map[string]bool{"keyMismatch": keyMismatch})
	close(s.cfg.Restart)
	return nil
}
