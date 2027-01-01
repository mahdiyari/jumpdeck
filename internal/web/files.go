package web

import (
	"archive/zip"
	"bufio"
	"bytes"
	"cmp"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"errors"
	"fmt"
	"hash"
	"io"
	"io/fs"
	"log/slog"
	"mime"
	"net/http"
	"os"
	"path"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/mahdiyari/jumpdeck/internal/progress"
	"github.com/mahdiyari/jumpdeck/internal/sshpool"
	"github.com/mahdiyari/jumpdeck/internal/term"
	"github.com/pkg/sftp"
	"golang.org/x/crypto/ssh"
)

// asRoot: the request came in under /rootfs/, the file routes run as root through sudo.
func asRoot(r *http.Request) bool { return strings.Contains(r.URL.Path, "/rootfs") }

func (s *Server) sftpFor(r *http.Request) (*sftp.Client, func(), error) {
	id, err := pathID(r)
	if err != nil {
		return nil, nil, err
	}
	return s.sftpAs(r.Context(), id, asRoot(r))
}

func (s *Server) sftpAs(ctx context.Context, hostID int64, root bool) (*sftp.Client, func(), error) {
	if root {
		sc, release, err := s.pool.SudoSFTP(ctx, hostID, "")
		return sc, release, upstream(err)
	}
	sc, release, err := s.pool.SFTP(ctx, hostID)
	return sc, release, upstream(err)
}

// sudoLogin gives sudo on the host its password, for the /rootfs/ routes and root commands.
func (s *Server) sudoLogin(w http.ResponseWriter, r *http.Request) error {
	var b struct {
		Password string `json:"password"`
	}
	if err := readJSON(r, &b); err != nil {
		return err
	}
	id, err := pathID(r)
	if err != nil {
		return err
	}
	_, release, err := s.pool.SudoSFTP(r.Context(), id, b.Password)
	if err != nil {
		return upstream(err)
	}
	release()
	return ok(w)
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
	Owner  string `json:"owner"`
	Group  string `json:"group"`
	Bad    bool   `json:"bad,omitempty"` // not UTF-8: Name is escaped, and JSON can't carry the real one back
}

// idNames maps a host's user and group ids to names, from /etc/passwd and /etc/group, cached for a few minutes.
// shortcut: users from LDAP and the like show as numbers; run getent over SSH if that matters.
type idNames struct {
	at            time.Time
	users, groups map[uint32]string
}

func (s *Server) names(hostID int64, sc *sftp.Client) *idNames {
	s.mu.Lock()
	n := s.ids[hostID]
	s.mu.Unlock()
	if n != nil && time.Since(n.at) < 5*time.Minute {
		return n
	}
	n = &idNames{at: time.Now(), users: readIDs(sc, "/etc/passwd"), groups: readIDs(sc, "/etc/group")}
	s.mu.Lock()
	s.ids[hostID] = n
	s.mu.Unlock()
	return n
}

// readIDs reads name:x:id:… lines.
func readIDs(sc *sftp.Client, file string) map[uint32]string {
	m := map[uint32]string{}
	f, err := sc.Open(file)
	if err != nil {
		return m
	}
	defer f.Close()
	sn := bufio.NewScanner(io.LimitReader(f, 4<<20))
	for sn.Scan() {
		if parts := strings.SplitN(sn.Text(), ":", 4); len(parts) == 4 {
			if id, err := strconv.ParseUint(parts[2], 10, 32); err == nil {
				if _, dup := m[uint32(id)]; !dup {
					m[uint32(id)] = parts[0]
				}
			}
		}
	}
	return m
}

