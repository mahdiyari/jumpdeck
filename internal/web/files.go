package web

import (
	"archive/zip"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"mime"
	"net/http"
	"os"
	"path"
	"sort"
	"strconv"
	"strings"

	"github.com/pkg/sftp"
)

func (s *Server) sftpFor(r *http.Request) (*sftp.Client, func(), error) {
	id, err := pathID(r)
	if err != nil {
		return nil, nil, err
	}
	sc, release, err := s.pool.SFTP(r.Context(), id)
	return sc, release, upstream(err)
}

// absPath resolves p against the remote home directory.
func absPath(sc *sftp.Client, p string) (string, error) {
	if !path.IsAbs(p) {
		wd, err := sc.Getwd()
		if err != nil {
			return "", err
		}
		p = path.Join(wd, p)
	}
	return path.Clean(p), nil
}

// withSFTP runs fn with a connected client and a resolved ?path= / body path.
func (s *Server) withSFTP(fn func(*sftp.Client) error) handlerFunc {
	return func(w http.ResponseWriter, r *http.Request) error {
		sc, release, err := s.sftpFor(r)
		if err != nil {
			return err
		}
		defer release()
		if err := fn(sc); err != nil {
			return err
		}
		return ok(w)
	}
}

type entry struct {
	Name   string `json:"name"`
	Size   int64  `json:"size"`
	Mode   string `json:"mode"`
	Perm   string `json:"perm"`
	IsDir  bool   `json:"isDir"`
	IsLink bool   `json:"isLink"`
	Mtime  int64  `json:"mtime"`
}

func unixMode(m fs.FileMode) uint32 {
	u := uint32(m.Perm())
	if m&fs.ModeSetuid != 0 {
		u |= 0o4000
	}
	if m&fs.ModeSetgid != 0 {
		u |= 0o2000
	}
	if m&fs.ModeSticky != 0 {
		u |= 0o1000
	}
	return u
}

func (s *Server) fsList(w http.ResponseWriter, r *http.Request) error {
	sc, release, err := s.sftpFor(r)
	if err != nil {
		return err
	}
	defer release()
	p, err := absPath(sc, r.URL.Query().Get("path"))
	if err != nil {
		return err
	}
	fis, err := sc.ReadDir(p)
	if err != nil {
		return err
	}
	out := make([]entry, len(fis))
	for i, fi := range fis {
		e := entry{Name: fi.Name(), Size: fi.Size(), Mode: fmt.Sprintf("%04o", unixMode(fi.Mode())),
			Perm: fi.Mode().String(), IsDir: fi.IsDir(), Mtime: fi.ModTime().Unix()}
		if fi.Mode()&fs.ModeSymlink != 0 {
			e.IsLink = true
			if st, err := sc.Stat(path.Join(p, fi.Name())); err == nil {
				e.IsDir = st.IsDir()
			}
		}
		out[i] = e
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].IsDir != out[j].IsDir {
			return out[i].IsDir
		}
		return strings.ToLower(out[i].Name) < strings.ToLower(out[j].Name)
	})
	writeJSON(w, 200, map[string]any{"path": p, "entries": out})
	return nil
}

func attachment(w http.ResponseWriter, name string) {
	w.Header().Set("Content-Disposition", mime.FormatMediaType("attachment", map[string]string{"filename": name}))
}

// fsDownload streams a file, or a directory as zip. Nothing is buffered whole.
func (s *Server) fsDownload(w http.ResponseWriter, r *http.Request) error {
	sc, release, err := s.sftpFor(r)
	if err != nil {
		return err
	}
	defer release()
	p, err := absPath(sc, r.URL.Query().Get("path"))
	if err != nil {
		return err
	}
	st, err := sc.Stat(p)
	if err != nil {
		return err
	}
	name := path.Base(p)
	if name == "/" {
		name = "root"
	}
	if !st.IsDir() {
		f, err := sc.Open(p)
		if err != nil {
			return err
		}
		defer f.Close()
		w.Header().Set("Content-Type", "application/octet-stream")
		w.Header().Set("Content-Length", strconv.FormatInt(st.Size(), 10))
		attachment(w, name)
		if _, err := io.Copy(w, f); err != nil {
			slog.Warn("download aborted", "path", p, "err", err)
		}
		return nil
	}

	w.Header().Set("Content-Type", "application/zip")
	attachment(w, name+".zip")
	zw := zip.NewWriter(w)
	walker := sc.Walk(p)
	for walker.Step() {
		if walker.Err() != nil {
			continue
		}
		fi := walker.Stat()
		rel := strings.TrimPrefix(strings.TrimPrefix(walker.Path(), p), "/")
		if rel == "" || !(fi.IsDir() || fi.Mode().IsRegular()) {
			continue
		}
		hdr, err := zip.FileInfoHeader(fi)
		if err != nil {
			continue
		}
		hdr.Name = path.Join(name, rel)
		if fi.IsDir() {
			hdr.Name += "/"
			zw.CreateHeader(hdr)
			continue
		}
		hdr.Method = zip.Deflate
		fw, err := zw.CreateHeader(hdr)
		if err != nil {
			slog.Warn("zip aborted", "path", p, "err", err)
			return nil
		}
		f, err := sc.Open(walker.Path())
		if err != nil {
			continue
		}
		_, err = io.Copy(fw, f)
		f.Close()
		if err != nil {
			slog.Warn("zip aborted", "path", p, "err", err)
			return nil
		}
	}
	zw.Close()
	return nil
}

