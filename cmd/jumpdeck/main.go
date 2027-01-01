// Command jumpdeck is a self-hosted web workspace for your SSH servers. Without arguments it serves; see command.
package main

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/mahdiyari/jumpdeck/internal/metrics"
	"github.com/mahdiyari/jumpdeck/internal/sshpool"
	"github.com/mahdiyari/jumpdeck/internal/store"
	"github.com/mahdiyari/jumpdeck/internal/term"
	"github.com/mahdiyari/jumpdeck/internal/tunnel"
	"github.com/mahdiyari/jumpdeck/internal/update"
	"github.com/mahdiyari/jumpdeck/internal/vault"
	"github.com/mahdiyari/jumpdeck/internal/web"
	spa "github.com/mahdiyari/jumpdeck/web"
)

func env(k, def string) string {
	if v := os.Getenv(k); v != "" {
		return v
	}
	return def
}

func dataDir() string { return env("JUMPDECK_DATA", "./data") }

func main() {
	if err := run(); err != nil {
		slog.Error("fatal", "err", err)
		update.Failed(dataDir())
		os.Exit(1)
	}
}

func run() error {
	addr := env("JUMPDECK_ADDR", "127.0.0.1:8080")
	cfg := web.Config{
		DataDir: dataDir(),
		KeyFile: os.Getenv("JUMPDECK_KEY_FILE"),
		Restart: make(chan struct{}),
	}
	if c := os.Getenv("JUMPDECK_TRUSTED_PROXY"); c != "" {
		_, n, err := net.ParseCIDR(c)
		if err != nil {
			return err
		}
		cfg.TrustedProxy = n
	}
	dist, err := fs.Sub(spa.Dist, "dist")
	if err != nil {
		return err
	}
	cfg.SPA = dist

	if err := update.Start(cfg.DataDir); err != nil {
		return err
	}
	if len(os.Args) > 1 { // after Start: only the newest version knows the database
		if err := command(strings.Join(os.Args[1:], " "), cfg.DataDir); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		return nil
	}
	if err := update.GoBack(cfg.DataDir); err != nil {
		return err
	}
	st, err := store.Open(cfg.DataDir)
	if err != nil {
		return err
	}
	defer st.Close()

	v := &vault.Vault{}
	pool := sshpool.New(st, v)
	terms, err := term.NewManager(pool, st)
	if err != nil {
		return err
	}
	tunnels := tunnel.New(pool, st)
	met := metrics.New(pool, st, v)
	srv := web.New(cfg, st, v, pool, terms, tunnels, met)

	if cfg.KeyFile != "" {
		unlockFromKeyFile(st, srv, cfg.KeyFile)
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	go met.Run(ctx)

	hs := &http.Server{Handler: srv.Handler(), ReadHeaderTimeout: 10 * time.Second, IdleTimeout: 5 * time.Minute, MaxHeaderBytes: 64 << 10}
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		return err
	}
	update.Started(cfg.DataDir)
	errc := make(chan error, 1)
	go func() { errc <- hs.Serve(ln) }()
	slog.Info("jumpdeck listening", "addr", addr, "version", update.Version)
	var restart bool
	select {
	case err := <-errc:
		return err
	case <-ctx.Done():
	case <-cfg.Restart:
		restart = true
		stop()
	}
	sctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := hs.Shutdown(sctx); err != nil && !errors.Is(err, context.DeadlineExceeded) {
		return err
	}
	if restart {
		// A restore replaces every host and the vault. No old worker, SSH connection or login may survive.
		// Exec skips the deferred Close, and an update copies the database file before its first start.
		st.Close()
		return update.Restart()
	}
	return nil
}

// command runs beside a serving Jumpdeck, so it must not replace the database.
func command(name, dataDir string) error {
	keepData := name == "rollback"
	rollback := keepData || name == "rollback old-data"
	if !rollback && name != "disable-two-factor" && name != "unban" {
		return fmt.Errorf("unknown command %q; there are unban, disable-two-factor, rollback and rollback old-data", name)
	}
	if _, err := os.Stat(filepath.Join(dataDir, "jumpdeck.db")); err != nil {
		return fmt.Errorf("no Jumpdeck data here, set JUMPDECK_DATA to its folder (%w)", err)
	}
	if rollback {
		version, copied, err := update.AskBack(dataDir, keepData)
		if err != nil {
			return err
		}
		if version == "" {
			version = "the installed version"
		}
		data := "your current data"
		if !keepData {
			data = "the data from " + copied.Format("2006-01-02 15:04 MST")
		}
		fmt.Printf("The next start goes back to %s, with %s. Restart Jumpdeck now.\n", version, data)
		return nil
	}
	st, err := store.Open(dataDir)
	if err != nil {
		return err
	}
	defer st.Close()
	if name == "unban" {
		if err := st.Unban(""); err != nil {
			return err
		}
		fmt.Println("All bans are lifted. If your two-factor code is still refused, restart Jumpdeck.")
		return nil
	}
	if err := st.SetTOTP(nil); errors.Is(err, store.ErrNotFound) {
		return errors.New("Jumpdeck has no password yet")
	} else if err != nil {
		return err
	}
	fmt.Println("Two-factor login is off. Reload the login page and log in with your password.")
	return nil
}

func unlockFromKeyFile(st *store.Store, srv *web.Server, path string) {
	dek, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		slog.Info("key file will be written at next login", "path", path)
		return
	}
	u, uerr := st.User()
	if err != nil || uerr != nil || !vault.Check(dek, u.DEKCheck) {
		slog.Warn("key file present but does not unlock the vault", "path", path)
		return
	}
	srv.Unlock(dek)
	slog.Info("vault unlocked from key file")
}
