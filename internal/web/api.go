package web

import (
	"context"
	"crypto/ed25519"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"time"

	"golang.org/x/crypto/ssh"

	"github.com/mahdiyari/jumpdeck/internal/metrics"
	"github.com/mahdiyari/jumpdeck/internal/sshpool"
	"github.com/mahdiyari/jumpdeck/internal/store"
)

// --- credentials ---

func (s *Server) listCredentials(w http.ResponseWriter, r *http.Request) error {
	cs, err := s.st.Credentials()
	if err != nil {
		return err
	}
	writeJSON(w, 200, cs)
	return nil
}

func (s *Server) saveCredential(w http.ResponseWriter, r *http.Request) error {
	var b struct{ Name, Kind, Secret, Passphrase string }
	if err := readJSON(r, &b); err != nil {
		return err
	}
	var c store.Credential
	if r.Method == http.MethodPut {
		id, err := pathID(r)
		if err != nil {
			return err
		}
		if c, err = s.st.Credential(id); err != nil {
			return err
		}
	} else if b.Secret == "" {
		return errf(400, "secret required")
	}
	if c.Name = strings.TrimSpace(b.Name); c.Name == "" {
		return errf(400, "name required")
	}
	var affected []int64
	if c.ID != 0 && b.Secret != "" {
		var err error
		affected, err = s.st.ConnectionUsers(0, c.ID)
		if err != nil {
			return err
		}
	}
	if c.ID == 0 { // never on edit: a stored key sent as a password would reach the host in plain text
		c.Kind = b.Kind
	}
	if b.Secret != "" {
		secret, pub := []byte(b.Secret), ""
		switch c.Kind {
		case "key":
			var err error
			if secret, pub, err = normalizeKey(secret, b.Passphrase); err != nil {
				return err
			}
		case "password":
		default:
			return errf(400, "kind must be key or password")
		}
		enc, err := s.v.Seal(secret)
		if err != nil {
			return err
		}
		c.SecretEnc, c.PublicKey = enc, pub
	}
	if err := s.st.SaveCredential(&c); err != nil {
		return err
	}
	s.pool.Close(affected...)
	writeJSON(w, 200, c)
	return nil
}

// normalizeKey decrypts a passphrase-protected key once so it can be stored sealed
// without its passphrase, and returns the authorized_keys line.
func normalizeKey(pemBytes []byte, passphrase string) ([]byte, string, error) {
	signer, err := ssh.ParsePrivateKey(pemBytes)
	var missing *ssh.PassphraseMissingError
	if errors.As(err, &missing) {
		if passphrase == "" {
			return nil, "", errf(400, "passphrase required")
		}
		raw, err := ssh.ParseRawPrivateKeyWithPassphrase(pemBytes, []byte(passphrase))
		if err != nil {
			return nil, "", errf(400, "key: %v", err)
		}
		if p, ok := raw.(*ed25519.PrivateKey); ok {
			raw = *p
		}
		block, err := ssh.MarshalPrivateKey(raw, "")
		if err != nil {
			return nil, "", errf(400, "key: %v", err)
		}
		pemBytes = pem.EncodeToMemory(block)
		if signer, err = ssh.ParsePrivateKey(pemBytes); err != nil {
			return nil, "", errf(400, "key: %v", err)
		}
	} else if err != nil {
		return nil, "", errf(400, "key: %v", err)
	}
	return pemBytes, strings.TrimSpace(string(ssh.MarshalAuthorizedKey(signer.PublicKey()))), nil
}

func (s *Server) deleteCredential(w http.ResponseWriter, r *http.Request) error {
	id, err := pathID(r)
	if err != nil {
		return err
	}
	if err := s.st.DeleteCredential(id); err != nil {
		return err
	}
	return ok(w)
}

// --- hosts ---

type hostView struct {
	store.Host
	State string `json:"state"`
	Reach string `json:"reach"`
}

func (s *Server) view(h store.Host) hostView {
	v := hostView{Host: h, State: s.pool.State(h.ID), Reach: s.metrics.Reach(h.ID)}
	if v.State == "connected" {
		v.Reach = "up"
	}
	return v
}

