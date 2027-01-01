// Package web is the HTTP API, auth and the embedded SPA.
package web

import (
	"compress/gzip"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"path"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/mahdiyari/jumpdeck/internal/metrics"
	"github.com/mahdiyari/jumpdeck/internal/progress"
	"github.com/mahdiyari/jumpdeck/internal/sshpool"
	"github.com/mahdiyari/jumpdeck/internal/store"
	"github.com/mahdiyari/jumpdeck/internal/term"
	"github.com/mahdiyari/jumpdeck/internal/tunnel"
	"github.com/mahdiyari/jumpdeck/internal/update"
	"github.com/mahdiyari/jumpdeck/internal/vault"
)

type Config struct {
	DataDir      string
	Restart      chan struct{}
	KeyFile      string
	TrustedProxy *net.IPNet
	SPA          fs.FS
}

type Server struct {
	cfg     Config
	st      *store.Store
	v       *vault.Vault
	pool    *sshpool.Pool
	terms   *term.Manager
	tunnels *tunnel.Supervisor
	metrics *metrics.Poller
	updates *update.Updater

	mu          sync.Mutex
	setupCode   string // needed to choose the first password; only the log shows it
	sessions    map[string]*authSession
	loginMu     sync.Mutex // don't issue sessions with old credentials after revocation
	fails       map[string][]time.Time
	known       map[string]bool // failKeys that logged in since the start
	totpPending []byte
	totpLast    int64
	ids         map[int64]*idNames // per host, see names
	edits       sync.Map           // host and path currently being saved
	downloads   sync.Map           // live browser downloads, keyed by one-use ticket
	uploads     sync.Map           // in-flight chunks and recent upload receipts
	backupMu    sync.Mutex         // only one snapshot, restore or update at a time

	hostMu   sync.Mutex // host changes and temporary host reservations
	starting map[int64]*sessionStarts
}

func New(cfg Config, st *store.Store, v *vault.Vault, pool *sshpool.Pool, terms *term.Manager,
	tunnels *tunnel.Supervisor, met *metrics.Poller) *Server {
	s := &Server{cfg: cfg, st: st, v: v, pool: pool, terms: terms, tunnels: tunnels, metrics: met, updates: update.New(cfg.DataDir),
		sessions: map[string]*authSession{}, fails: map[string][]time.Time{}, known: map[string]bool{signedIn: true}, ids: map[int64]*idNames{}, starting: map[int64]*sessionStarts{}}
	if _, err := st.User(); err != nil {
		s.setupCode = rand.Text()[:12]
		slog.Info("first run: open Jumpdeck in a browser and enter this setup code", "code", s.setupCode)
	}
	return s
}

