// Package update installs newer signed releases of Jumpdeck, and goes back when one doesn't start.
//
// The installed binary (in the Docker image, or /usr/local/bin) can't overwrite itself, so updates live in the data
// directory and the installed binary starts them:
//
//	update/next      downloaded; on its first start it also holds a copy of the database
//	update/current   the update in use
//	update/previous  what current replaced: the database from before it, and the update in use then, if any
//	update/back      exists when the next start should return to previous, with the database in it
//	update/keep      the same with the current data: once that is converted into previous, this becomes back
//	update/kept      the conversion while it runs
//	update/failed    release.json of an update that didn't start
//	update/off       exists when looking for updates is turned off
//
// next, current and previous hold the binary and the signed release.json with its version and hash, checked before
// every start. The installed binary may be older than the update it starts: keep what it does with next and current.
package update

import (
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/mahdiyari/jumpdeck/internal/progress"
	"github.com/mahdiyari/jumpdeck/internal/store"
)

// Strings, so a build can set them with -ldflags -X.
var (
	Version   = "dev"
	publicKey = "EkDrbJr5Xcwn9WdhkZYTNY2tFAf+rGbF+Cwon77W/yI=" // written by dev/release.sh key
	source    = "https://github.com/mahdiyari/jumpdeck/releases/latest/download/"
)

const (
	baseEnv  = "JUMPDECK_BASE" // set for an update: the installed binary that started it
	manifest = "release.json"
	sigFile  = "release.json.sig"
	binary   = "jumpdeck"
	tried    = "tried" // in next: its first start began and hasn't succeeded yet
	database = "jumpdeck.db"

	maxManifest = 1 << 20
	maxBinary   = 256 << 20
)

type Release struct {
	Version string            `json:"version"`
	Notes   string            `json:"notes"`
	Files   map[string]string `json:"files,omitempty"` // SHA-256 by file name
}

// supported: builds from source have no version to compare, and none to go back to.
func supported() bool { return Version != "dev" && publicKey != "" }

func newer(a, b string) bool {
	var x, y [3]int
	if _, err := fmt.Sscanf(a, "%d.%d.%d", &x[0], &x[1], &x[2]); err != nil {
		return false
	}
	if _, err := fmt.Sscanf(b, "%d.%d.%d", &y[0], &y[1], &y[2]); err != nil {
		return false
	}
	return slices.Compare(x[:], y[:]) > 0
}

func parse(data, sig []byte) (Release, error) {
	var r Release
	key, err := base64.StdEncoding.DecodeString(publicKey)
	if err != nil || len(key) != ed25519.PublicKeySize {
		return r, errors.New("this build has no valid release key")
	}
	if !ed25519.Verify(key, data, sig) {
		return r, errors.New("the release is not signed by Jumpdeck's developer")
	}
	return r, json.Unmarshal(data, &r)
}

// load checks the downloaded release in dir.
func load(dir string) (Release, error) {
	data, err := os.ReadFile(filepath.Join(dir, manifest))
	if err != nil {
		return Release{}, err
	}
	sig, err := os.ReadFile(filepath.Join(dir, sigFile))
	if err != nil {
		return Release{}, err
	}
	r, err := parse(data, sig)
	if err != nil {
		return r, err
	}
	f, err := os.Open(filepath.Join(dir, binary))
	if err != nil {
		return r, err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return r, err
	}
	if hex.EncodeToString(h.Sum(nil)) != r.Files[asset()] {
		return r, errors.New("the downloaded release is damaged")
	}
	return r, nil
}

func asset() string { return "jumpdeck-" + runtime.GOOS + "-" + runtime.GOARCH }

func exists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

// --- starting ---

// isUpdate: this process was started by the installed binary.
func isUpdate() bool {
	exe, err := os.Executable()
	base := os.Getenv(baseEnv)
	return err == nil && base != "" && base != exe
}

// Start runs the newest update instead of this process, if there is one. It returns when this version should serve.
// Call it before opening the database.
func Start(dataDir string) error {
	if !supported() || isUpdate() {
		return nil
	}
	dir := filepath.Join(dataDir, "update")
	next, current := filepath.Join(dir, "next"), filepath.Join(dir, "current")
	if exists(filepath.Join(next, tried)) {
		slog.Error("the update did not start; going back")
		if err := undo(dataDir); err != nil {
			return fmt.Errorf("undo the update: %w", err)
		}
	}
	version, updated := Version, false
	if r, err := load(current); err == nil && newer(r.Version, Version) {
		version, updated = r.Version, true
	} else if err == nil {
		// The installed binary caught up.
		for _, name := range []string{"current", "previous", "back", "keep"} {
			os.RemoveAll(filepath.Join(dir, name))
		}
	} else if !errors.Is(err, fs.ErrNotExist) {
		slog.Error("cannot use the installed update", "err", err)
	}
	if r, err := load(next); err == nil && newer(r.Version, version) {
		if err := prepare(dataDir); err != nil {
			slog.Error("cannot start the update", "version", r.Version, "err", err)
			discard(dir)
		} else {
			slog.Info("starting update", "version", r.Version)
			slog.Error("cannot start the update", "version", r.Version, "err", run(next))
			if err := undo(dataDir); err != nil {
				return fmt.Errorf("undo the update: %w", err)
			}
		}
	} else {
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			slog.Error("cannot use the downloaded update", "err", err)
		}
		os.RemoveAll(next)
	}
	if updated {
		return run(current)
	}
	return nil
}