func (s *Server) listHosts(w http.ResponseWriter, r *http.Request) error {
	hs, err := s.st.Hosts()
	if err != nil {
		return err
	}
	out := make([]hostView, len(hs))
	for i, h := range hs {
		out[i] = s.view(h)
	}
	writeJSON(w, 200, out)
	return nil
}

func (s *Server) favoriteHost(w http.ResponseWriter, r *http.Request) error {
	id, err := pathID(r)
	if err != nil {
		return err
	}
	var b struct{ Favorite *bool }
	if err := readJSON(r, &b); err != nil {
		return err
	}
	if b.Favorite == nil {
		return errf(400, "favorite required")
	}
	s.hostMu.Lock()
	err = s.st.SetFavorite(id, *b.Favorite)
	s.hostMu.Unlock()
	if err != nil {
		return err
	}
	return ok(w)
}

func (s *Server) hostRoute(h *store.Host) ([]store.Host, error) {
	h.Name, h.Hostname, h.Username = strings.TrimSpace(h.Name), strings.TrimSpace(h.Hostname), strings.TrimSpace(h.Username)
	if h.Hostname == "" || h.Username == "" {
		return nil, errf(400, "hostname and username required")
	}
	if h.Name == "" {
		h.Name = h.Hostname
	}
	if h.Port == 0 {
		h.Port = 22
	}
	if h.Port < 1 || h.Port > 65535 {
		return nil, errf(400, "bad port")
	}
	switch h.Auth {
	case "agent":
		h.CredentialID = nil
	case "credential":
		if h.CredentialID == nil {
			return nil, errf(400, "choose a credential")
		}
		if _, err := s.st.Credential(*h.CredentialID); err != nil {
			return nil, errf(400, "unknown credential")
		}
	default:
		return nil, errf(400, "auth must be agent or credential")
	}
	switch h.Persist {
	case "":
		h.Persist = "agent"
	case "agent", "tmux", "off":
	default:
		return nil, errf(400, "persist must be agent, tmux or off")
	}
	route, err := s.pool.Route(*h)
	if err != nil {
		return nil, errf(400, "%v", err)
	}
	return route, nil
}

func (s *Server) testHost(w http.ResponseWriter, r *http.Request) error {
	var h store.Host
	if err := readJSON(r, &h); err != nil {
		return err
	}
	route, err := s.hostRoute(&h)
	if err != nil {
		return err
	}
	if err := s.pool.Test(r.Context(), route); err != nil {
		return upstream(err)
	}
	return ok(w)
}

func (s *Server) saveHost(w http.ResponseWriter, r *http.Request) error {
	var h store.Host
	if err := readJSON(r, &h); err != nil {
		return err
	}
	h.ID = 0
	if r.Method == http.MethodPut {
		id, err := pathID(r)
		if err != nil {
			return err
		}
		if id == 0 {
			return store.ErrNotFound
		}
		h.ID = id
	}
	affected, err := s.storeHost(&h)
	if err != nil {
		return err
	}
	s.pool.Close(affected...)
	writeJSON(w, 200, s.view(h))
	return nil
}

func (s *Server) storeHost(h *store.Host) ([]int64, error) {
	// Two edits validated separately could make each host the other's jump host.
	s.hostMu.Lock()
	defer s.hostMu.Unlock()
	var old store.Host
	if h.ID != 0 {
		var err error
		if old, err = s.st.Host(h.ID); err != nil {
			return nil, err
		}
		if h.Temporary && !old.Temporary {
			return nil, errf(http.StatusConflict, "host already saved elsewhere; reload before editing")
		}
	}
	if _, err := s.hostRoute(h); err != nil {
		return nil, err
	}
	tags := h.Tags[:0]
	for _, t := range h.Tags {
		if t = strings.TrimSpace(t); t != "" {
			tags = append(tags, t)
		}
	}
	h.Tags = tags
	h.Group = strings.TrimSpace(h.Group)
	var affected []int64
	sameID := func(a, b *int64) bool { return a == b || (a != nil && b != nil && *a == *b) }
	if h.ID != 0 && (old.Hostname != h.Hostname || old.Port != h.Port || old.Username != h.Username ||
		old.Auth != h.Auth || !sameID(old.CredentialID, h.CredentialID) || !sameID(old.JumpHostID, h.JumpHostID)) {
		var err error
		affected, err = s.st.ConnectionUsers(h.ID, 0)
		if err != nil {
			return nil, err
		}
	}
	return affected, s.st.SaveHost(h)
}