func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	open := func(p string, fn handlerFunc) { mux.Handle(p, s.h(fn)) }
	authed := func(p string, fn handlerFunc) {
		open(p, func(w http.ResponseWriter, r *http.Request) error {
			if s.requireAuth(w, r) == nil {
				return nil
			}
			return fn(w, r)
		})
	}

	open("GET /api/auth/state", s.authState)
	open("POST /api/auth/setup", s.setup)
	open("POST /api/auth/login", s.login)
	open("POST /api/auth/logout", s.logout)
	authed("POST /api/auth/password", s.changePassword)
	authed("GET /api/auth/logins", s.listLogins)
	authed("DELETE /api/auth/logins", s.deleteOtherLogins)
	authed("DELETE /api/auth/logins/{id}", s.deleteLogin)
	authed("POST /api/auth/totp/setup", s.totpSetup)
	authed("POST /api/auth/totp/enable", s.totpEnable)
	authed("POST /api/auth/totp/disable", s.totpDisable)
	authed("POST /api/backup", s.backup)
	authed("POST /api/restore", s.restore)
	authed("GET /api/update", s.updateStatus)
	authed("PUT /api/update", s.updateSettings)
	authed("POST /api/update", s.installUpdate)
	authed("POST /api/update/back", s.goBack)

	authed("GET /api/credentials", s.listCredentials)
	authed("POST /api/credentials", s.saveCredential)
	authed("PUT /api/credentials/{id}", s.saveCredential)
	authed("DELETE /api/credentials/{id}", s.deleteCredential)

	authed("GET /api/hosts", s.listHosts)
	authed("POST /api/hosts", s.saveHost)
	authed("POST /api/hosts/test", s.testHost)
	authed("PUT /api/hosts/{id}/favorite", s.favoriteHost)
	authed("PUT /api/hosts/{id}", s.saveHost)
	authed("DELETE /api/hosts/{id}", s.deleteHost)
	authed("POST /api/hosts/{id}/connect", s.connectHost)
	authed("GET /api/hosts/{id}/metrics", s.hostMetrics)
	authed("GET /api/hosts/{id}/metrics/history", s.hostHistory)
	authed("GET /api/hosts/{id}/processes", s.hostProcesses)
	authed("POST /api/hosts/{id}/processes/{pid}/signal", s.signalProcess)

	// rootfs: the same as root, through sudo (asRoot).
	for _, kind := range []string{"/fs", "/rootfs"} {
		p := "/api/hosts/{id}" + kind
		authed("GET "+p, s.fsList)
		authed("POST "+p+"/download", s.fsWatchDownload)
		authed("GET "+p+"/download", s.fsDownload)
		authed("POST "+p+"/upload", s.fsUpload)
		authed("POST "+p+"/chunk", s.fsUploadChunk)
		authed("DELETE "+p+"/chunk", s.fsUploadChunk)
		authed("POST "+p+"/mkdir", s.fsMkdir)
		authed("POST "+p+"/rename", s.fsRename)
		authed("POST "+p+"/delete", s.fsDelete)
		authed("POST "+p+"/chmod", s.fsChmod)
		authed("POST "+p+"/paste", s.fsPaste)
		authed("GET "+p+"/file", s.fsReadFile)
		authed("POST "+p+"/file", s.fsCreateFile)
		authed("PUT "+p+"/file", s.fsWriteFile)
	}
	authed("POST /api/hosts/{id}/sudo", s.sudoLogin)

	authed("GET /api/known_hosts", s.listKnownHosts)
	authed("POST /api/known_hosts", s.trustKnownHost)
	authed("DELETE /api/known_hosts", s.deleteKnownHost)

	authed("GET /api/snippets", s.listSnippets)
	authed("POST /api/snippets", s.saveSnippet)
	authed("PUT /api/snippets/{id}", s.saveSnippet)
	authed("DELETE /api/snippets/{id}", s.deleteSnippet)

	authed("GET /api/history", s.listHistory)
	authed("POST /api/history", s.addHistory)
	authed("DELETE /api/history/{id}", s.deleteHistory)
	authed("DELETE /api/history", s.clearHistory)

	authed("GET /api/sessions", s.listSessions)
	authed("POST /api/sessions", s.createSession)
	authed("DELETE /api/sessions/{id}", s.deleteSession)
	mux.HandleFunc("GET /ws/sessions/{id}", func(w http.ResponseWriter, r *http.Request) {
		if ctx := s.requireAuth(w, r); ctx != nil {
			s.terms.ServeWS(w, r.WithContext(ctx), r.PathValue("id"))
		}
	})

	authed("GET /api/tunnels", s.listTunnels)
	authed("POST /api/tunnels", s.saveTunnel)
	authed("PUT /api/tunnels/{id}", s.saveTunnel)
	authed("DELETE /api/tunnels/{id}", s.deleteTunnel)
	authed("POST /api/tunnels/{id}/start", s.startTunnel)
	authed("POST /api/tunnels/{id}/stop", s.stopTunnel)

	authed("GET /api/metrics", s.allMetrics)

	authed("GET /api/state", s.getState)
	authed("PUT /api/state", s.putState)

	open("/api/", func(http.ResponseWriter, *http.Request) error { return errf(404, "no such endpoint") })
	mux.Handle("/", spa(s.cfg.SPA))
	return securityHeaders(s.strangers(sameOrigin(gzipped(mux))))
}

// strangers limits what someone without a login can send, on every path: no waiting for, or keeping, what no login needs.
func (s *Server) strangers(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Body != http.NoBody {
			s.mu.Lock()
			login := s.sessions[sessionToken(r)]
			s.mu.Unlock()
			if login == nil {
				http.NewResponseController(w).SetReadDeadline(time.Now().Add(10 * time.Second))
				r.Body = http.MaxBytesReader(w, r.Body, 4<<10)
			}
		}
		next.ServeHTTP(w, r)
	})
}

// --- plumbing ---