// run replaces this process, and returns only on failure.
func run(dir string) error {
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	os.Setenv(baseEnv, exe)
	return syscall.Exec(filepath.Join(dir, binary), os.Args, os.Environ())
}

// Started keeps the update this process is: it opened the database and listens. What it replaced stays in previous.
func Started(dataDir string) {
	dir := filepath.Join(dataDir, "update")
	next, current, previous := filepath.Join(dir, "next"), filepath.Join(dir, "current"), filepath.Join(dir, "previous")
	if !isUpdate() || !exists(filepath.Join(next, tried)) {
		return
	}
	os.RemoveAll(previous)
	os.RemoveAll(filepath.Join(dir, "failed"))
	// A crash from here on only repeats the first start.
	os.Remove(filepath.Join(next, tried))
	err := os.Rename(current, previous)
	if errors.Is(err, fs.ErrNotExist) { // the installed binary ran before
		err = os.Mkdir(previous, 0o700)
	}
	for _, name := range []string{database, database + "-wal"} {
		if e := os.Rename(filepath.Join(next, name), filepath.Join(previous, name)); !errors.Is(e, fs.ErrNotExist) {
			err = errors.Join(err, e)
		}
	}
	if err = errors.Join(err, os.Rename(next, current)); err != nil {
		slog.Error("keep the update", "err", err)
	}
}

// AskBack makes the next start return to what the update in use replaced, with the current data or with the database
// from before the update. It returns that version, empty for the installed binary, and when its database was copied.
func AskBack(dataDir string, keepData bool) (version string, copied time.Time, err error) {
	dir := filepath.Join(dataDir, "update")
	st, err := os.Stat(filepath.Join(dir, "previous", database))
	if !isUpdate() || errors.Is(err, fs.ErrNotExist) {
		return "", copied, errors.New("there is no earlier version to go back to")
	} else if err != nil {
		return "", copied, err
	}
	r, err := load(filepath.Join(dir, "previous"))
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return "", copied, fmt.Errorf("cannot use the earlier version: %w", err)
	}
	ask, other := "back", "keep"
	if keepData {
		ask, other = other, ask
		// Only a trial, while there is someone to tell: the data can still change until the restart.
		err := convert(dataDir)
		os.RemoveAll(filepath.Join(dir, "kept"))
		if err != nil {
			return "", copied, fmt.Errorf("could not convert your current data for the earlier version (%w); nothing was changed, and you can still go back with the data from before the update", err)
		}
	}
	if err := os.RemoveAll(filepath.Join(dir, other)); err != nil {
		return "", copied, err
	}
	return r.Version, st.ModTime(), os.WriteFile(filepath.Join(dir, ask), nil, 0o600)
}

// convert writes the current database to kept, in the layout of the one in previous.
func convert(dataDir string) error {
	dir := filepath.Join(dataDir, "update")
	kept := filepath.Join(dir, "kept")
	if err := os.RemoveAll(kept); err != nil {
		return err
	}
	if err := os.Mkdir(kept, 0o700); err != nil {
		return err
	}
	return store.Downgrade(filepath.Join(dataDir, database), filepath.Join(dir, "previous", database), filepath.Join(kept, database))
}

// keepData replaces the database in previous with the current data. Interrupted at any point, it can run again.
func keepData(dataDir string) error {
	dir := filepath.Join(dataDir, "update")
	previous := filepath.Join(dir, "previous", database)
	if err := convert(dataDir); err != nil {
		return err
	}
	if err := os.Remove(previous + "-wal"); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	if err := os.Rename(filepath.Join(dir, "kept", database), previous); err != nil {
		return err
	}
	return os.Rename(filepath.Join(dir, "keep"), filepath.Join(dir, "back"))
}

