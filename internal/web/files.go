package web

import (
	"archive/zip"
	"cmp"
	"context"
	"crypto/rand"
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
	"sync"
	"time"

	"github.com/mahdiyari/jumpdeck/internal/progress"
	"github.com/mahdiyari/jumpdeck/internal/term"
	"github.com/pkg/sftp"
	"golang.org/x/crypto/ssh"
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
	Target string `json:"target,omitempty"` // a symlink's target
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
	// Symlinks need two more round trips each; in parallel, as /usr/lib holds hundreds.
	var wg sync.WaitGroup
	sem := make(chan struct{}, 16)
	for i, fi := range fis {
		out[i] = entry{Name: fi.Name(), Size: fi.Size(), Mode: fmt.Sprintf("%04o", unixMode(fi.Mode())),
			Perm: fi.Mode().String(), IsDir: fi.IsDir(), Mtime: fi.ModTime().Unix()}
		if fi.Mode()&fs.ModeSymlink == 0 {
			continue
		}
		e := &out[i]
		e.IsLink = true
		wg.Go(func() {
			sem <- struct{}{}
			defer func() { <-sem }()
			full := path.Join(p, e.Name)
			e.Target, _ = sc.ReadLink(full)
			if st, err := sc.Stat(full); err == nil {
				e.IsDir = st.IsDir()
			}
		})
	}
	wg.Wait()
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

// fsDownload streams a file, or a folder or several ?path= as zip. Nothing is buffered whole.
func (s *Server) fsDownload(w http.ResponseWriter, r *http.Request) error {
	sc, release, err := s.sftpFor(r)
	if err != nil {
		return err
	}
	defer release()
	paths := r.URL.Query()["path"]
	if len(paths) == 0 {
		paths = []string{""}
	}
	for i, q := range paths {
		if paths[i], err = absPath(sc, q); err != nil {
			return err
		}
	}
	p := paths[0]
	st, err := sc.Stat(p)
	if err != nil {
		return err
	}
	name := path.Base(p)
	if len(paths) > 1 {
		name = path.Base(path.Dir(p))
	}
	if name == "/" {
		name = "root"
	}
	if len(paths) == 1 && !st.IsDir() {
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
	// What could not go in is listed in the zip itself: by then the response has started, so it can't fail.
	var skipped []string
	for _, root := range paths {
		// Each path is a top entry of the zip under its own name; a symlinked one (/var/www → /srv/www) is followed.
		top, walk := path.Base(root), root
		if top == "/" {
			top = ""
		}
		if fi, err := sc.Lstat(root); err == nil && fi.Mode()&fs.ModeSymlink != 0 {
			if walk, err = sc.RealPath(root); err != nil {
				skipped = append(skipped, fmt.Sprintf("%s: %v", top, err))
				continue
			}
		}
		walker := sc.Walk(walk)
		for walker.Step() {
			rel := path.Join(top, strings.TrimPrefix(walker.Path(), walk))
			if err := walker.Err(); err != nil {
				skipped = append(skipped, fmt.Sprintf("%s: %v", rel, err))
				continue
			}
			fi := walker.Stat()
			if fi.Mode()&fs.ModeSymlink != 0 {
				skipped = append(skipped, rel+": symlink, not followed")
				continue
			}
			if !(fi.IsDir() || fi.Mode().IsRegular()) || rel == "" {
				continue
			}
			hdr, err := zip.FileInfoHeader(fi)
			if err != nil {
				continue
			}
			hdr.Name = rel
			if fi.IsDir() {
				hdr.Name += "/"
				zw.CreateHeader(hdr)
				continue
			}
			f, err := sc.Open(walker.Path())
			if err != nil {
				skipped = append(skipped, fmt.Sprintf("%s: %v", rel, err))
				continue
			}
			hdr.Method = zip.Deflate
			fw, err := zw.CreateHeader(hdr)
			if err == nil {
				_, err = io.Copy(fw, f)
			}
			f.Close()
			if err != nil {
				slog.Warn("zip aborted", "path", walker.Path(), "err", err)
				return nil
			}
		}
	}
	if len(skipped) > 0 {
		if fw, err := zw.Create(name + "-not-included.txt"); err == nil {
			fmt.Fprintf(fw, "Jumpdeck could not include these:\n\n%s\n", strings.Join(skipped, "\n"))
		}
	}
	zw.Close()
	return nil
}

// fsUpload pipes each multipart file straight into the remote file (see writeFile). A "dir" field creates a folder,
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
	// skip=1: files that already exist are left alone and listed back.
	skip := r.URL.Query().Get("skip") == "1"
	skipped := []string{}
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
		if skip {
			if _, err := sc.Lstat(p); err == nil {
				skipped = append(skipped, name)
				continue
			}
		}
		if err := writeFile(sc, p, part); err != nil {
			return fmt.Errorf("upload %s: %w", name, err)
		}
	}
	writeJSON(w, 200, map[string]any{"skipped": skipped})
	return nil
}