type handlerFunc func(http.ResponseWriter, *http.Request) error

type httpError struct {
	code int
	msg  string
}

func (e httpError) Error() string { return e.msg }

func errf(code int, format string, a ...any) error { return httpError{code, fmt.Sprintf(format, a...)} }

// upstream marks SSH/SFTP connection failures as 502 while keeping host-key and lock errors.
func upstream(err error) error {
	var hk *sshpool.HostKeyError
	if err == nil || errors.As(err, &hk) || errors.Is(err, vault.ErrLocked) || errors.Is(err, sshpool.ErrSudoPassword) {
		return err
	}
	return errf(http.StatusBadGateway, "%v", err)
}

func (s *Server) h(fn handlerFunc) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if err := fn(w, r); err != nil {
			writeErr(w, r, err)
		}
	})
}

func writeErr(w http.ResponseWriter, r *http.Request, err error) {
	code, body := errResponse(r, err)
	writeJSON(w, code, body)
}

// errResponse is the status and JSON body for an error.
func errResponse(r *http.Request, err error) (int, any) {
	var he httpError
	var hk *sshpool.HostKeyError
	switch {
	case errors.As(err, &hk):
		return http.StatusConflict, struct {
			Error string `json:"error"`
			*sshpool.HostKeyError
		}{"hostkey", hk}
	case errors.As(err, &he):
		msg := he.msg
		if full := err.Error(); strings.HasSuffix(full, msg) {
			msg = full // with what wrapped it: "copied, but removing the original failed: …"
		}
		// cut: a command that fails on every file says so for each
		return he.code, map[string]string{"error": msg[:min(len(msg), 2000)]}
	case errors.Is(err, store.ErrNotFound), errors.Is(err, fs.ErrNotExist):
		return http.StatusNotFound, map[string]string{"error": "not found"}
	case errors.Is(err, fs.ErrPermission):
		return http.StatusForbidden, map[string]string{"error": "permission denied"}
	case errors.Is(err, sshpool.ErrSudoPassword):
		return http.StatusForbidden, map[string]string{"error": "sudo-password"}
	case errors.Is(err, vault.ErrLocked):
		return http.StatusLocked, map[string]string{"error": "vault locked"}
	case errors.Is(err, store.ErrInUse):
		return http.StatusConflict, map[string]string{"error": "still in use by a host"}
	default:
		slog.Error("request failed", "method", r.Method, "path", r.URL.Path, "err", err)
		msg := err.Error()
		return http.StatusInternalServerError, map[string]string{"error": msg[:min(len(msg), 2000)]}
	}
}

// streamSteps runs slow work fn, streaming its progress.Step lines as NDJSON {"step", "ms"} once the first one starts,
// then {"result"} or {"status", "body"} (what the plain response would have been). Without steps it answers plainly.
func streamSteps(w http.ResponseWriter, r *http.Request, fn func(ctx context.Context) (any, error)) error {
	start := time.Now()
	enc := json.NewEncoder(w)
	var mu sync.Mutex
	streaming, finished := false, false
	ctx := progress.With(r.Context(), func(step string) {
		mu.Lock()
		defer mu.Unlock()
		if finished {
			return // a shared dial outlives this request
		}
		if !streaming {
			w.Header().Set("Content-Type", "application/x-ndjson")
			w.Header().Set("X-Accel-Buffering", "no") // nginx would hold the lines back
			streaming = true
		}
		enc.Encode(map[string]any{"step": step, "ms": time.Since(start).Milliseconds()})
		http.NewResponseController(w).Flush()
	})
	// Proxies cut off a silent response (nginx after 60 s). JSON allows spaces before the next line.
	go func() {
		t := time.NewTicker(20 * time.Second)
		defer t.Stop()
		for {
			select {
			case <-t.C:
				mu.Lock()
				if streaming && !finished {
					io.WriteString(w, " ")
					http.NewResponseController(w).Flush()
				}
				mu.Unlock()
			case <-r.Context().Done(): // also once the handler returns
				return
			}
		}
	}()
	res, err := fn(ctx)
	mu.Lock()
	defer mu.Unlock()
	finished = true
	switch {
	case !streaming && err != nil:
		return err
	case !streaming:
		writeJSON(w, 200, res)
	case err != nil:
		code, body := errResponse(r, err)
		enc.Encode(map[string]any{"status": code, "body": body})
	default:
		enc.Encode(map[string]any{"result": res})
	}
	return nil
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	json.NewEncoder(w).Encode(v)
}