// GoBack does what AskBack asked for. Call it before opening the database. It returns nil when there is nothing to do.
func GoBack(dataDir string) error {
	dir := filepath.Join(dataDir, "update")
	back, current, previous := filepath.Join(dir, "back"), filepath.Join(dir, "current"), filepath.Join(dir, "previous")
	if !isUpdate() {
		return nil
	}
	if keep := filepath.Join(dir, "keep"); exists(keep) {
		err := keepData(dataDir)
		os.RemoveAll(filepath.Join(dir, "kept"))
		if err != nil {
			slog.Error("cannot go back with the current data; staying on this version", "err", err)
			return os.Remove(keep)
		}
	}
	if !exists(back) {
		return nil
	}
	slog.Info("going back to the version before this update")
	if err := restore(previous, dataDir); err != nil {
		return err
	}
	if err := os.Remove(back); err != nil {
		return err
	}
	if err := os.RemoveAll(current); err != nil {
		return err
	}
	// Without a binary in it, the installed one runs.
	if err := os.Rename(previous, current); err != nil {
		return err
	}
	return Restart()
}

// Failed hands back to the installed binary when an update can't start for the first time.
func Failed(dataDir string) {
	if isUpdate() && exists(filepath.Join(dataDir, "update", "next", tried)) {
		slog.Error("restart", "err", Restart())
	}
}

// Restart replaces this process with a fresh start of the installed binary. It returns only on failure.
func Restart() error {
	exe := os.Getenv(baseEnv)
	if exe == "" {
		var err error
		if exe, err = os.Executable(); err != nil {
			return err
		}
	}
	return syscall.Exec(exe, os.Args, os.Environ())
}

// prepare copies the database (nothing has it open), as a new version may upgrade it beyond what the old one can read.
func prepare(dataDir string) error {
	next := filepath.Join(dataDir, "update", "next")
	for _, name := range []string{database, database + "-wal"} {
		to := filepath.Join(next, name)
		if err := os.Remove(to); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
		from, err := os.Open(filepath.Join(dataDir, name))
		if errors.Is(err, fs.ErrNotExist) && name != database {
			continue
		} else if err != nil {
			return err
		}
		err = write(to, from, 0o600)
		from.Close()
		if err != nil {
			return err
		}
	}
	return write(filepath.Join(next, tried), http.NoBody, 0o600)
}

func undo(dataDir string) error {
	if err := restore(filepath.Join(dataDir, "update", "next"), dataDir); err != nil {
		return err
	}
	return discard(filepath.Join(dataDir, "update"))
}

// restore puts the database copied to dir back. Interrupted at any point, it can run again.
func restore(dir, dataDir string) error {
	db := filepath.Join(dataDir, database)
	if exists(filepath.Join(dir, database)) {
		for _, name := range []string{db + "-wal", db + "-shm"} {
			if err := os.Remove(name); err != nil && !errors.Is(err, fs.ErrNotExist) {
				return err
			}
		}
		if err := os.Rename(filepath.Join(dir, database), db); err != nil {
			return err
		}
	}
	if err := os.Rename(filepath.Join(dir, database+"-wal"), db+"-wal"); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	return nil
}

// discard remembers only which version failed.
func discard(dir string) error {
	failed := filepath.Join(dir, "failed")
	os.RemoveAll(failed)
	if err := os.Rename(filepath.Join(dir, "next"), failed); err != nil {
		return err
	}
	for _, name := range []string{binary, tried, database, database + "-wal"} {
		os.Remove(filepath.Join(failed, name))
	}
	return nil
}

func write(path string, r io.Reader, mode os.FileMode) error {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, mode)
	if err != nil {
		return err
	}
	_, err = io.Copy(f, r)
	if err == nil {
		err = f.Sync()
	}
	return errors.Join(err, f.Close())
}

// --- looking for and installing releases ---

type Updater struct {
	dir string

	mu          sync.Mutex
	latest      *Release
	again       time.Time // when to look next
	checkFailed bool
}

func New(dataDir string) *Updater { return &Updater{dir: filepath.Join(dataDir, "update")} }

type Status struct {
	Version   string   `json:"version"`
	Supported bool     `json:"supported"`
	Off       bool     `json:"off"`
	Latest    *Release `json:"latest"`   // only when newer
	Failed    string   `json:"failed"`   // the version that didn't start
	Previous  *Earlier `json:"previous"` // what AskBack returns to

	CheckFailed bool `json:"checkFailed"` // the last look for a release
}

type Earlier struct {
	Version string    `json:"version"` // empty for the installed binary
	Copied  time.Time `json:"copied"`  // when its database was copied
}

// claimed is the version of the release in dir, not checked, or empty.
func claimed(dir string) string {
	var r Release
	if data, err := os.ReadFile(filepath.Join(dir, manifest)); err != nil || json.Unmarshal(data, &r) != nil {
		return ""
	}
	return r.Version
}