// writeFile replaces name with r's content through a temp file renamed over it, so a failed or cut-short write never
// leaves half a file, keeping an existing file's mode and owner. Where that can't work (no write access to the folder,
// an owner the temp file can't take) it writes in place. A symlink is followed, not replaced.
// shortcut: a rename splits a hard-linked file from its other names; check nlink once pkg/sftp exposes it.
func writeFile(sc *sftp.Client, name string, r io.Reader) error {
	if fi, err := sc.Lstat(name); err == nil && fi.Mode()&fs.ModeSymlink != 0 {
		if name, err = sc.RealPath(name); err != nil {
			return err
		}
	}
	old, err := sc.Stat(name)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	if old != nil && !old.Mode().IsRegular() {
		return errf(400, "%s is not a regular file", path.Base(name))
	}
	tmp := path.Join(path.Dir(name), "."+path.Base(name)+".jdpart-"+rand.Text()[:8])
	f, err := sc.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_EXCL)
	if err != nil {
		if old == nil {
			return err
		}
		return writeInPlace(sc, name, r)
	}
	if old != nil {
		was, now := old.Sys().(*sftp.FileStat), (*sftp.FileStat)(nil)
		if st, err := f.Stat(); err == nil {
			now, _ = st.Sys().(*sftp.FileStat)
		}
		if was != nil && now != nil && (was.UID != now.UID || was.GID != now.GID) && f.Chown(int(was.UID), int(was.GID)) != nil {
			f.Close()
			sc.Remove(tmp)
			return writeInPlace(sc, name, r)
		}
		// after the chown, which clears setuid
		err = f.Chmod(old.Mode() & (fs.ModePerm | fs.ModeSetuid | fs.ModeSetgid | fs.ModeSticky))
	}
	if err == nil {
		_, err = f.ReadFromWithConcurrency(r, 0)
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = sc.PosixRename(tmp, name)
	}
	if err != nil {
		sc.Remove(tmp)
	}
	return err
}

func writeInPlace(sc *sftp.Client, name string, r io.Reader) error {
	f, err := sc.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_TRUNC)
	if err != nil {
		return err
	}
	_, err = f.ReadFromWithConcurrency(r, 0)
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	return err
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

// fsDelete removes paths with one rm -rf on the host: SFTP removes a tree an entry per round trip, slow on big ones.
func (s *Server) fsDelete(w http.ResponseWriter, r *http.Request) error {
	var b struct {
		Paths []string `json:"paths"`
	}
	if err := readJSON(r, &b); err != nil {
		return err
	}
	id, err := pathID(r)
	if err != nil {
		return err
	}
	sc, release, err := s.sftpFor(r)
	if err != nil {
		return err
	}
	defer release()
	if len(b.Paths) == 0 {
		return errf(400, "paths required")
	}
	for i, q := range b.Paths {
		if b.Paths[i], err = requirePath(sc, q); err != nil {
			return err
		}
	}
	if err := s.remove(r.Context(), id, sc, b.Paths); err != nil {
		return err
	}
	return ok(w)
}

// remove deletes absolute paths, recursively.
func (s *Server) remove(ctx context.Context, hostID int64, sc *sftp.Client, paths []string) error {
	cmd := "rm -rf --"
	for _, p := range paths {
		if p == "/" {
			return errf(400, "refusing to delete /")
		}
		cmd += " " + term.ShellQuote(p)
	}
	err := s.run(ctx, hostID, cmd)
	// An SFTP-only account has no shell (rm did nothing, or failed to start): what is left goes the slow way.
	for _, p := range paths {
		if _, serr := sc.Lstat(p); serr == nil {
			if rerr := sc.RemoveAll(p); rerr != nil {
				return cmp.Or(err, rerr)
			}
		}
	}
	return nil
}

// run runs cmd on the host; a command that fails becomes an error carrying its output.
func (s *Server) run(ctx context.Context, hostID int64, cmd string) error {
	c, release, err := s.pool.Get(ctx, hostID)
	if err != nil {
		return upstream(err)
	}
	defer release()
	ss, err := c.NewSession()
	if err != nil {
		return err
	}
	defer ss.Close()
	out, err := ss.CombinedOutput(cmd)
	if _, failed := errors.AsType[*ssh.ExitError](err); failed {
		return errf(500, "%s", cmp.Or(strings.TrimSpace(string(out)), err.Error()))
	}
	return err
}