func (s *Server) deleteHost(w http.ResponseWriter, r *http.Request) error {
	id, err := pathID(r)
	if err != nil {
		return err
	}
	deletable := func() error {
		// Pre-upgrade windows also sent an unqualified DELETE for automatic cleanup.
		h, err := s.st.Host(id)
		if err != nil {
			return err
		}
		confirm := "saved"
		if h.Temporary {
			confirm = "temporary"
		}
		if r.URL.Query().Get("confirm") != confirm {
			return errf(http.StatusConflict, "reload and confirm host deletion")
		}
		users, err := s.st.JumpUsers(id)
		if err != nil {
			return err
		}
		if len(users) > 0 {
			return errf(http.StatusConflict, "it is the jump host of %s: change theirs first", strings.Join(users, ", "))
		}
		return nil
	}
	if err := deletable(); err != nil {
		return err
	}
	// Not under hostMu, nor is stopping tunnels: an unreachable host takes a while, and every new terminal needs the lock.
	// 502 when the host can't be reached to end its sessions; ?force=1 deletes it anyway.
	if err := s.terms.CloseHost(r.Context(), id, r.URL.Query().Get("force") == "1"); err != nil {
		return errf(http.StatusBadGateway, "can't reach the host to end its sessions (%v)", err)
	}
	ts, err := s.st.Tunnels()
	if err != nil {
		return err
	}
	for _, t := range ts {
		if t.HostID == id {
			s.tunnels.Stop(t.ID)
		}
	}
	s.hostMu.Lock()
	defer s.hostMu.Unlock()
	// Check again: a jump reference added meanwhile would silently turn into a direct connection
	// (ON DELETE SET NULL), and a new session would keep running unseen.
	if err := deletable(); err != nil {
		return err
	}
	if s.terms.HasHost(id) {
		return errf(http.StatusConflict, "a terminal was opened on it meanwhile; delete it again")
	}
	if err := s.st.DeleteHost(id); err != nil {
		return err
	}
	s.pool.Close(id)
	return ok(w)
}

func (s *Server) connectHost(w http.ResponseWriter, r *http.Request) error {
	id, err := pathID(r)
	if err != nil {
		return err
	}
	_, release, err := s.pool.Get(r.Context(), id)
	if err != nil {
		return upstream(err)
	}
	release()
	return ok(w)
}

// --- known hosts ---

func (s *Server) listKnownHosts(w http.ResponseWriter, r *http.Request) error {
	ks, err := s.st.KnownHosts()
	if err != nil {
		return err
	}
	writeJSON(w, 200, ks)
	return nil
}

func (s *Server) trustKnownHost(w http.ResponseWriter, r *http.Request) error {
	var b struct {
		Host    string `json:"host"`
		Port    int    `json:"port"`
		KeyType string `json:"keyType"`
		Key     string `json:"key"`
	}
	if err := readJSON(r, &b); err != nil {
		return err
	}
	if b.Host == "" || b.Port == 0 || b.Key == "" {
		return errf(400, "host, port and key required")
	}
	if err := s.pool.Trust(b.Host, b.Port, b.KeyType, b.Key); err != nil {
		var hk *sshpool.HostKeyError
		if errors.As(err, &hk) {
			return err
		}
		return errf(400, "%v", err)
	}
	return ok(w)
}

func (s *Server) deleteKnownHost(w http.ResponseWriter, r *http.Request) error {
	port, err := strconv.Atoi(r.URL.Query().Get("port"))
	if err != nil {
		return errf(400, "bad port")
	}
	if err := s.st.DeleteKnownHost(r.URL.Query().Get("host"), port); err != nil {
		return err
	}
	return ok(w)
}

// --- terminal sessions ---

func (s *Server) listSessions(w http.ResponseWriter, r *http.Request) error {
	writeJSON(w, 200, s.terms.List())
	return nil
}

type sessionStarts struct {
	count   int
	release bool
}

