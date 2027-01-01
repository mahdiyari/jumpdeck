package web

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha1"
	"crypto/subtle"
	"encoding/base32"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/mahdiyari/jumpdeck/internal/store"
	"github.com/mahdiyari/jumpdeck/internal/vault"
)

const (
	cookieName   = "jd_session"
	sessionTTL   = 7 * 24 * time.Hour   // after the last use
	keepTTL      = 400 * 24 * time.Hour // the same with "Keep me signed in"; browsers keep no cookie longer
	renewEvery   = time.Hour
	maxFails     = 5  // of one address in a minute
	maxFailsHour = 10 // the same in an hour, and wrong two-factor codes of all strangers
	minPassword  = 12
	totpStep     = 30
	signedIn     = "signed in" // counts checkPassword's failures; strangers can't use them up
)

type authSession struct {
	ctx       context.Context
	cancel    context.CancelFunc
	ttl       time.Duration
	expire    *time.Timer
	renewed   time.Time // expire runs for ttl from here
	id        string    // names the login in the API; the token must stay in its cookie
	userAgent string
	ip        string // of the last request, like used
	used      time.Time
}

func sessionToken(r *http.Request) string {
	c, err := r.Cookie(cookieName)
	if err != nil {
		return ""
	}
	return c.Value
}

// session is the login r belongs to, or nil. Using a login renews it.
func (s *Server) session(w http.ResponseWriter, r *http.Request) context.Context {
	token := sessionToken(r)
	s.mu.Lock()
	defer s.mu.Unlock()
	login, ok := s.sessions[token]
	if !ok || login.ctx.Err() != nil {
		return nil
	}
	login.ip, login.used = s.clientIP(r), time.Now()
	if login.used.Sub(login.renewed) > renewEvery {
		s.renew(w, r, token, login)
	}
	return login.ctx
}

// renew gives a login its full time again. The caller holds s.mu.
func (s *Server) renew(w http.ResponseWriter, r *http.Request, token string, login *authSession) {
	login.renewed = time.Now()
	login.expire.Reset(login.ttl)
	c := &http.Cookie{Name: cookieName, Value: token, Path: "/", HttpOnly: true, SameSite: http.SameSiteStrictMode, Secure: s.isHTTPS(r)}
	if login.ttl == keepTTL { // else the browser drops the cookie when it closes
		c.MaxAge = int(keepTTL.Seconds())
	}
	http.SetCookie(w, c)
}

func (s *Server) requireAuth(w http.ResponseWriter, r *http.Request) context.Context {
	ctx := s.session(w, r)
	if ctx == nil {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "not logged in"})
	}
	return ctx
}

// startSession signs the browser in, or goes on with the login another of its tabs got first.
func (s *Server) startSession(w http.ResponseWriter, r *http.Request, keep bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	ip := failKey(s.clientIP(r))
	s.known[ip] = true
	delete(s.fails, ip)
	delete(s.fails, "code "+ip)
	token := sessionToken(r)
	login := s.sessions[token]
	if login == nil || login.ctx.Err() != nil {
		b := make([]byte, 32)
		rand.Read(b)
		token = hex.EncodeToString(b)
		ctx, cancel := context.WithCancel(context.Background())
		expire := time.AfterFunc(sessionTTL, cancel)
		login = &authSession{ctx: ctx, cancel: cancel, expire: expire, id: rand.Text(),
			userAgent: r.UserAgent(), ip: s.clientIP(r), used: time.Now()}
		s.sessions[token] = login
		context.AfterFunc(ctx, func() {
			expire.Stop()
			s.mu.Lock()
			delete(s.sessions, token)
			s.mu.Unlock()
		})
	}
	login.ttl = sessionTTL
	if keep {
		login.ttl = keepTTL
	}
	s.renew(w, r, token, login)
}

func (s *Server) revokeOthers(keep string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for token, login := range s.sessions {
		if token != keep {
			login.cancel()
		}
	}
}

func (s *Server) listLogins(w http.ResponseWriter, r *http.Request) error {
	type row struct {
		ID        string `json:"id"`
		UserAgent string `json:"userAgent"`
		IP        string `json:"ip"`
		Used      int64  `json:"used"` // Unix milliseconds
		Current   bool   `json:"current"`
	}
	rows := []row{}
	s.mu.Lock()
	for token, l := range s.sessions {
		if l.ctx.Err() == nil {
			rows = append(rows, row{l.id, l.userAgent, l.ip, l.used.UnixMilli(), token == sessionToken(r)})
		}
	}
	s.mu.Unlock()
	slices.SortFunc(rows, func(a, b row) int { return int(b.Used - a.Used) })
	writeJSON(w, 200, rows)
	return nil
}