// fsPaste copies or moves paths of host `from` into the ?path= folder. On one host that is a rename or cp -a there;
// across hosts the data streams through Jumpdeck. A copy onto a taken name gets " copy" added (Finder style); a move
// onto one fails, so nothing is overwritten. Progress streams as steps.
func (s *Server) fsPaste(w http.ResponseWriter, r *http.Request) error {
	var b struct {
		From  int64    `json:"from"`
		Paths []string `json:"paths"`
		Move  bool     `json:"move"`
	}
	if err := readJSON(r, &b); err != nil {
		return err
	}
	to, err := pathID(r)
	if err != nil {
		return err
	}
	if len(b.Paths) == 0 {
		return errf(400, "paths required")
	}
	same := b.From == to
	return streamSteps(w, r, func(ctx context.Context) (any, error) {
		dst, release, err := s.pool.SFTP(ctx, to)
		if err != nil {
			return nil, upstream(err)
		}
		defer release()
		src := dst
		if !same {
			var release2 func()
			if src, release2, err = s.pool.SFTP(ctx, b.From); err != nil {
				return nil, upstream(err)
			}
			defer release2()
		}
		dir, err := absPath(dst, r.URL.Query().Get("path"))
		if err != nil {
			return nil, err
		}
		verb := map[bool]string{false: "Copying", true: "Moving"}[b.Move]
		for _, q := range b.Paths {
			p, err := requirePath(src, q)
			if err != nil {
				return nil, err
			}
			name := path.Base(p)
			target := path.Join(dir, name)
			if same && b.Move && target == p {
				continue
			}
			if same && strings.HasPrefix(dir+"/", p+"/") {
				return nil, errf(400, "can't put %s inside itself", name)
			}
			if _, err := dst.Lstat(target); err == nil {
				if b.Move {
					return nil, errf(409, "%s already exists in %s", name, dir)
				}
				target = freeName(dst, target)
			}
			progress.Step(ctx, "%s %s", verb, name)
			switch {
			case same && b.Move:
				if err := dst.Rename(p, target); err != nil {
					// SFTP can't rename across filesystems; mv can.
					if merr := s.run(ctx, to, "mv -- "+term.ShellQuote(p)+" "+term.ShellQuote(target)); merr != nil {
						return nil, merr
					}
					if _, serr := dst.Lstat(p); serr == nil {
						return nil, err
					}
				}
			case same:
				cerr := s.run(ctx, to, "cp -a -- "+term.ShellQuote(p)+" "+term.ShellQuote(target))
				if _, serr := dst.Lstat(target); serr != nil {
					// no shell on the host: the slow way
					if err := copyTree(ctx, src, dst, p, target); err != nil {
						return nil, cmp.Or(cerr, err)
					}
				} else if cerr != nil {
					return nil, cerr
				}
			default:
				if err := copyTree(ctx, src, dst, p, target); err != nil {
					return nil, err
				}
				if b.Move {
					if err := s.remove(ctx, b.From, src, []string{p}); err != nil {
						return nil, fmt.Errorf("copied, but removing the original failed: %w", err)
					}
				}
			}
		}
		return nil, nil
	})
}

// freeName is p with " copy" (then " copy 2", …) before its extension, the first that does not exist.
func freeName(sc *sftp.Client, p string) string {
	dir, base := path.Split(p)
	ext := path.Ext(base)
	if ext == base {
		ext = "" // .bashrc
	}
	stem := strings.TrimSuffix(base, ext)
	for i := 1; ; i++ {
		n := dir + stem + " copy" + ext
		if i > 1 {
			n = dir + stem + " copy " + strconv.Itoa(i) + ext
		}
		if _, err := sc.Lstat(n); err != nil {
			return n
		}
	}
}

// copyTree copies a file or folder between two SFTP clients, keeping modes and symlinks; devices, sockets and pipes
// are left out.
func copyTree(ctx context.Context, src, dst *sftp.Client, from, to string) error {
	type dirMode struct {
		path string
		mode fs.FileMode
	}
	var dirs []dirMode // folder modes go on last, so a read-only folder can still be filled
	var last time.Time
	w := src.Walk(from)
	for w.Step() {
		if err := cmp.Or(w.Err(), ctx.Err()); err != nil {
			return err
		}
		fi := w.Stat()
		rel := strings.TrimPrefix(w.Path(), from)
		t := to + rel
		mode := fi.Mode() & (fs.ModePerm | fs.ModeSetuid | fs.ModeSetgid | fs.ModeSticky)
		switch {
		case fi.IsDir():
			if err := dst.Mkdir(t); err != nil {
				return err
			}
			dirs = append(dirs, dirMode{t, mode})
		case fi.Mode()&fs.ModeSymlink != 0:
			l, err := src.ReadLink(w.Path())
			if err == nil {
				err = dst.Symlink(l, t)
			}
			if err != nil {
				return err
			}
		case fi.Mode().IsRegular():
			if time.Since(last) > 300*time.Millisecond {
				progress.Step(ctx, "Copying %s", path.Base(from)+rel)
				last = time.Now()
			}
			f, err := src.Open(w.Path())
			if err != nil {
				return err
			}
			err = writeFile(dst, t, f)
			f.Close()
			if err == nil {
				err = dst.Chmod(t, mode)
			}
			if err != nil {
				return err
			}
		}
	}
	for i := len(dirs) - 1; i >= 0; i-- {
		dst.Chmod(dirs[i].path, dirs[i].mode)
	}
	return nil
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