func (n *idNames) name(m map[uint32]string, id uint32) string {
	if s, ok := m[id]; ok {
		return s
	}
	return strconv.FormatUint(uint64(id), 10)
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
	hostID, _ := pathID(r) // sftpFor checked it
	out := make([]entry, len(fis))
	ids := s.names(hostID, sc)
	// Symlinks need two more round trips each; in parallel, as /usr/lib holds hundreds.
	var wg sync.WaitGroup
	sem := make(chan struct{}, 16)
	for i, fi := range fis {
		out[i] = entry{Name: fi.Name(), Size: fi.Size(), Mode: fmt.Sprintf("%04o", unixMode(fi.Mode())),
			Perm: fi.Mode().String(), IsDir: fi.IsDir(), Mtime: fi.ModTime().Unix()}
		if !utf8.ValidString(fi.Name()) {
			q := strconv.Quote(fi.Name())
			out[i].Name, out[i].Bad = q[1:len(q)-1], true
		}
		if st, ok := fi.Sys().(*sftp.FileStat); ok {
			out[i].Owner, out[i].Group = ids.name(ids.users, st.UID), ids.name(ids.groups, st.GID)
		}
		if fi.Mode()&fs.ModeSymlink == 0 {
			continue
		}
		e := &out[i]
		e.IsLink = true
		wg.Go(func() {
			sem <- struct{}{}
			defer func() { <-sem }()
			full := path.Join(p, fi.Name())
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

// bigReads reads a remote file 1 MiB at a time: pkg/sftp spreads a big read over concurrent requests, where
// ServeContent's 32 KiB reads would wait a round trip each.
type bigReads struct {
	f  *sftp.File
	br *bufio.Reader
}

func (b *bigReads) Read(p []byte) (int, error) {
	if b.br == nil {
		b.br = bufio.NewReaderSize(b.f, 1<<20)
	}
	return b.br.Read(p)
}

func (b *bigReads) Seek(off int64, whence int) (int64, error) {
	b.br = nil
	return b.f.Seek(off, whence)
}

func attachment(w http.ResponseWriter, name string) {
	w.Header().Set("Content-Disposition", mime.FormatMediaType("attachment", map[string]string{"filename": name}))
}

// The browser still downloads the attachment directly (including large files and zips).
// A parallel progress stream takes the paths (too many for a URL), owns a one-use ticket for them and can stop it.
type downloadWatch struct {
	ctx     context.Context
	paths   []string
	started chan struct{}
	done    chan error
}

func (s *Server) fsWatchDownload(w http.ResponseWriter, r *http.Request) error {
	var b struct{ Paths []string }
	if err := readJSON(r, &b); err != nil {
		return err
	}
	if len(b.Paths) == 0 {
		return errf(http.StatusBadRequest, "nothing to download")
	}
	return streamSteps(w, r, func(ctx context.Context) (any, error) {
		d := &downloadWatch{ctx, b.Paths, make(chan struct{}), make(chan error, 1)}
		id := rand.Text()
		key := r.URL.Path + "?" + id
		s.downloads.Store(key, d)
		defer s.downloads.Delete(key)
		progress.Step(ctx, "download %s", id)
		select {
		case <-ctx.Done():
			return nil, nil
		case <-time.After(30 * time.Second):
			return nil, errf(http.StatusRequestTimeout, "download did not start; check the browser's download permissions")
		case <-d.started:
		}
		select {
		case <-ctx.Done():
			return nil, nil
		case err := <-d.done:
			if errors.Is(err, context.Canceled) {
				return map[string]bool{"cancelled": true}, nil
			}
			return nil, err
		}
	})
}

func (s *Server) fsDownload(w http.ResponseWriter, r *http.Request) error {
	q := r.URL.Query()
	if !q.Has("ticket") {
		return errf(http.StatusGone, "Jumpdeck was updated; reload the page to download")
	}
	value, found := s.downloads.LoadAndDelete(r.URL.Path + "?" + q.Get("ticket"))
	if !found {
		return ok(w) // cancelled or expired: even an automatic Range retry must not restart it
	}
	d := value.(*downloadWatch)
	close(d.started)
	ctx, cancel := context.WithCancel(d.ctx)
	defer cancel()
	defer context.AfterFunc(r.Context(), cancel)()
	// A browser may have paused the download while Write is blocked. Interrupt that write
	// and join the callback before handing the connection back to net/http.
	ctrl := http.NewResponseController(w)
	interrupted := make(chan struct{})
	stop := context.AfterFunc(ctx, func() {
		ctrl.SetWriteDeadline(time.Now())
		close(interrupted)
	})
	out := &downloadWriter{ResponseWriter: w, ctx: ctx}
	err := s.sendDownload(out, r.WithContext(ctx), d.paths)
	if err == nil {
		err = out.err
	}
	if err == nil && out.size != "" && out.size != strconv.FormatInt(out.sent, 10) {
		err = io.ErrUnexpectedEOF // ServeContent does not return copy errors
	}
	if err == nil {
		err = ctrl.Flush()
	}
	if !stop() {
		<-interrupted
	}
	if err != nil && ctx.Err() != nil { // a client may hang up as soon as it has everything
		err = ctx.Err()
	}
	out.report()
	d.done <- err
	if err != nil {
		if out.started {
			panic(http.ErrAbortHandler) // never finish a partial zip as if it were complete
		}
		w.Header().Del("Content-Disposition")
		return ok(w) // the progress stream reports the error and handles any prompts
	}
	return nil
}

type downloadWriter struct {
	http.ResponseWriter
	ctx     context.Context
	started bool
	size    string
	sent    int64
	last    time.Time
	err     error
}

func (w *downloadWriter) WriteHeader(status int) {
	w.started = true
	w.size = w.Header().Get("Content-Length")
	if status >= 400 {
		w.err = errf(status, "%s", http.StatusText(status))
		return
	}
	w.ResponseWriter.WriteHeader(status)
}

func (w *downloadWriter) Write(p []byte) (int, error) {
	if err := cmp.Or(w.ctx.Err(), w.err); err != nil {
		return 0, err
	}
	if !w.started {
		w.WriteHeader(http.StatusOK)
	}
	n, err := w.ResponseWriter.Write(p)
	w.sent += int64(n)
	w.err = err
	if time.Since(w.last) > 250*time.Millisecond {
		w.report()
	}
	return n, err
}

func (w *downloadWriter) report() {
	progress.Step(w.ctx, "bytes %d %s", w.sent, w.size)
	w.last = time.Now()
}

// sendDownload streams a file, or a folder or several paths as zip. Nothing is buffered whole.
func (s *Server) sendDownload(w http.ResponseWriter, r *http.Request, paths []string) error {
	sc, release, err := s.sftpFor(r)
	if err != nil {
		return err
	}
	defer release()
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
		// Reading a FIFO or device blocks the host's shared SFTP session.
		if !st.Mode().IsRegular() {
			return errf(http.StatusBadRequest, "%s is not a regular file", name)
		}
		f, err := sc.Open(p)
		if err != nil {
			return err
		}
		defer f.Close()
		w.Header().Set("Content-Type", "application/octet-stream")
		attachment(w, name)
		if st.Size() == 0 {
			// /proc and /sys files say 0 bytes and have content: send what reading gives, without Range support.
			_, err := io.Copy(w, f)
			return err
		}
		// ServeContent answers Range requests, so a broken download resumes.
		http.ServeContent(w, r, name, st.ModTime(), &bigReads{f: f})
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
			if err := r.Context().Err(); err != nil {
				return err
			}
			// Never "..", even when the host answers RealPath oddly.
			rel := strings.TrimPrefix(path.Join("/", top, strings.TrimPrefix(walker.Path(), walk)), "/")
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
				return fmt.Errorf("zip %s: %w", rel, err)
			}
		}
	}
	if len(skipped) > 0 {
		if fw, err := zw.Create(name + "-not-included.txt"); err == nil {
			fmt.Fprintf(fw, "Jumpdeck could not include these:\n\n%s\n", strings.Join(skipped, "\n"))
		}
	}
	return zw.Close()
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
	accepted := 0
	// A multipart batch can fail after committing some files. Retry only the rest.
	defer func() { w.Header().Set("X-Jumpdeck-Accepted", strconv.Itoa(accepted)) }()
	var rel string
	for {
		if err := r.Context().Err(); err != nil {
			return err
		}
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
			accepted++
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
				accepted++
				continue
			}
		}
		if err := writeFile(sc, p, ctxReader{r.Context(), part}, ""); err != nil {
			return fmt.Errorf("upload %s: %w", name, err)
		}
		accepted++
	}
	writeJSON(w, 200, map[string]any{"skipped": skipped})
	return nil
}