// deleteLogin also closes the terminals of the browser it signs out.
func (s *Server) deleteLogin(w http.ResponseWriter, r *http.Request) error {
	s.mu.Lock()
	for _, l := range s.sessions {
		if l.id == r.PathValue("id") {
			l.cancel()
		}
	}
	s.mu.Unlock()
	return ok(w)
}

func (s *Server) deleteOtherLogins(w http.ResponseWriter, r *http.Request) error {
	s.revokeOthers(sessionToken(r))
	return ok(w)
}

func (s *Server) fromTrustedProxy(r *http.Request) bool {
	host, _, _ := net.SplitHostPort(r.RemoteAddr)
	ip := net.ParseIP(host)
	return s.cfg.TrustedProxy != nil && ip != nil && s.cfg.TrustedProxy.Contains(ip)
}

func (s *Server) isHTTPS(r *http.Request) bool {
	return r.TLS != nil || (s.fromTrustedProxy(r) && r.Header.Get("X-Forwarded-Proto") == "https")
}

// clientIP honours X-Forwarded-For only from JUMPDECK_TRUSTED_PROXY.
func (s *Server) clientIP(r *http.Request) string {
	host, _, _ := net.SplitHostPort(r.RemoteAddr)
	if s.fromTrustedProxy(r) {
		parts := strings.Split(strings.Join(r.Header.Values("X-Forwarded-For"), ","), ",")
		for i := len(parts) - 1; i >= 0; i-- {
			if ip := net.ParseIP(strings.TrimSpace(parts[i])); ip != nil && !s.cfg.TrustedProxy.Contains(ip) {
				return ip.String()
			}
		}
	}
	return host
}

// failKey is what failures are counted by: an IPv6 visitor has at least a /64 of addresses to pick from.
func failKey(ip string) string {
	if a, err := netip.ParseAddr(ip); err == nil && a.Is6() && !a.Is4In6() {
		p, _ := a.Prefix(64)
		return p.String()
	}
	return ip
}

// recent counts the failures of key within window, an hour at most. The caller holds s.mu.
func (s *Server) recent(key string, window time.Duration) int {
	f := s.fails[key]
	for len(f) > 0 && time.Since(f[0]) >= time.Hour {
		f = f[1:]
	}
	if len(f) == 0 {
		delete(s.fails, key)
	} else {
		s.fails[key] = f
	}
	for len(f) > 0 && time.Since(f[0]) >= window {
		f = f[1:]
	}
	return len(f)
}

func (s *Server) limited(ip string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.recent(failKey(ip), time.Minute) >= maxFails
}

func (s *Server) fail(ip string) {
	ip = failKey(ip)
	s.mu.Lock()
	defer s.mu.Unlock()
	s.fails[ip] = append(s.fails[ip], time.Now())
	time.AfterFunc(time.Hour+time.Second, func() { // most addresses never come back
		s.mu.Lock()
		defer s.mu.Unlock()
		s.recent(ip, time.Hour)
	})
}

// failLogin bans an address that reaches the limit. Not a private one, which only has to wait a minute: it can stand
// for every visitor, when a proxy isn't set in JUMPDECK_TRUSTED_PROXY.
func (s *Server) failLogin(ip string) error {
	s.fail(ip)
	a, err := netip.ParseAddr(ip)
	if err != nil || a.IsPrivate() || a.IsLoopback() || a.IsLinkLocalUnicast() {
		return nil
	}
	key := failKey(ip)
	s.mu.Lock()
	ban := s.recent(key, time.Minute) >= maxFails || s.recent(key, time.Hour) >= maxFailsHour
	s.mu.Unlock()
	if !ban {
		return nil
	}
	if err := s.st.Ban(key); err != nil {
		return err
	}
	slog.Warn("address banned after too many failed logins", "ip", ip)
	s.mu.Lock()
	delete(s.fails, key) // after "jumpdeck unban" it can log in at once
	s.mu.Unlock()
	return nil
}

// wrongCode counts wrong two-factor codes, and whether that is too many. Who sends one has the password and only a
// million codes to try, so all strangers share one slow limit.
func (s *Server) wrongCode(ip string, add bool) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	key := "code"
	if ip = failKey(ip); s.known[ip] {
		key += " " + ip
	}
	if add {
		s.fails[key] = append(s.fails[key], time.Now())
	}
	return s.recent(key, time.Hour) >= maxFailsHour
}

// Unlock puts the DEK in memory, starts autostart tunnels on first unlock and
// writes the optional key file for unattended restarts.
func (s *Server) Unlock(dek []byte) {
	if !s.v.Unlocked() {
		s.v.Unlock(dek)
		go s.tunnels.StartAutostart()
	}
	if kf := s.cfg.KeyFile; kf != "" {
		if _, err := os.Stat(kf); errors.Is(err, os.ErrNotExist) {
			if err := os.WriteFile(kf, dek, 0o600); err != nil {
				slog.Error("write key file", "err", err)
			}
		}
	}
}

