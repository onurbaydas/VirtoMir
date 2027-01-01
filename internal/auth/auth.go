// Package auth signs people in with their Linux account (PAM, like Cockpit), keeps browser
// sessions and API tokens, and decides roles: root and the admin group (default "libvirt",
// the group that may manage VMs anyway) are admins; optional operator and viewer groups get
// less (see roles.go).
package auth

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"net"
	"net/http"
	"strings"
	"sync"
	"time"
)

// ErrBadCredentials is the only failure a login form shows, so it never reveals whether
// the user exists.
var ErrBadCredentials = errors.New("wrong user name or password")

// ErrNotAllowed: the password was right but the account has no VirtoMir role.
var ErrNotAllowed = errors.New("this account is not allowed to use VirtoMir")

// ErrRootLogin: root does not sign in here (-root-login=false).
var ErrRootLogin = errors.New("root cannot sign in to VirtoMir here. Use an account of the group sudo, wheel or libvirt, or start virtomird with -root-login=true")

// Authenticator checks a user name and password.
type Authenticator interface {
	Authenticate(ctx context.Context, user, password string) error
}

const (
	CookieName = "virtomir_session"
	// IdleTimeout ends a session nobody used for a while; MaxAge ends any session.
	// These are the defaults; -session-idle and -session-max change them (SetSessionLimits).
	IdleTimeout = 2 * time.Hour
	MaxAge      = 24 * time.Hour
	// MinSessionLimit is the shortest idle or maximum lifetime accepted: anything shorter
	// signs people out while they read a page.
	MinSessionLimit = time.Minute
)

type session struct {
	user     string
	role     Role
	created  time.Time
	lastSeen time.Time
	// roleChecked is when role was last read from the account (see User).
	roleChecked time.Time
}

// Manager owns sessions and the login rate limit. The zero value is not usable; use New.
type Manager struct {
	authn  Authenticator
	roleOf func(user string) Role
	now    func() time.Time
	// idle and maxAge end sessions (IdleTimeout and MaxAge unless SetSessionLimits changed them).
	idle, maxAge time.Duration
	// noRoot: the local root account cannot sign in (SetRootLogin).
	noRoot bool
	// ext: LDAP and OpenID Connect (nil: local accounts only).
	ext *External
	// twofa: one-time codes after the password (nil: off for everyone).
	twofa *TwoFactor

	mu       sync.Mutex
	sessions map[string]*session
	failures map[string][]time.Time // remote IP → recent failed logins
	pending  map[string]*pendingLogin
}

// pendingLogin is a sign-in whose password was right and that waits for the one-time code.
type pendingLogin struct {
	id       Identity
	expires  time.Time
	attempts int
}

// CodeRequired is Login's answer when the password was right and the account has two-factor
// sign-in: the client sends the code with Pending to CompleteLogin.
type CodeRequired struct{ Pending string }

func (e *CodeRequired) Error() string { return "enter the code from your authenticator app" }

const (
	pendingTTL      = 5 * time.Minute
	pendingAttempts = 5
)

// New returns a manager. roleOf decides each user's role at sign-in (NoAccess refuses).
func New(authn Authenticator, roleOf func(string) Role) *Manager {
	return &Manager{
		authn: authn, roleOf: roleOf, now: time.Now, idle: IdleTimeout, maxAge: MaxAge,
		sessions: map[string]*session{}, failures: map[string][]time.Time{}, pending: map[string]*pendingLogin{},
	}
}

// SetSessionLimits sets how long an unused session lasts (idle) and how long any session
// lasts (max). Both must be at least MinSessionLimit, and idle cannot exceed max.
func (m *Manager) SetSessionLimits(idle, max time.Duration) error {
	switch {
	case idle < MinSessionLimit || max < MinSessionLimit:
		return fmt.Errorf("session lifetimes must be at least %s (idle %s, maximum %s)", MinSessionLimit, idle, max)
	case idle > max:
		return fmt.Errorf("the idle session lifetime (%s) cannot be longer than the maximum (%s)", idle, max)
	}
	m.mu.Lock()
	m.idle, m.maxAge = idle, max
	m.mu.Unlock()
	return nil
}

// SessionLimits returns the idle and maximum session lifetimes in force.
func (m *Manager) SessionLimits() (idle, max time.Duration) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.idle, m.maxAge
}

// expired reports whether s has run out at now (caller holds m.mu).
func (m *Manager) expired(s *session, now time.Time) bool {
	return now.Sub(s.lastSeen) > m.idle || now.Sub(s.created) > m.maxAge
}

// SetTwoFactor enables one-time codes for the accounts that turned them on.
func (m *Manager) SetTwoFactor(t *TwoFactor) { m.twofa = t }

// TwoFactor is the code store (nil when not available).
func (m *Manager) TwoFactor() *TwoFactor { return m.twofa }

// SetRootLogin lets the local root account, and any other with its user ID, sign in or not.
func (m *Manager) SetRootLogin(allowed bool) { m.noRoot = !allowed }

