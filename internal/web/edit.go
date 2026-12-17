package web

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"path"
	"unicode/utf8"
)

const maxEdit = 5 << 20

// version identifies a file's content for save conflicts: SFTP mtimes have whole seconds, so the size rides along.
func version(fi fs.FileInfo) string { return fmt.Sprintf("%d-%d", fi.ModTime().Unix(), fi.Size()) }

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
	h.Set("X-Mtime", version(fi))
	w.Write(b)
	return nil
}

// fsWriteFile saves the editor's text. With ?mtime= it refuses (409 "changed") when the file is no longer that
// version, so a save never silently overwrites someone else's edit; without it the save is forced.
func (s *Server) fsWriteFile(w http.ResponseWriter, r *http.Request) error {
	// Read whole first: a body cut short must not reach writeFile's in-place fallback.
	b, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxEdit))
	if err != nil {
		if errors.As(err, new(*http.MaxBytesError)) {
			return errf(http.StatusRequestEntityTooLarge, "too large to save here (up to 5 MiB)")
		}
		return errf(http.StatusBadRequest, "save: %v", err)
	}
	sc, release, err := s.sftpFor(r)
	if err != nil {
		return err
	}
	defer release()
	p, err := requirePath(sc, r.URL.Query().Get("path"))
	if err != nil {
		return err
	}
	if want := r.URL.Query().Get("mtime"); want != "" {
		fi, err := sc.Stat(p)
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
		if fi == nil || version(fi) != want {
			return errf(http.StatusConflict, "changed")
		}
	}
	if err := writeFile(sc, p, bytes.NewReader(b)); err != nil {
		return err
	}
	fi, err := sc.Stat(p)
	if err != nil {
		return err
	}
	writeJSON(w, http.StatusOK, map[string]string{"mtime": version(fi)})
	return nil
}