func (s *Server) authState(w http.ResponseWriter, r *http.Request) error {
	u, err := s.st.User()
	if err != nil && !errors.Is(err, store.ErrNotFound) {
		return err
	}
	writeJSON(w, 200, map[string]bool{"setup": err == nil, "authed": err == nil && s.session(w, r) != nil,
		"totp": u.TOTPSecretEnc != nil})
	return nil
}

type passwordBody struct {
	Password string `json:"password"`
	TOTP     string `json:"totp"`
	Keep     bool   `json:"keep"` // stay signed in
}

// setup asks for the code from the log even on localhost: behind a reverse proxy, every visitor looks local.
func (s *Server) setup(w http.ResponseWriter, r *http.Request) error {
	var b struct {
		passwordBody
		Code string `json:"code"`
	}
	if err := readJSON(r, &b); err != nil {
		return err
	}
	if len(b.Password) < minPassword {
		return errf(400, "password must be at least %d characters", minPassword)
	}
	s.loginMu.Lock()
	defer s.loginMu.Unlock()
	if _, err := s.st.User(); err == nil {
		return errf(409, "already set up")
	}
	ip := s.clientIP(r)
	if s.limited(ip) {
		return errf(http.StatusTooManyRequests, "Too many attempts. Wait a minute and try again.")
	}
	if subtle.ConstantTimeCompare([]byte(strings.ToUpper(strings.TrimSpace(b.Code))), []byte(s.setupCode)) != 1 {
		s.fail(ip)
		return errf(401, "wrong setup code; use the last one in Jumpdeck's log")
	}
	dek, wr := vault.Create(b.Password)
	if err := s.st.CreateUser(store.User{KDFSalt: wr.Salt, WrappedDEK: wr.WrappedDEK, DEKCheck: wr.DEKCheck}); err != nil {
		return errf(409, "already set up")
	}
	s.Unlock(dek)
	s.startSession(w, r, b.Keep)
	return ok(w)
}

func (s *Server) login(w http.ResponseWriter, r *http.Request) error {
	var b passwordBody
	if err := readJSON(r, &b); err != nil {
		return err
	}
	s.loginMu.Lock()
	defer s.loginMu.Unlock()
	ip := s.clientIP(r)
	if s.limited(ip) {
		return errf(http.StatusTooManyRequests, "Too many attempts. Wait a minute and try again.")
	}
	if until, err := s.st.BannedUntil(failKey(ip)); err != nil {
		return err
	} else if left := time.Until(until); left > 0 {
		wait := fmt.Sprintf("%d minutes", int(left.Minutes())+1)
		if left > 2*time.Hour {
			wait = fmt.Sprintf("%d hours", int(left.Hours())+1)
		}
		return errf(http.StatusTooManyRequests, "Too many failed logins from your address. Try again in %s.", wait)
	}
	u, err := s.st.User()
	if errors.Is(err, store.ErrNotFound) {
		return errf(400, "not set up")
	} else if err != nil {
		return err
	}
	dek, err := vault.Unwrap(b.Password, u.KDFSalt, u.WrappedDEK)
	if err != nil {
		slog.Warn("login failed", "ip", ip)
		if err := s.failLogin(ip); err != nil {
			return err
		}
		return errf(401, "bad password")
	}
	if u.TOTPSecretEnc != nil {
		secret, err := vault.Open(dek, u.TOTPSecretEnc)
		if err != nil {
			return err
		}
		if b.TOTP != "" && s.wrongCode(ip, false) {
			return errf(http.StatusTooManyRequests, "Too many wrong two-factor codes. Try again in an hour.")
		}
		if b.TOTP == "" || !s.totpOK(secret, b.TOTP) {
			if b.TOTP != "" {
				slog.Warn("login failed: right password, wrong two-factor code", "ip", ip)
				s.wrongCode(ip, true)
				if err := s.failLogin(ip); err != nil {
					return err
				}
			}
			writeJSON(w, 401, map[string]any{"error": "totp required", "totp": true})
			return nil
		}
	}
	if err := s.st.Unban(failKey(ip)); err != nil {
		slog.Warn("clear old ban", "ip", ip, "err", err) // only makes its next ban longer
	}
	s.Unlock(dek)
	s.startSession(w, r, b.Keep)
	return ok(w)
}

func (s *Server) logout(w http.ResponseWriter, r *http.Request) error {
	token := sessionToken(r)
	s.mu.Lock()
	if login, ok := s.sessions[token]; ok {
		login.cancel()
	}
	s.mu.Unlock()
	http.SetCookie(w, &http.Cookie{Name: cookieName, Path: "/", MaxAge: -1, HttpOnly: true, SameSite: http.SameSiteStrictMode})
	return ok(w)
}