// RootLogin reports whether root can sign in.
func (m *Manager) RootLogin() bool { return !m.noRoot }

// SetExternal adds LDAP / OpenID Connect sign-in (local accounts keep working first).
func (m *Manager) SetExternal(e *External) { m.ext = e }

// External is the external sign-in configuration (nil when not set up).
func (m *Manager) External() *External { return m.ext }

// Login rate limit: after MaxFailures failed attempts from one address within
// FailureWindow, further attempts are refused until the oldest one ages out.
const (
	MaxFailures   = 5
	FailureWindow = 5 * time.Minute
)

// ErrTooManyAttempts means the address is temporarily locked out.
var ErrTooManyAttempts = errors.New("too many failed sign-in attempts, try again in a few minutes")

// Login checks the credentials and returns a new session token.
func (m *Manager) Login(ctx context.Context, remote, name, password string) (string, error) {
	ip := remoteIP(remote)
	if m.lockedOut(ip) {
		return "", ErrTooManyAttempts
	}
	if name == "" || password == "" {
		return "", ErrBadCredentials
	}
	id := Identity{Name: name}
	// Local accounts first (an admin can always get in), then LDAP.
	// root's password is not even looked at when root may not sign in: nothing to guess here.
	var err error
	if m.noRoot && isRoot(name) {
		err = ErrRootLogin
	} else {
		err = m.authn.Authenticate(ctx, name, password)
	}
	if err == nil && !IsExternal(name) {
		id.Role = m.roleOf(name)
	} else if m.ext != nil {
		ext, lerr := m.ext.loginLDAP(ctx, name, password)
		if lerr != nil {
			m.fail(ip)
			if errors.Is(err, ErrRootLogin) {
				return "", err
			}
			if errors.Is(lerr, ErrBadCredentials) || errors.Is(err, ErrBadCredentials) {
				return "", ErrBadCredentials
			}
			return "", lerr
		}
		id = ext
	} else {
		m.fail(ip)
		if errors.Is(err, ErrBadCredentials) || err == nil {
			return "", ErrBadCredentials
		}
		return "", err
	}
	if id.Role == NoAccess {
		m.fail(ip)
		return "", ErrNotAllowed
	}
	m.mu.Lock()
	delete(m.failures, ip)
	m.mu.Unlock()
	if m.twofa.Enabled(id.Name) {
		p := newToken()
		m.mu.Lock()
		now := m.now()
		for k, v := range m.pending {
			if now.After(v.expires) {
				delete(m.pending, k)
			}
		}
		m.pending[p] = &pendingLogin{id: id, expires: now.Add(pendingTTL)}
		m.mu.Unlock()
		return "", &CodeRequired{Pending: p}
	}
	return m.NewSession(id)
}

// CompleteLogin finishes a sign-in that needed a one-time code. Wrong codes count towards the
// address's lockout like wrong passwords, and a pending sign-in dies after a few of them.
func (m *Manager) CompleteLogin(remote, pending, code string) (Identity, string, error) {
	ip := remoteIP(remote)
	if m.lockedOut(ip) {
		return Identity{}, "", ErrTooManyAttempts
	}
	m.mu.Lock()
	p, ok := m.pending[pending]
	if ok && m.now().After(p.expires) {
		delete(m.pending, pending)
		ok = false
	}
	m.mu.Unlock()
	if !ok {
		return Identity{}, "", errors.New("the sign-in expired; enter your password again")
	}
	if err := m.twofa.Verify(p.id.Name, code); err != nil {
		m.fail(ip)
		m.mu.Lock()
		if p.attempts++; p.attempts >= pendingAttempts {
			delete(m.pending, pending)
		}
		m.mu.Unlock()
		return p.id, "", ErrBadCode
	}
	m.mu.Lock()
	delete(m.pending, pending)
	m.mu.Unlock()
	tok, err := m.NewSession(p.id)
	return p.id, tok, err
}

// NewSession starts a session for someone already authenticated (OpenID Connect).
func (m *Manager) NewSession(id Identity) (string, error) {
	if id.Role == NoAccess {
		return "", ErrNotAllowed
	}
	token := newToken()
	now := m.now()
	m.mu.Lock()
	if len(m.sessions) >= sweepAbove {
		m.sweepSessions(now)
	}
	m.sessions[token] = &session{user: id.Name, role: id.Role, created: now, lastSeen: now, roleChecked: now}
	m.mu.Unlock()
	return token, nil
}

// roleCheckEvery is how often a session's role is read again from the account.
const roleCheckEvery = time.Minute