// fsUpload pipes each multipart file straight into the remote file. A "dir" field creates a folder,
// a "path" field gives the next file's path relative to the upload folder.
func (s *Server) fsUpload(w http.ResponseWriter, r *http.Request) error {
	sc, release, err := s.sftpFor(r)
	if err != nil {
		return err
	}
	defer release()
	dir, err := absPath(sc, r.URL.Query().Get("path"))
	if err != nil {
		return err
	}
	mr, err := r.MultipartReader()
	if err != nil {
		return errf(400, "expected multipart upload")
	}
	var rel string
	for {
		part, err := mr.NextPart()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return errf(400, "upload: %v", err)
		}
		form := part.FormName()
		if form == "path" || form == "dir" {
			b, err := io.ReadAll(io.LimitReader(part, 4096))
			if err != nil {
				return errf(400, "upload: %v", err)
			}
			if form == "path" {
				rel = string(b)
				continue
			}
			p, err := under(dir, string(b))
			if err != nil {
				return err
			}
			if err := sc.MkdirAll(p); err != nil {
				return fmt.Errorf("create folder %s: %w", b, err)
			}
			continue
		}
		if form != "file" {
			continue
		}
		name := rel
		if rel = ""; name == "" {
			name = part.FileName()
		}
		p, err := under(dir, name)
		if err != nil {
			return err
		}
		f, err := sc.OpenFile(p, os.O_WRONLY|os.O_CREATE|os.O_TRUNC)
		if err != nil {
			return err
		}
		_, err = f.ReadFromWithConcurrency(part, 0)
		if cerr := f.Close(); err == nil {
			err = cerr
		}
		if err != nil {
			return fmt.Errorf("upload %s: %w", name, err)
		}
	}
	return ok(w)
}

// under joins an upload's relative path onto dir; cleaning it as a rooted path drops any "..".
func under(dir, rel string) (string, error) {
	c := path.Clean("/" + rel)
	if c == "/" {
		return "", errf(400, "bad upload name %q", rel)
	}
	return path.Join(dir, c), nil
}

type pathBody struct {
	Path string `json:"path"`
	From string `json:"from"`
	To   string `json:"to"`
	Mode string `json:"mode"`
}

func (s *Server) fsOp(op func(sc *sftp.Client, b pathBody) error) handlerFunc {
	return func(w http.ResponseWriter, r *http.Request) error {
		var b pathBody
		if err := readJSON(r, &b); err != nil {
			return err
		}
		return s.withSFTP(func(sc *sftp.Client) error { return op(sc, b) })(w, r)
	}
}

func requirePath(sc *sftp.Client, p string) (string, error) {
	if strings.TrimSpace(p) == "" {
		return "", errf(400, "path required")
	}
	return absPath(sc, p)
}

func (s *Server) fsMkdir(w http.ResponseWriter, r *http.Request) error {
	return s.fsOp(func(sc *sftp.Client, b pathBody) error {
		p, err := requirePath(sc, b.Path)
		if err != nil {
			return err
		}
		return sc.Mkdir(p)
	})(w, r)
}

func (s *Server) fsRename(w http.ResponseWriter, r *http.Request) error {
	return s.fsOp(func(sc *sftp.Client, b pathBody) error {
		from, err := requirePath(sc, b.From)
		if err != nil {
			return err
		}
		to, err := requirePath(sc, b.To)
		if err != nil {
			return err
		}
		return sc.Rename(from, to)
	})(w, r)
}

func (s *Server) fsDelete(w http.ResponseWriter, r *http.Request) error {
	return s.fsOp(func(sc *sftp.Client, b pathBody) error {
		p, err := requirePath(sc, b.Path)
		if err != nil {
			return err
		}
		return sc.RemoveAll(p)
	})(w, r)
}

func (s *Server) fsChmod(w http.ResponseWriter, r *http.Request) error {
	return s.fsOp(func(sc *sftp.Client, b pathBody) error {
		p, err := requirePath(sc, b.Path)
		if err != nil {
			return err
		}
		m, err := strconv.ParseUint(b.Mode, 8, 32)
		if err != nil || m > 0o7777 {
			return errf(400, "mode must be octal, e.g. 755")
		}
		return sc.Chmod(p, os.FileMode(m))
	})(w, r)
}