// writeFile replaces name with r's content through a temp file renamed over it, so a failed or cut-short write never
// leaves half a file. Where that can't work (see startWrite) it overwrites name, after reading r whole.
// For editor saves, check the original immediately before replacement or truncation, not before the upload.
func writeFile(sc *sftp.Client, name string, r io.Reader, version string) error {
	name, err := resolveTarget(sc, name)
	if err != nil {
		return err
	}
	f, tmp, err := startWrite(sc, name, rand.Text()[:8])
	if err != nil {
		return err
	}
	if f == nil {
		b, err := io.ReadAll(io.LimitReader(r, chunkMax+1))
		if err != nil {
			return err
		}
		if len(b) > chunkMax {
			return errInPlace(name)
		}
		if err := checkVersion(sc, name, version); err != nil {
			return err
		}
		if f, err = sc.OpenFile(name, os.O_WRONLY|os.O_TRUNC); err != nil {
			return err
		}
		r = bytes.NewReader(b)
	}
	_, err = f.ReadFromWithConcurrency(r, 0)
	if err == nil && tmp != "" {
		err = checkVersion(sc, name, version)
	}
	return finishWrite(sc, f, tmp, name, false, err)
}

// errInPlace refuses to overwrite a big file in place: a cut-short or cancelled upload would destroy it.
func errInPlace(name string) error {
	return errf(http.StatusConflict, "%s can only be overwritten in place (no write access to its folder, or another user owns it), "+
		"which Jumpdeck does only for files up to %d MiB", path.Base(name), chunkMax>>20)
}

// resolveTarget is the file a write to name goes to: a symlink is followed, not replaced.
func resolveTarget(sc *sftp.Client, name string) (string, error) {
	if fi, err := sc.Lstat(name); err == nil && fi.Mode()&fs.ModeSymlink != 0 {
		return sc.RealPath(name)
	}
	return name, nil
}

func partName(name, id string) string {
	return path.Join(path.Dir(name), "."+path.Base(name)+".jdpart-"+id)
}

// privatePart is a private file's temp file inside its private folder, see privateDir.
const privatePart = "/.jdpart"

// privateDir makes a folder nobody else gets into. pkg/sftp can't create something with a mode, and whoever opens a
// file before it is made private reads what is written to it later. Keeps the setgid bit inherited from the parent.
func privateDir(sc *sftp.Client, p string) error {
	if err := sc.Mkdir(p); err != nil {
		return err
	}
	st, err := sc.Stat(p)
	if err == nil {
		err = sc.Chmod(p+"/.", st.Mode()&^0o077) // "/." as in copyTree
	}
	if err != nil {
		sc.RemoveDirectory(p)
	}
	return err
}