// User returns the session's identity and refreshes its idle timer. The
// role of a local account is its role now, read again every minute: someone taken out of
// the admin group, or whose account is gone, does not stay an administrator until the
// session runs out a day later (API tokens follow their owner's role in the same way).
func (m *Manager) User(token string) (Identity, bool) {
	m.mu.Lock()
	s, ok := m.sessions[token]
	if !ok {
		m.mu.Unlock()
		return Identity{}, false
	}
	now := m.now()
	if m.expired(s, now) {
		delete(m.sessions, token)
		m.mu.Unlock()
		return Identity{}, false
	}
	s.lastSeen = now
	id := Identity{Name: s.user, Role: s.role}
	// Directory and SSO users keep the role of their sign-in (see RoleOf); what a project
	// gives them is decided per request elsewhere.
	recheck := !IsExternal(s.user) && now.Sub(s.roleChecked) >= roleCheckEvery
	if recheck {
		s.roleChecked = now // one request asks, the others go on with the role known
	}
	m.mu.Unlock()
	if !recheck {
		return id, true
	}
	// Outside the lock: reading groups may ask a directory.
	role := m.RoleOf(id.Name)
	m.mu.Lock()
	defer m.mu.Unlock()
	if role == NoAccess {
		delete(m.sessions, token)
		return Identity{}, false
	}
	if cur, ok := m.sessions[token]; ok {
		cur.role = role
	}
	id.Role = role
	return id, true
}

// RoleOf is the user's current role: Linux groups are re-read; LDAP/SSO users keep the role
// of their last sign-in.
func (m *Manager) RoleOf(user string) Role {
	if IsExternal(user) {
		if m.ext == nil {
			return NoAccess
		}
		return m.ext.RoleOf(user)
	}
	return m.roleOf(user)
}

// Valid reports whether the session still exists, without refreshing it (for long streams).
func (m *Manager) Valid(token string) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	s, ok := m.sessions[token]
	if !ok {
		return false
	}
	now := m.now()
	return !m.expired(s, now)
}

func (m *Manager) Logout(token string) {
	m.mu.Lock()
	delete(m.sessions, token)
	m.mu.Unlock()
}

func (m *Manager) lockedOut(ip string) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	recent := m.recentFailures(ip)
	return len(recent) >= MaxFailures
}

func (m *Manager) fail(ip string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.failures[ip] = append(m.recentFailures(ip), m.now())
	// Addresses that never come back are only forgotten here: many of them trying once
	// each must not fill the memory.
	if len(m.failures) > sweepAbove {
		for other := range m.failures {
			m.recentFailures(other)
		}
	}
}

// sweepSessions drops the sessions that have run out (caller holds m.mu). A session is
// otherwise only dropped when its token is used again, and a closed browser never does.
func (m *Manager) sweepSessions(now time.Time) {
	for token, s := range m.sessions {
		if m.expired(s, now) {
			delete(m.sessions, token)
		}
	}
}

func (m *Manager) recentFailures(ip string) []time.Time {
	cutoff := m.now().Add(-FailureWindow)
	kept := m.failures[ip][:0]
	for _, t := range m.failures[ip] {
		if t.After(cutoff) {
			kept = append(kept, t)
		}
	}
	if len(kept) == 0 {
		delete(m.failures, ip)
		return nil
	}
	m.failures[ip] = kept
	return kept
}

// SessionToken returns the session cookie of a request ("" when none).
func SessionToken(r *http.Request) string {
	c, err := r.Cookie(CookieName)
	if err != nil {
		return ""
	}
	return c.Value
}

// SetCookie stores the session in the browser: HttpOnly (no script access) and
// SameSite=Strict (not sent with cross-site requests, which blocks CSRF). The browser
// forgets it when the session's maximum lifetime is over.
func (m *Manager) SetCookie(w http.ResponseWriter, r *http.Request, token string) {
	_, max := m.SessionLimits()
	http.SetCookie(w, &http.Cookie{
		Name: CookieName, Value: token, Path: "/", HttpOnly: true,
		SameSite: http.SameSiteStrictMode, Secure: isHTTPS(r), MaxAge: int(max / time.Second),
	})
}

func ClearCookie(w http.ResponseWriter, r *http.Request) {
	http.SetCookie(w, &http.Cookie{Name: CookieName, Value: "", Path: "/", HttpOnly: true,
		SameSite: http.SameSiteStrictMode, Secure: isHTTPS(r), MaxAge: -1})
}

func isHTTPS(r *http.Request) bool {
	return r.TLS != nil || r.Header.Get("X-Forwarded-Proto") == "https"
}

// remoteIP is what failed sign-ins are counted by: the address, or for IPv6 its /64. One
// IPv6 customer has at least a /64 to pick addresses from, so counting single addresses
// would give them as many guesses as they like.
func remoteIP(addr string) string {
	h := addr
	if host, _, err := net.SplitHostPort(addr); err == nil {
		h = host
	}
	if i := strings.IndexByte(h, '%'); i >= 0 {
		h = h[:i] // the zone of a link-local address
	}
	ip := net.ParseIP(h)
	if ip == nil {
		return h
	}
	if v4 := ip.To4(); v4 != nil {
		return v4.String()
	}
	return ip.Mask(net.CIDRMask(64, 128)).String() + "/64"
}

func newToken() string {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		panic(err) // crypto/rand never fails on supported platforms
	}
	return hex.EncodeToString(b)
}