func (s *Server) createSession(w http.ResponseWriter, r *http.Request) error {
	var b struct {
		HostID     int64 `json:"hostId"`
		Cols, Rows int
		Cwd        string
	}
	if err := readJSON(r, &b); err != nil {
		return err
	}
	// Reserve the host before dialing, without holding hostMu through SSH setup.
	s.hostMu.Lock()
	h, err := s.st.Host(b.HostID)
	if err == nil && h.Temporary {
		starts := s.starting[h.ID]
		if starts == nil {
			starts = &sessionStarts{}
			s.starting[h.ID] = starts
		}
		starts.count++
		defer func() {
			s.hostMu.Lock()
			defer s.hostMu.Unlock()
			starts.count--
			if starts.count == 0 {
				delete(s.starting, h.ID)
				if starts.release {
					s.forgetTemporary(h.ID)
				}
			}
		}()
	}
	s.hostMu.Unlock()
	if err != nil {
		return err
	}
	return streamSteps(w, r, func(ctx context.Context) (any, error) {
		info, err := s.terms.Create(ctx, h.ID, h.Name, h.Persist, b.Cols, b.Rows, b.Cwd)
		return info, upstream(err)
	})
}

func (s *Server) deleteSession(w http.ResponseWriter, r *http.Request) error {
	found, err := s.terms.Close(r.Context(), r.PathValue("id"))
	if !found {
		return store.ErrNotFound
	}
	if err != nil {
		return upstream(fmt.Errorf("couldn't end the session, so it keeps running (%w)", err))
	}
	return ok(w)
}

// --- tunnels ---

type tunnelView struct {
	store.Tunnel
	Status string `json:"status"`
	Reason string `json:"reason"`
}

func (s *Server) tview(t store.Tunnel) tunnelView {
	st, reason := s.tunnels.Status(t.ID)
	return tunnelView{t, st, reason}
}

func (s *Server) listTunnels(w http.ResponseWriter, r *http.Request) error {
	ts, err := s.st.Tunnels()
	if err != nil {
		return err
	}
	out := make([]tunnelView, len(ts))
	for i, t := range ts {
		out[i] = s.tview(t)
	}
	writeJSON(w, 200, out)
	return nil
}

func (s *Server) saveTunnel(w http.ResponseWriter, r *http.Request) error {
	var t store.Tunnel
	if err := readJSON(r, &t); err != nil {
		return err
	}
	t.ID = 0
	wasRunning := false
	if r.Method == http.MethodPut {
		id, err := pathID(r)
		if err != nil {
			return err
		}
		if _, err := s.st.Tunnel(id); err != nil {
			return err
		}
		t.ID = id
		st, _ := s.tunnels.Status(id)
		wasRunning = st != "stopped"
	}
	if _, err := s.st.Host(t.HostID); err != nil {
		return errf(400, "unknown host")
	}
	if t.BindAddr = strings.TrimSpace(t.BindAddr); t.BindAddr == "" {
		t.BindAddr = "127.0.0.1"
	}
	if t.BindPort < 1 || t.BindPort > 65535 {
		return errf(400, "bad bind port")
	}
	switch t.Kind {
	case "L", "R":
		if t.DestHost = strings.TrimSpace(t.DestHost); t.DestHost == "" || t.DestPort < 1 || t.DestPort > 65535 {
			return errf(400, "destination host and port required")
		}
	case "D":
		t.DestHost, t.DestPort = "", 0
	default:
		return errf(400, "kind must be L, R or D")
	}
	if wasRunning {
		s.tunnels.Stop(t.ID)
	}
	if err := s.st.SaveTunnel(&t); err != nil {
		return err
	}
	if wasRunning {
		s.tunnels.Start(t.ID)
	}
	writeJSON(w, 200, s.tview(t))
	return nil
}

func (s *Server) deleteTunnel(w http.ResponseWriter, r *http.Request) error {
	id, err := pathID(r)
	if err != nil {
		return err
	}
	s.tunnels.Stop(id)
	if err := s.st.DeleteTunnel(id); err != nil {
		return err
	}
	return ok(w)
}

func (s *Server) startTunnel(w http.ResponseWriter, r *http.Request) error {
	id, err := pathID(r)
	if err != nil {
		return err
	}
	if !s.v.Unlocked() {
		return errf(http.StatusLocked, "vault locked")
	}
	if err := s.tunnels.Start(id); err != nil {
		return err
	}
	return ok(w)
}