// checkPassword confirms the password of a signed-in browser, with its own limit on guesses.
func (s *Server) checkPassword(pw string) ([]byte, error) {
	s.loginMu.Lock() // one at a time: parallel guesses would all pass the limit
	defer s.loginMu.Unlock()
	if s.limited(signedIn) {
		return nil, errf(http.StatusTooManyRequests, "too many attempts; wait a minute")
	}
	u, err := s.st.User()
	if err != nil {
		return nil, err
	}
	dek, err := vault.Unwrap(pw, u.KDFSalt, u.WrappedDEK)
	if err != nil {
		s.fail(signedIn)
		return nil, errf(http.StatusForbidden, "incorrect current password")
	}
	return dek, nil
}

func (s *Server) changePassword(w http.ResponseWriter, r *http.Request) error {
	// The password used to encrypt a snapshot must also unlock the vault stored in it.
	if !s.backupMu.TryLock() {
		return errf(409, "a backup or restore is already in progress")
	}
	defer s.backupMu.Unlock()
	var b struct{ Old, New string }
	if err := readJSON(r, &b); err != nil {
		return err
	}
	if len(b.New) < minPassword {
		return errf(400, "password must be at least %d characters", minPassword)
	}
	dek, err := s.checkPassword(b.Old)
	if err != nil {
		return err
	}
	wr := vault.Rewrap(b.New, dek)
	s.loginMu.Lock()
	defer s.loginMu.Unlock()
	if err := s.st.SetPassword(wr.Salt, wr.WrappedDEK); err != nil {
		return err
	}
	s.mu.Lock()
	login := s.sessions[sessionToken(r)]
	s.mu.Unlock()
	s.revokeOthers("")
	s.startSession(w, r, login != nil && login.ttl == keepTTL)
	return ok(w)
}

// --- TOTP (RFC 6238, SHA1, 6 digits, 30 s) ---

func totpCode(secret []byte, counter int64) string {
	var msg [8]byte
	binary.BigEndian.PutUint64(msg[:], uint64(counter))
	mac := hmac.New(sha1.New, secret)
	mac.Write(msg[:])
	sum := mac.Sum(nil)
	off := sum[len(sum)-1] & 0xf
	return fmt.Sprintf("%06d", (binary.BigEndian.Uint32(sum[off:])&0x7fffffff)%1_000_000)
}

// totpOK accepts ±1 step and refuses reuse of an already used step.
func (s *Server) totpOK(secret []byte, code string) bool {
	now := time.Now().Unix() / totpStep
	s.mu.Lock()
	defer s.mu.Unlock()
	for c := now - 1; c <= now+1; c++ {
		if c > s.totpLast && subtle.ConstantTimeCompare([]byte(code), []byte(totpCode(secret, c))) == 1 {
			s.totpLast = c
			return true
		}
	}
	return false
}

var b32 = base32.StdEncoding.WithPadding(base32.NoPadding)

func (s *Server) totpSetup(w http.ResponseWriter, r *http.Request) error {
	secret := make([]byte, 20)
	rand.Read(secret)
	s.mu.Lock()
	s.totpPending = secret
	s.mu.Unlock()
	enc := b32.EncodeToString(secret)
	uri := "otpauth://totp/Jumpdeck?" + url.Values{"secret": {enc}, "issuer": {"Jumpdeck"}}.Encode()
	writeJSON(w, 200, map[string]string{"secret": enc, "uri": uri})
	return nil
}

func (s *Server) totpEnable(w http.ResponseWriter, r *http.Request) error {
	var b struct{ Code, Password string }
	if err := readJSON(r, &b); err != nil {
		return err
	}
	if _, err := s.checkPassword(b.Password); err != nil {
		return err
	}
	s.mu.Lock()
	secret := s.totpPending
	s.mu.Unlock()
	if secret == nil {
		return errf(400, "start TOTP setup first")
	}
	if !s.totpOK(secret, strings.TrimSpace(b.Code)) {
		return errf(400, "wrong code")
	}
	enc, err := s.v.Seal(secret)
	if err != nil {
		return err
	}
	if err := s.st.SetTOTP(enc); err != nil {
		return err
	}
	s.mu.Lock()
	s.totpPending = nil
	s.mu.Unlock()
	return ok(w)
}

func (s *Server) totpDisable(w http.ResponseWriter, r *http.Request) error {
	var b passwordBody
	if err := readJSON(r, &b); err != nil {
		return err
	}
	if _, err := s.checkPassword(b.Password); err != nil {
		return err
	}
	if err := s.st.SetTOTP(nil); err != nil {
		return err
	}
	return ok(w)
}