// dropTemp removes a temp file, and the private folder it may be in.
func dropTemp(sc *sftp.Client, tmp string) {
	sc.Remove(tmp)
	if dir, private := strings.CutSuffix(tmp, privatePart); private {
		sc.RemoveDirectory(dir)
	}
}

// startWrite opens a temp file next to name (named by id) that already has an existing file's owner and mode. Where
// that can't work (no write access to the folder, an owner the temp file can't take), f is nil: only overwriting name
// in place is left, which the caller does once it has all of the content.
// shortcut: a rename splits a hard-linked file from its other names; check nlink once pkg/sftp exposes it.
func startWrite(sc *sftp.Client, name, id string) (f *sftp.File, tmp string, err error) {
	old, err := sc.Stat(name)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return nil, "", err
	}
	if old != nil && !old.Mode().IsRegular() {
		return nil, "", errf(400, "%s is not a regular file", path.Base(name))
	}
	tmp = partName(name, id)
	if old != nil && old.Mode()&0o004 == 0 { // not for everyone's eyes, so neither is the temp file
		if privateDir(sc, tmp) != nil {
			return nil, "", nil
		}
		tmp += privatePart
	}
open:
	if f, err = sc.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_EXCL); err != nil {
		if old == nil {
			return nil, "", err
		}
		sc.RemoveDirectory(partName(name, id)) // the private folder, if there is one
		return nil, "", nil
	}
	if old == nil {
		return f, tmp, nil
	}
	was, now := old.Sys().(*sftp.FileStat), (*sftp.FileStat)(nil)
	if st, err := f.Stat(); err == nil {
		now, _ = st.Sys().(*sftp.FileStat)
	}
	if was != nil && now != nil && (was.UID != now.UID || was.GID != now.GID) && f.Chown(int(was.UID), int(was.GID)) != nil {
		f.Close()
		dropTemp(sc, tmp)
		if part := partName(name, id); tmp != part {
			// A setgid folder gives its group to the files in it, but making a folder private can take that away.
			tmp = part
			goto open
		}
		return nil, "", nil
	}
	// after the chown, which clears setuid
	if err := f.Chmod(old.Mode() & (fs.ModePerm | fs.ModeSetuid | fs.ModeSetgid | fs.ModeSticky)); err != nil {
		f.Close()
		dropTemp(sc, tmp)
		return nil, "", err
	}
	return f, tmp, nil
}

// finishWrite closes f and, unless err, puts a temp file in place; a failed one is removed.
func finishWrite(sc *sftp.Client, f *sftp.File, tmp, name string, skip bool, err error) error {
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if tmp == "" {
		return err
	}
	if err == nil && skip {
		// Keep existing also covers a file created while the chunks were in flight.
		if err = sc.Rename(tmp, name); err != nil {
			if _, statErr := sc.Lstat(name); statErr == nil {
				err = errf(http.StatusConflict, "destination appeared during upload; kept the existing file")
			}
		}
	} else if err == nil {
		err = sc.PosixRename(tmp, name)
	}
	if err != nil {
		dropTemp(sc, tmp)
	} else if dir, private := strings.CutSuffix(tmp, privatePart); private {
		sc.RemoveDirectory(dir)
	}
	return err
}

// chunkMax bounds one piece of a big upload: requests stay under proxies' body limits (Cloudflare's is 100 MB).
const chunkMax = 8 << 20

type uploadReceipt struct {
	offset int64
	sum    []byte
}

