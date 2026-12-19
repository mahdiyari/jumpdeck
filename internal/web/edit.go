package web

import (
	"bytes"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"path"
	"unicode/utf8"

	"github.com/pkg/sftp"
)

const maxEdit = 5 << 20

// X-Mtime is an opaque content version: SFTP timestamps miss equal-sized edits within a second.
func checkVersion(sc *sftp.Client, p, want string) error {
	if want == "" {
		return nil
	}
	changed := errf(http.StatusConflict, "changed")
	fi, err := sc.Stat(p)
	if errors.Is(err, fs.ErrNotExist) {
		return changed
	}
	if err != nil {
		return err
	}
	if !fi.Mode().IsRegular() || fi.Size() > maxEdit {
		return changed
	}
	f, err := sc.Open(p)
	if errors.Is(err, fs.ErrNotExist) {
		return changed
	}
	if err != nil {
		return err
	}
	defer f.Close()
	h := sha256.New()
	// Large reads let SFTP pipeline requests instead of waiting a round trip per 32 KiB.
	if _, err := io.CopyBuffer(h, io.LimitReader(f, maxEdit+1), make([]byte, min(fi.Size()+1, 1<<20))); err != nil {
		return err
	}
	if fmt.Sprintf("%x", h.Sum(nil)) != want {
		return changed
	}
	return nil
}

// fsReadFile sends a text file for the editor, with its version in X-Mtime.
func (s *Server) fsReadFile(w http.ResponseWriter, r *http.Request) error {
	sc, release, err := s.sftpFor(r)
	if err != nil {
		return err
	}
	defer release()
	p, err := requirePath(sc, r.URL.Query().Get("path"))
	if err != nil {
		return err
	}
	// Stat before opening: opening a FIFO would block.
	fi, err := sc.Stat(p)
	if err != nil {
		return err
	}
	if !fi.Mode().IsRegular() {
		return errf(http.StatusBadRequest, "%s is not a regular file", path.Base(p))
	}
	tooBig := func(n int64) error {
		return errf(http.StatusRequestEntityTooLarge, "%s is %.1f MiB, too large to edit here (up to 5 MiB); download it instead", path.Base(p), float64(n)/(1<<20))
	}
	if fi.Size() > maxEdit {
		return tooBig(fi.Size())
	}
	f, err := sc.Open(p)
	if err != nil {
		return err
	}
	defer f.Close()
	b, err := io.ReadAll(io.LimitReader(f, maxEdit+1))
	if err != nil {
		return err
	}
	if len(b) > maxEdit {
		return tooBig(int64(len(b)))
	}
	if bytes.IndexByte(b[:min(len(b), 8192)], 0) >= 0 {
		return errf(http.StatusUnsupportedMediaType, "binary file")
	}
	// Decoding anything else as UTF-8 would mangle it on save.
	if !utf8.Valid(b) {
		return errf(http.StatusUnsupportedMediaType, "not UTF-8 text")
	}
	h := w.Header()
	h.Set("Content-Type", "text/plain; charset=utf-8")
	h.Set("Cache-Control", "no-store")
	h.Set("X-Mtime", fmt.Sprintf("%x", sha256.Sum256(b)))
	w.Write(b)
	return nil
}

// fsWriteFile saves the editor's text. With ?mtime= it refuses (409 "changed") when the file is no longer that
// version, so a save never silently overwrites someone else's edit; without it the save is forced.
func (s *Server) fsWriteFile(w http.ResponseWriter, r *http.Request) error {
	sc, release, err := s.sftpFor(r)
	if err != nil {
		return err
	}
	defer release()
	p, err := requirePath(sc, r.URL.Query().Get("path"))
	if err != nil {
		return err
	}
	// Two editor windows must not both pass the version check before either rename.
	key := r.PathValue("id") + ":" + p
	if _, busy := s.edits.LoadOrStore(key, struct{}{}); busy {
		return errf(http.StatusConflict, "another save is in progress; try again")
	}
	defer s.edits.Delete(key)
	h := sha256.New()
	body := io.TeeReader(http.MaxBytesReader(w, r.Body, maxEdit), h)
	if err := writeFile(sc, p, body, r.URL.Query().Get("mtime")); err != nil {
		if errors.As(err, new(*http.MaxBytesError)) {
			return errf(http.StatusRequestEntityTooLarge, "too large to save here (up to 5 MiB)")
		}
		return err
	}
	writeJSON(w, http.StatusOK, map[string]string{"mtime": fmt.Sprintf("%x", h.Sum(nil))})
	return nil
}