func (s *Server) stopTunnel(w http.ResponseWriter, r *http.Request) error {
	id, err := pathID(r)
	if err != nil {
		return err
	}
	s.tunnels.Stop(id)
	return ok(w)
}

// --- UI state (workspaces, saved layouts) ---

func (s *Server) getState(w http.ResponseWriter, r *http.Request) error {
	data, version, err := s.st.UIState()
	if err != nil {
		return err
	}
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Version", strconv.FormatInt(version, 10))
	w.Header().Set("Content-Type", "application/json")
	_, err = io.WriteString(w, data)
	return err
}

func (s *Server) putState(w http.ResponseWriter, r *http.Request) error {
	q := r.URL.Query()
	version, err := strconv.ParseInt(q.Get("version"), 10, 64)
	if err != nil || version < 0 || len(q.Get("write")) > 64 {
		return errf(http.StatusBadRequest, "invalid workspace version or write ID")
	}
	var data json.RawMessage
	if err := readJSON(r, &data); err != nil {
		return err
	}
	next, err := s.st.SetUIState(string(data), version, q.Get("write"))
	if err != nil {
		return err
	}
	if next == 0 {
		return errf(http.StatusConflict, "workspaces changed elsewhere")
	}
	// Only an accepted workspace write can release hosts. A window's list of
	// sessions is never authoritative, even after a successful save.
	for _, raw := range q["release"] {
		id, err := strconv.ParseInt(raw, 10, 64)
		if err != nil {
			continue
		}
		s.hostMu.Lock()
		if s.forgetTemporary(id) {
			w.Header().Add("X-Forgotten", raw)
		}
		s.hostMu.Unlock()
	}
	w.Header().Set("X-Version", strconv.FormatInt(next, 10))
	return ok(w)
}

// Called with hostMu held. Retry after the last pending start in case it fails.
func (s *Server) forgetTemporary(id int64) bool {
	if starts := s.starting[id]; starts != nil {
		starts.release = true
		return false
	}
	if s.terms.HasHost(id) {
		return false
	}
	deleted, err := s.st.ForgetTemporary(id)
	if err != nil {
		slog.Error("forget temporary host", "id", id, "err", err)
	} else if deleted {
		s.pool.Close(id)
	}
	return deleted
}

// --- metrics ---

func (s *Server) allMetrics(w http.ResponseWriter, r *http.Request) error {
	writeJSON(w, 200, s.metrics.All(60))
	return nil
}

func (s *Server) hostMetrics(w http.ResponseWriter, r *http.Request) error {
	id, err := pathID(r)
	if err != nil {
		return err
	}
	writeJSON(w, 200, s.metrics.Get(id, 0))
	return nil
}

func (s *Server) hostHistory(w http.ResponseWriter, r *http.Request) error {
	id, err := pathID(r)
	if err != nil {
		return err
	}
	h, err := s.metrics.History(id, r.URL.Query().Get("range"))
	if errors.Is(err, metrics.ErrRange) {
		return errf(http.StatusBadRequest, "%v", err)
	}
	if err != nil {
		return err
	}
	writeJSON(w, 200, h)
	return nil
}

func (s *Server) hostProcesses(w http.ResponseWriter, r *http.Request) error {
	id, err := pathID(r)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
	defer cancel()
	ps, err := s.metrics.Processes(ctx, id)
	if err != nil {
		return upstream(err)
	}
	writeJSON(w, 200, ps[:min(len(ps), 500)])
	return nil
}

func (s *Server) signalProcess(w http.ResponseWriter, r *http.Request) error {
	id, err := pathID(r)
	if err != nil {
		return err
	}
	pid, err := strconv.Atoi(r.PathValue("pid"))
	if err != nil || pid < 2 {
		return errf(http.StatusBadRequest, "bad pid")
	}
	var body struct {
		Force bool `json:"force"`
	}
	if err := readJSON(r, &body); err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
	defer cancel()
	if err := s.metrics.Signal(ctx, id, pid, body.Force); err != nil {
		if re, ok := errors.AsType[*metrics.RemoteError](err); ok {
			return errf(http.StatusUnprocessableEntity, "%s", re.Msg)
		}
		return upstream(err)
	}
	return ok(w)
}