// fsUploadChunk writes one piece of a big upload at ?offset=. ?id= (made by the browser) names the upload's temp file;
// the first piece starts it like writeFile, but never in place (errInPlace). ?final=1 puts the file in place; DELETE
// drops an unfinished upload. A piece may be sent again after a failure: it lands at its offset.
// shortcut: a tab closed mid-upload leaves its hidden .jdpart file or folder; sweep old ones if that turns up in practice.
func (s *Server) fsUploadChunk(w http.ResponseWriter, r *http.Request) error {
	sc, release, err := s.sftpFor(r)
	if err != nil {
		return err
	}
	defer release()
	q := r.URL.Query()
	name, err := requirePath(sc, q.Get("path"))
	if err != nil {
		return err
	}
	skip := q.Get("skip") == "1"
	if !skip {
		if name, err = resolveTarget(sc, name); err != nil {
			return err
		}
	}
	id := q.Get("id")
	if len(id) < 16 || len(id) > 64 || strings.Trim(id, "0123456789abcdef") != "" {
		return errf(400, "bad upload id")
	}
	part := partName(name, id)
	drop := func() {
		dropTemp(sc, part+privatePart)
		sc.Remove(part)
	}
	if r.Method == http.MethodDelete {
		drop()
		return ok(w)
	}
	offset, err := strconv.ParseInt(q.Get("offset"), 10, 64)
	if err != nil || offset < 0 {
		return errf(400, "bad offset")
	}
	final := q.Get("final") == "1"
	var body io.Reader = http.MaxBytesReader(w, r.Body, chunkMax)
	var h hash.Hash
	if final {
		h = sha256.New()
		body = io.TeeReader(body, h)
	}
	// A proxy timeout can overlap the original write. Only replay a confirmed rename,
	// scoped to this host, root mode, target, upload ID and exact final piece.
	key := struct{ route, name, id string }{r.URL.Path, name, id}
	if saved, busy := s.uploads.LoadOrStore(key, nil); busy {
		if saved == nil {
			return errf(http.StatusServiceUnavailable, "upload still in progress")
		}
		receipt := saved.(uploadReceipt)
		if final && offset == receipt.offset {
			if _, err := io.Copy(io.Discard, body); err != nil {
				return err
			}
			if bytes.Equal(h.Sum(nil), receipt.sum) {
				writeJSON(w, 200, map[string]string{"completed": id})
				return nil
			}
		}
		return errf(http.StatusConflict, "upload already completed with different data")
	}
	defer s.uploads.CompareAndDelete(key, nil)
	var f *sftp.File
	tmp := ""
	switch {
	case offset == 0:
		if skip {
			if _, err := sc.Lstat(name); err == nil {
				writeJSON(w, 200, map[string]any{"skipped": true})
				return nil
			}
		}
		if _, err := sc.Lstat(part); err == nil {
			drop() // an earlier try of this piece
		}
		if f, tmp, err = startWrite(sc, name, id); err == nil && f == nil {
			err = errInPlace(name)
		}
	default:
		tmp = part
		if f, err = sc.OpenFile(tmp, os.O_WRONLY); err != nil && !errors.Is(err, fs.ErrPermission) { // a folder when it replaces a private file
			tmp += privatePart
			f, err = sc.OpenFile(tmp, os.O_WRONLY)
		}
	}
	if err != nil {
		return err
	}
	if _, err = f.Seek(offset, io.SeekStart); err == nil {
		_, err = f.ReadFromWithConcurrency(body, 0)
	}
	if err == nil && final {
		err = finishWrite(sc, f, tmp, name, skip, r.Context().Err())
	} else if cerr := f.Close(); err == nil {
		err = cerr // a failed piece keeps the temp file for its retry
	}
	if err != nil {
		return fmt.Errorf("upload %s: %w", path.Base(name), err)
	}
	if final {
		s.uploads.Store(key, uploadReceipt{offset, h.Sum(nil)})
		time.AfterFunc(2*time.Minute, func() { s.uploads.Delete(key) })
		writeJSON(w, 200, map[string]string{"completed": id})
	} else {
		writeJSON(w, 200, map[string]any{})
	}
	return nil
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
	Path string  `json:"path"`
	From string  `json:"from"`
	To   string  `json:"to"`
	Mode string  `json:"mode"`
	Mask *string `json:"mask"`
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

func (s *Server) fsCreateFile(w http.ResponseWriter, r *http.Request) error {
	return s.fsOp(func(sc *sftp.Client, b pathBody) error {
		p, err := requirePath(sc, b.Path)
		if err != nil {
			return err
		}
		f, err := createNew(sc, p)
		if err != nil {
			return err
		}
		return f.Close()
	})(w, r)
}

func (s *Server) fsMkdir(w http.ResponseWriter, r *http.Request) error {
	return s.fsOp(func(sc *sftp.Client, b pathBody) error {
		p, err := requirePath(sc, b.Path)
		if err != nil {
			return err
		}
		if err := notTaken(sc, p); err != nil {
			return err
		}
		return sc.Mkdir(p)
	})(w, r)
}

// notTaken refuses a name in use: SFTP would only say "Failure".
func notTaken(sc *sftp.Client, p string) error {
	if _, err := sc.Lstat(p); err == nil {
		return errf(http.StatusConflict, "%s already exists", path.Base(p))
	}
	return nil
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
		if err := notTaken(sc, to); err != nil {
			return err
		}
		return sc.Rename(from, to)
	})(w, r)
}

// fsDelete removes paths with rm -rf on the host: SFTP removes a tree an entry per round trip, slow on big ones.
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
	return streamSteps(w, r, func(ctx context.Context) (any, error) {
		progress.Step(ctx, "Deleting")
		return nil, s.remove(ctx, id, asRoot(r), sc, b.Paths)
	})
}