func ok(w http.ResponseWriter) error {
	w.WriteHeader(http.StatusNoContent)
	return nil
}

func readJSON(r *http.Request, v any) error {
	if err := json.NewDecoder(http.MaxBytesReader(nil, r.Body, 1<<20)).Decode(v); err != nil {
		return errf(http.StatusBadRequest, "bad request body: %v", err)
	}
	return nil
}

func pathID(r *http.Request) (int64, error) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		return 0, errf(http.StatusBadRequest, "bad id")
	}
	return id, nil
}

func securityHeaders(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("Content-Security-Policy", "default-src 'self'; script-src 'self' 'wasm-unsafe-eval'; style-src 'self' 'unsafe-inline'; img-src 'self' data: blob:; "+
			"connect-src 'self'; worker-src 'self'; frame-ancestors 'none'; base-uri 'none'; form-action 'self'")
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("Referrer-Policy", "no-referrer")
		h.Set("X-Frame-Options", "DENY")
		next.ServeHTTP(w, r)
	})
}

// sameOrigin rejects cross-site state-changing requests (defense in depth next to SameSite=Strict).
func sameOrigin(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			if o := r.Header.Get("Origin"); o != "" {
				if u, err := url.Parse(o); err != nil || u.Host != r.Host {
					writeJSON(w, http.StatusForbidden, map[string]string{"error": "cross-origin request"})
					return
				}
			}
		}
		next.ServeHTTP(w, r)
	})
}

var gzips = sync.Pool{New: func() any { return gzip.NewWriter(nil) }}

// A gzip.Writer takes 1 MiB, and a client that doesn't read its answer keeps it. With all in use, answers go out
// uncompressed.
var gzipSlots = make(chan struct{}, 16)

// gzipWriter compresses JSON, scripts and styles; downloads, step streams and fonts pass through.
type gzipWriter struct {
	http.ResponseWriter
	gz      *gzip.Writer
	started bool
}

func (w *gzipWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

func (w *gzipWriter) WriteHeader(code int) {
	h := w.Header()
	switch mt, _, _ := strings.Cut(h.Get("Content-Type"), ";"); mt {
	case "application/json", "text/javascript", "text/css", "text/html", "image/svg+xml":
		if !w.started && code == http.StatusOK && h.Get("Content-Encoding") == "" {
			select {
			case gzipSlots <- struct{}{}:
				h.Del("Content-Length")
				h.Set("Content-Encoding", "gzip")
				w.gz = gzips.Get().(*gzip.Writer)
				w.gz.Reset(w.ResponseWriter)
			default:
			}
		}
		h.Add("Vary", "Accept-Encoding")
	}
	w.started = true
	w.ResponseWriter.WriteHeader(code)
}

func (w *gzipWriter) Write(p []byte) (int, error) {
	if !w.started {
		w.WriteHeader(http.StatusOK)
	}
	if w.gz != nil {
		return w.gz.Write(p)
	}
	return w.ResponseWriter.Write(p)
}

func gzipped(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodHead || r.Header.Get("Range") != "" || r.Header.Get("Upgrade") != "" ||
			!strings.Contains(r.Header.Get("Accept-Encoding"), "gzip") {
			next.ServeHTTP(w, r)
			return
		}
		gw := &gzipWriter{ResponseWriter: w}
		defer func() {
			if gw.gz != nil {
				<-gzipSlots
			}
		}()
		next.ServeHTTP(gw, r)
		if gw.gz != nil {
			gw.gz.Close()
			gzips.Put(gw.gz)
		}
	})
}

func spa(fsys fs.FS) http.Handler {
	files := http.FileServerFS(fsys)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p := strings.TrimPrefix(path.Clean(r.URL.Path), "/")
		if strings.HasPrefix(p, "assets/") {
			w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
		} else if _, err := fs.Stat(fsys, p); p == "" || err != nil {
			r2 := *r
			u := *r.URL
			u.Path = "/"
			r2.URL = &u
			w.Header().Set("Cache-Control", "no-cache")
			files.ServeHTTP(w, &r2)
			return
		}
		files.ServeHTTP(w, r)
	})
}