// Status looks for a new release at most once a day, or right away when asked to.
func (u *Updater) Status(ctx context.Context, now bool) (Status, error) {
	s := Status{Version: Version, Supported: supported(), Off: exists(filepath.Join(u.dir, "off"))}
	if !s.Supported {
		return s, nil
	}
	u.mu.Lock()
	defer u.mu.Unlock()
	if now || !s.Off && time.Now().After(u.again) {
		ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second) // a closed page isn't a failed look
		defer cancel()
		r, _, _, err := latest(ctx)
		u.checkFailed = err != nil
		if err != nil {
			u.again = time.Now().Add(time.Hour)
			if now {
				return s, err
			}
			slog.Warn("look for updates", "err", err)
		} else {
			u.latest, u.again = r, time.Now().Add(24*time.Hour)
		}
	}
	if u.latest != nil && newer(u.latest.Version, Version) {
		// The notes go back to the first release (dev/release.sh); show only what is newer than this version.
		notes, _, _ := strings.Cut(u.latest.Notes, "\n"+Version+"\n")
		s.Latest = &Release{Version: u.latest.Version, Notes: notes}
	}
	s.CheckFailed = u.checkFailed
	s.Failed = claimed(filepath.Join(u.dir, "failed"))
	previous := filepath.Join(u.dir, "previous")
	if st, err := os.Stat(filepath.Join(previous, database)); err == nil && isUpdate() {
		s.Previous = &Earlier{claimed(previous), st.ModTime()}
	}
	return s, nil
}

func (u *Updater) SetOff(off bool) error {
	path := filepath.Join(u.dir, "off")
	if !off {
		if err := os.Remove(path); !errors.Is(err, fs.ErrNotExist) {
			return err
		}
		return nil
	}
	if err := os.MkdirAll(u.dir, 0o700); err != nil {
		return err
	}
	return os.WriteFile(path, nil, 0o600)
}

// Install downloads and checks the latest release. It takes over at the next Restart.
func (u *Updater) Install(ctx context.Context) error {
	if !supported() {
		return errors.New("this build can't update itself")
	}
	progress.Step(ctx, "Looking for the latest release")
	r, data, sig, err := latest(ctx)
	if err != nil {
		return err
	}
	if r == nil || !newer(r.Version, Version) {
		return errors.New("already up to date")
	}
	if r.Files[asset()] == "" {
		return fmt.Errorf("Jumpdeck %s has no build for this machine (%s/%s)", r.Version, runtime.GOOS, runtime.GOARCH)
	}
	progress.Step(ctx, "Downloading Jumpdeck %s", r.Version)
	tmp := filepath.Join(u.dir, "download")
	if err := os.RemoveAll(tmp); err != nil {
		return err
	}
	if err := os.MkdirAll(tmp, 0o700); err != nil {
		return err
	}
	defer os.RemoveAll(tmp)
	body, err := get(ctx, asset())
	if err != nil {
		return err
	}
	defer body.Close()
	if err := write(filepath.Join(tmp, binary), io.LimitReader(body, maxBinary), 0o700); err != nil {
		return fmt.Errorf("download: %w", err)
	}
	if err := os.WriteFile(filepath.Join(tmp, manifest), data, 0o600); err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(tmp, sigFile), sig, 0o600); err != nil {
		return err
	}
	progress.Step(ctx, "Checking the download")
	if _, err := load(tmp); err != nil {
		return err
	}
	for _, name := range []string{"next", "back", "keep"} { // updating again overrides an earlier wish to go back
		if err := os.RemoveAll(filepath.Join(u.dir, name)); err != nil {
			return err
		}
	}
	return os.Rename(tmp, filepath.Join(u.dir, "next"))
}

// latest is nil while nothing is released.
func latest(ctx context.Context) (r *Release, data, sig []byte, err error) {
	if data, err = small(ctx, manifest); errors.Is(err, fs.ErrNotExist) {
		return nil, nil, nil, nil
	} else if err != nil {
		return nil, nil, nil, err
	}
	if sig, err = small(ctx, sigFile); err != nil {
		return nil, nil, nil, err
	}
	rel, err := parse(data, sig)
	return &rel, data, sig, err
}

func small(ctx context.Context, name string) ([]byte, error) {
	body, err := get(ctx, name)
	if err != nil {
		return nil, err
	}
	defer body.Close()
	return io.ReadAll(io.LimitReader(body, maxManifest))
}

func get(ctx context.Context, name string) (io.ReadCloser, error) {
	req, err := http.NewRequestWithContext(ctx, "GET", source+name, nil)
	if err != nil {
		return nil, err
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("cannot reach GitHub: %w", err)
	}
	if res.StatusCode == http.StatusOK {
		return res.Body, nil
	}
	res.Body.Close()
	if res.StatusCode == http.StatusNotFound {
		return nil, fmt.Errorf("%s: %w", name, fs.ErrNotExist)
	}
	return nil, fmt.Errorf("download %s: HTTP %d", name, res.StatusCode)
}