// remove deletes absolute paths, recursively. It isn't cancelled halfway.
func (s *Server) remove(ctx context.Context, hostID int64, root bool, sc *sftp.Client, paths []string) error {
	if slices.Contains(paths, "/") {
		return errf(400, "refusing to delete /")
	}
	ctx = context.WithoutCancel(ctx)
	first := paths[0]
	hasShell, tryShell := root, root // hasShell: for sure
	if !root {
		// Some servers (Synology) show other folders over SFTP than in a shell, where rm -f finds nothing and reports
		// success. They don't show /bin/sh.
		_, err := sc.Stat("/bin/sh")
		tryShell = err == nil
	}
	var failed error
	for tryShell && len(paths) > 0 {
		// Dropbear ends the whole connection over a command longer than 9,000 bytes. run quotes it all once more.
		cmd, size, n := "rm -rf --", 0, 0
		for ; n < len(paths); n++ {
			arg := " " + term.ShellQuote(paths[n])
			if size += len(term.ShellQuote(arg)); n > 0 && size > 8<<10 {
				break
			}
			cmd += arg
		}
		ran, err := s.run(ctx, hostID, root, cmd)
		switch {
		case ran:
			hasShell, failed, paths = true, cmp.Or(failed, err), paths[n:]
		case hasShell:
			return cmp.Or(failed, err, errors.New("the host did not run the command"))
		default:
			tryShell = false // no shell, or sshd allows no more sessions
		}
	}
	if hasShell && failed == nil {
		if _, err := sc.Lstat(first); err == nil { // the shell sees other folders after all, or it was made again
			return errf(http.StatusConflict, "%s is still there after deleting it", path.Base(first))
		}
	}
	// The slow way, such as for an SFTP-only account. Never through sudo or after rm ran: this goes by path, so whoever owns
	// the folder could put a symlink there and have files elsewhere deleted.
	for _, p := range paths {
		if _, err := sc.Lstat(p); errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err := sc.RemoveAll(p); err != nil {
			return err
		}
	}
	return failed
}

// runMark is printed before a command's output. An account without a shell prints none, whatever its exit status.
const runMark = "jumpdeck-run"

// run runs the bare command cmd on the host (as root through sudo with root) and says whether it ran at all. One that
// fails becomes an error carrying its output.
func (s *Server) run(ctx context.Context, hostID int64, root bool, cmd string) (ran bool, err error) {
	c, release, err := s.pool.Get(ctx, hostID)
	if err != nil {
		return false, upstream(err)
	}
	defer release()
	ss, err := c.NewSession()
	if _, refused := errors.AsType[*ssh.OpenChannelError](err); refused {
		time.Sleep(200 * time.Millisecond) // sshd may still count the session that just ended
		ss, err = c.NewSession()
	}
	if err != nil {
		return false, fmt.Errorf("can't open an SSH session: %w", err)
	}
	defer ss.Close()
	// A cancelled request (the user stopped a paste) stops the command too.
	defer context.AfterFunc(ctx, func() { ss.Signal(ssh.SIGTERM); ss.Close() })()
	cmd = "sh -c " + term.ShellQuote("echo "+runMark+"; exec "+cmd)
	if root {
		prefix, stdin := s.pool.Sudo(hostID)
		cmd = prefix + cmd
		ss.Stdin = strings.NewReader(stdin)
	}
	var out, stderr sshpool.Output
	ss.Stdout, ss.Stderr = &out, &stderr
	err = ss.Run(cmd)
	text, after, ran := strings.Cut(string(out), runMark+"\n")
	if ran {
		text = after // without what the shell's startup files print
	}
	if _, exited := errors.AsType[*ssh.ExitError](err); exited {
		err = errf(500, "%s", cmp.Or(strings.TrimSpace(text+string(stderr)), err.Error()))
	} else if _, lost := errors.AsType[*ssh.ExitMissingError](err); lost {
		err = cmp.Or(ctx.Err(), errors.New("the connection was lost before the command finished"))
	}
	return ran, err
}

// fsPaste copies or moves paths of host `from` into the ?path= folder. On one host that is a rename or cp -a there;
// across hosts the data streams through Jumpdeck. A copy onto a taken name gets " copy" added (Finder style); a move
// onto one fails, so nothing is overwritten. Progress streams as steps.
func (s *Server) fsPaste(w http.ResponseWriter, r *http.Request) error {
	var b struct {
		From     int64    `json:"from"`
		FromRoot bool     `json:"fromRoot"`
		Paths    []string `json:"paths"`
		Move     bool     `json:"move"`
		Retry    bool     `json:"retry"`
		Target   string   `json:"target"`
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
	root := asRoot(r)
	// One host as one user: the host does the work. Otherwise (another host, or root on one side only) it streams.
	same := b.From == to && b.FromRoot == root
	return streamSteps(w, r, func(ctx context.Context) (any, error) {
		dst, release, err := s.sftpAs(ctx, to, root)
		if err != nil {
			return nil, err
		}
		defer release()
		src := dst
		if !same {
			var release2 func()
			if src, release2, err = s.sftpAs(ctx, b.From, b.FromRoot); err != nil {
				if errors.Is(err, sshpool.ErrSudoPassword) {
					return nil, errf(403, "sudo-password:%d", b.From)
				}
				return nil, err
			}
			defer release2()
		}
		dir, err := absPath(dst, r.URL.Query().Get("path"))
		if err != nil {
			return nil, err
		}
		verb := map[bool]string{false: "Copying", true: "Moving"}[b.Move]
		for i, q := range b.Paths {
			if err := ctx.Err(); err != nil {
				return nil, err
			}
			p, err := requirePath(src, q)
			if err != nil {
				return nil, err
			}
			name := path.Base(p)
			target := path.Join(dir, name)
			if same && b.Move && target == p {
				progress.Step(ctx, "done")
				continue
			}
			if b.From == to && strings.HasPrefix(dir+"/", p+"/") {
				return nil, errf(400, "can't put %s inside itself", name)
			}
			// If the response was lost after publishing a copy, never invent another name on retry.
			retry := i == 0 && b.Retry
			if retry && !b.Move && b.Target != "" {
				if path.Base(b.Target) != b.Target || b.Target == "." || b.Target == ".." {
					return nil, errf(400, "bad copy target")
				}
				target = path.Join(dir, b.Target)
			}
			if _, err := dst.Lstat(target); err == nil {
				if retry {
					return nil, errf(409, "%s already exists. Check both folders before retrying; nothing was overwritten.", target)
				}
				if b.Move {
					return nil, errf(409, "%s already exists in %s", name, dir)
				}
				target = freeName(dst, target)
			} else if !errors.Is(err, fs.ErrNotExist) {
				return nil, err
			}
			progress.Step(ctx, "target:%s", path.Base(target))
			progress.Step(ctx, "%s %s", verb, name)
			if err := s.pasteItem(ctx, src, dst, to, root, p, target, same, b.Move); err != nil {
				return nil, err
			}
			progress.Step(ctx, "done")
		}
		return nil, nil
	})
}

func (s *Server) pasteItem(ctx context.Context, src, dst *sftp.Client, to int64, root bool, p, target string, same, move bool) error {
	if same && move {
		// SFTP can't rename across filesystems and only says "failure": copy, then delete.
		err := dst.Rename(p, target)
		if err == nil || errors.Is(err, fs.ErrPermission) || errors.Is(err, fs.ErrNotExist) {
			return err
		}
	}

	// Stage the whole item, not just individual files. A cancelled tree can then be retried
	// without merging into an incomplete destination or deleting anything at the source.
	tmp := path.Join(path.Dir(target), ".jd-copy-"+rand.Text())
	defer func() {
		if tmp != "" {
			if err := s.remove(ctx, to, root, dst, []string{tmp}); err != nil {
				slog.Warn("cleaning up partial copy", "path", tmp, "err", err)
			}
		}
	}()
	publish := func(staged string) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := dst.Rename(staged, target); err != nil {
			return err
		}
		if staged == tmp || dst.RemoveDirectory(tmp) == nil {
			tmp = ""
		}
		return nil
	}
	if same {
		_, cerr := s.run(ctx, to, root, "cp -a -- "+term.ShellQuote(p)+" "+term.ShellQuote(tmp))
		if _, serr := dst.Lstat(tmp); serr == nil {
			if cerr != nil {
				return cerr
			}
			if err := publish(tmp); err != nil || !move {
				return err
			}
			if err := s.remove(ctx, to, root, src, []string{p}); err != nil {
				return fmt.Errorf("copied, but removing the original failed: %w", err)
			}
			return nil
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		// No shell on the host: the slow way.
		if err := copyTree(ctx, src, dst, p, tmp, move, publish); err != nil {
			return cmp.Or(cerr, err)
		}
		return nil
	}
	return copyTree(ctx, src, dst, p, tmp, move, publish)
}

// ctxReader stops a long copy once ctx is done.
type ctxReader struct {
	ctx context.Context
	r   io.Reader
}

func (c ctxReader) Read(p []byte) (int, error) {
	if err := c.ctx.Err(); err != nil {
		return 0, err
	}
	return c.r.Read(p)
}

type copyReader struct {
	ctxReader
	name string
	size int64
	sent int64
	last time.Time
}

func (r *copyReader) Read(p []byte) (int, error) {
	n, err := r.ctxReader.Read(p)
	r.sent += int64(n)
	if n > 0 && time.Since(r.last) > 250*time.Millisecond {
		progress.Step(r.ctx, "bytes %d %d %s", r.sent, r.size, r.name)
		r.last = time.Now()
	}
	return n, err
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

// createNew opens a new file, never an existing one or what a symlink points to.
func createNew(sc *sftp.Client, name string) (*sftp.File, error) {
	f, err := sc.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL)
	if err != nil {
		return nil, cmp.Or(notTaken(sc, name), err)
	}
	return f, nil
}

// copyTree copies between SFTP clients. A move removes only copied entries, after the whole copy succeeds.
func copyTree(ctx context.Context, src, dst *sftp.Client, from, to string, move bool, publish func(staged string) error) error {
	type original struct {
		path string
		info fs.FileInfo
		link string
	}
	var copied []original
	type folder struct {
		path  string
		mode  fs.FileMode
		mtime time.Time
	}
	var dirs []folder // modes and dates go on last: a read-only folder can still be filled, and filling changes the date
	var reader copyReader
	staged := to // what publish puts in place
	w := src.Walk(from)
	for w.Step() {
		if err := cmp.Or(w.Err(), ctx.Err()); err != nil {
			return err
		}
		// A hostile source can name an entry "x/..": past a copied symlink, that would lead out of the destination.
		if w.Path() != from && !strings.HasPrefix(w.Path(), from+"/") {
			return errf(400, "%s is outside the copied folder", w.Path())
		}
		fi := w.Stat()
		rel := strings.TrimPrefix(w.Path(), from)
		t := to + rel
		mode := fi.Mode() & (fs.ModePerm | fs.ModeSetuid | fs.ModeSetgid | fs.ModeSticky)
		var link string
		switch {
		case fi.IsDir():
			var err error
			if rel == "" { // nobody else gets in until the copy has its real modes
				err = privateDir(dst, t)
			} else {
				err = dst.Mkdir(t)
			}
			if err != nil {
				return err
			}
			dirs = append(dirs, folder{t, mode, fi.ModTime()})
		case fi.Mode()&fs.ModeSymlink != 0:
			var err error
			link, err = src.ReadLink(w.Path())
			if err == nil {
				err = dst.Symlink(link, t)
			}
			if err != nil {
				return err
			}
		case fi.Mode().IsRegular():
			if rel == "" && mode&0o004 == 0 { // a private file alone: in a private folder, as in startWrite
				if err := privateDir(dst, to); err != nil {
					return err
				}
				staged = to + privatePart
				t = staged
			}
			f, err := src.Open(w.Path())
			if err != nil {
				return err
			}
			// Exclusive: a hostile source can list a name twice, first as a symlink.
			out, err := createNew(dst, t)
			if err != nil {
				f.Close()
				return err
			}
			// 1 MiB reads: pkg/sftp spreads them over concurrent requests (see bigReads)
			reader.ctxReader = ctxReader{ctx, bufio.NewReaderSize(f, 1<<20)}
			reader.name, reader.size, reader.sent = path.Base(from)+rel, fi.Size(), 0
			_, err = out.ReadFromWithConcurrency(&reader, 0)
			if err == nil {
				// By handle: the path may lead elsewhere by now. No setuid: the owner changes.
				err = out.Chmod(mode & fs.ModePerm)
			}
			err = cmp.Or(err, out.Close())
			f.Close()
			if err == nil {
				err = dst.Chtimes(t, fi.ModTime(), fi.ModTime())
			}
			if err != nil {
				return err
			}
		default:
			if move {
				return errf(409, "can't move %s: unsupported file type; originals kept", w.Path())
			}
		}
		if move {
			copied = append(copied, original{w.Path(), fi, link})
		}
	}
	for i := len(dirs) - 1; i >= 0; i-- {
		d := dirs[i]
		// SFTP does this by path. With "/." a symlink put there meanwhile can't lead to a file, such as /etc/shadow.
		// Dates without it: the new mode may not let us into the folder.
		if err := cmp.Or(dst.Chmod(d.path+"/.", d.mode), dst.Chtimes(d.path, d.mtime, d.mtime)); err != nil {
			return err
		}
	}
	if err := publish(staged); err != nil {
		return err
	}
	// Children first. Never remove recursively: another process may have added files during the copy.
	for i := len(copied) - 1; i >= 0; i-- {
		if err := ctx.Err(); err != nil {
			return err
		}
		o := copied[i]
		fi, err := src.Lstat(o.path)
		if err == nil && (fi.Mode() != o.info.Mode() || (!fi.IsDir() && (fi.Size() != o.info.Size() || !fi.ModTime().Equal(o.info.ModTime())))) {
			return errf(409, "copied, but %s changed; original kept", o.path)
		}
		if err == nil && o.link != "" {
			var link string
			link, err = src.ReadLink(o.path)
			if err == nil && link != o.link {
				return errf(409, "copied, but %s changed; original kept", o.path)
			}
		}
		if err == nil {
			if fi.IsDir() {
				err = src.RemoveDirectory(o.path)
			} else {
				err = src.Remove(o.path)
			}
		}
		if err != nil {
			return fmt.Errorf("copied, but removing the original %s failed: %w", o.path, err)
		}
	}
	return nil
}

func (s *Server) fsChmod(w http.ResponseWriter, r *http.Request) error {
	return s.fsOp(func(sc *sftp.Client, b pathBody) error {
		p, err := requirePath(sc, b.Path)
		if err != nil {
			return err
		}
		m, err := strconv.ParseUint(b.Mode, 8, 12)
		if err != nil {
			return errf(400, "mode must be octal, e.g. 755")
		}
		mask := uint64(0o7777)
		if b.Mask != nil {
			mask, err = strconv.ParseUint(*b.Mask, 8, 12)
			if err != nil {
				return errf(400, "mask must be octal, e.g. 200")
			}
		}
		fi, err := sc.Lstat(p)
		if err != nil {
			return err
		}
		if fi.Mode()&fs.ModeSymlink != 0 {
			return errf(400, "cannot change permissions on a symbolic link")
		}
		current := uint64(unixMode(fi.Mode()))
		next := current&^mask | m&mask
		if next == current {
			return nil
		}
		return sc.Chmod(p, os.FileMode(next))
	})(w, r)
}
