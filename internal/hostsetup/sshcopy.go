package hostsetup

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"golang.org/x/crypto/ssh"
	"golang.org/x/crypto/ssh/knownhosts"
)

// ErrPassword marks a password the target did not accept.
var ErrPassword = errors.New("password not accepted")

// CopyKey signs in to host as root with password, once, and adds key to root's
// authorized_keys there (what ssh-copy-id does). The password is used for this one sign-in
// and kept nowhere. A host whose SSH identity is already in root's known_hosts must still
// present it: a changed one is refused.
func (s *Setup) CopyKey(ctx context.Context, host, password, key string) error {
	return s.CopyKeyAs(ctx, SSHTarget{User: "root", Host: host}, password, key)
}

// SSHTarget is a host to put a key on.
type SSHTarget struct {
	User string
	Host string // host or host:port
	// Command adds the key where a POSIX shell cannot; empty: authorized_keys of User.
	Command string
}

// CopyKeyAs is CopyKey for any user, and for hosts without a POSIX shell.
func (s *Setup) CopyKeyAs(ctx context.Context, to SSHTarget, password, key string) error {
	host := to.Host
	key = strings.TrimSpace(key)
	if !pubKeyRE.MatchString(key) {
		return fmt.Errorf("%w: that is not an SSH public key", ErrInvalid)
	}
	if password == "" {
		return fmt.Errorf("%w: the password is empty", ErrInvalid)
	}
	check, err := s.hostKeyCheck()
	if err != nil {
		return err
	}
	answer := func(_, _ string, qs []string, _ []bool) ([]string, error) {
		out := make([]string, len(qs))
		for i := range qs {
			out[i] = password
		}
		return out, nil
	}
	addr := host
	if _, _, err := net.SplitHostPort(host); err != nil {
		addr = net.JoinHostPort(host, "22")
	}
	// The password method first, keyboard-interactive (PAM) on a fresh connection after: some
	// servers answer the second method in a way the client takes for a broken handshake.
	var client *ssh.Client
	for _, auth := range []ssh.AuthMethod{ssh.Password(password), ssh.KeyboardInteractive(answer)} {
		client, err = signIn(ctx, addr, &ssh.ClientConfig{User: to.User, Auth: []ssh.AuthMethod{auth}, HostKeyCallback: check, HostKeyAlgorithms: s.hostKeyAlgorithms(addr), Timeout: 15 * time.Second})
		var mismatch *knownhosts.KeyError
		switch {
		case err == nil:
		case errors.As(err, &mismatch) && len(mismatch.Want) > 0:
			return fmt.Errorf("%w: %s presents a different SSH identity than the one this host knows; someone may be in between", ErrInvalid, host)
		case errors.Is(err, errDial):
			return fmt.Errorf("cannot reach %s over SSH: %w", host, err)
		default:
			continue
		}
		break
	}
	if client == nil {
		return fmt.Errorf("%w: %s did not accept %s's password (or does not let %[3]s sign in with one)", ErrPassword, host, to.User)
	}
	defer client.Close()
	sess, err := client.NewSession()
	if err != nil {
		return err
	}
	defer sess.Close()
	// key matches pubKeyRE (no quotes, no shell characters), so single quotes are safe.
	cmd := "umask 077; mkdir -p ~/.ssh && touch ~/.ssh/authorized_keys && " +
		"(grep -qF '" + strings.Fields(key)[1] + "' ~/.ssh/authorized_keys || echo '" + key + "' >> ~/.ssh/authorized_keys) && " +
		"(command -v restorecon >/dev/null && restorecon -R ~/.ssh || true)"
	if to.Command != "" {
		cmd = to.Command
	}
	if out, err := sess.CombinedOutput(cmd); err != nil {
		return fmt.Errorf("add the key on %s: %s", host, lastLines(strings.TrimSpace(string(out))+" "+err.Error(), 3))
	}
	return nil
}

const knownHosts = "/root/.ssh/known_hosts"

// ErrChanged marks a host whose SSH identity is not the one this host knows.
var ErrChanged = errors.New("the SSH identity changed")

// HostKey asks host for its SSH identity and says whether root knows it already. Nothing signs
// in. fingerprint is what ssh-keygen -l prints.
func (s *Setup) HostKey(ctx context.Context, host string) (fingerprint string, known bool, err error) {
	key, addr, err := s.hostKey(ctx, host)
	if err != nil {
		return "", false, err
	}
	known, err = s.knows(addr, key)
	return ssh.FingerprintSHA256(key), known, err
}

// Trust writes host's identity into root's known_hosts when it is the one with fingerprint.
func (s *Setup) Trust(ctx context.Context, host, fingerprint string) error {
	key, addr, err := s.hostKey(ctx, host)
	if err != nil {
		return err
	}
	if known, err := s.knows(addr, key); known || err != nil {
		return err
	}
	if ssh.FingerprintSHA256(key) != fingerprint {
		return fmt.Errorf("%w: %s now presents another SSH identity than the one that was confirmed; someone may be in between", ErrInvalid, host)
	}
	p := s.path(knownHosts)
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		return err
	}
	old, err := os.ReadFile(p)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	line := knownhosts.Line([]string{knownhosts.Normalize(addr)}, key) + "\n"
	if len(old) > 0 && old[len(old)-1] != '\n' {
		line = "\n" + line
	}
	f, err := os.OpenFile(p, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	_, err = f.WriteString(line)
	return errors.Join(err, f.Close())
}

// KnownKeys are the fingerprints known_hosts has for addr (host:port).
func (s *Setup) KnownKeys(addr string) []string {
	check, err := knownhosts.New(s.path(knownHosts))
	if err != nil {
		return nil
	}
	var ke *knownhosts.KeyError
	if !errors.As(check(addr, &net.TCPAddr{}, noKey{}), &ke) {
		return nil
	}
	var l []string
	for _, k := range ke.Want {
		l = append(l, ssh.FingerprintSHA256(k.Key))
	}
	return l
}

// ClientConfig signs user in to addr (host:port) with root's key; the host must present the
// identity that is known.
func (s *Setup) ClientConfig(addr, user string) (*ssh.ClientConfig, error) {
	raw, err := os.ReadFile(s.path(keyFile))
	if err != nil {
		return nil, fmt.Errorf("read root's SSH key: %w", err)
	}
	key, err := ssh.ParsePrivateKey(raw)
	if err != nil {
		return nil, fmt.Errorf("read root's SSH key: %w", err)
	}
	check, err := knownhosts.New(s.path(knownHosts))
	if err != nil {
		return nil, fmt.Errorf("read root's known_hosts: %w", err)
	}
	return &ssh.ClientConfig{User: user, Auth: []ssh.AuthMethod{ssh.PublicKeys(key)}, Timeout: 15 * time.Second, HostKeyAlgorithms: s.hostKeyAlgorithms(addr),
		HostKeyCallback: func(host string, remote net.Addr, k ssh.PublicKey) error {
			err := check(host, remote, k)
			var ke *knownhosts.KeyError
			if errors.As(err, &ke) {
				return fmt.Errorf("%w: %s presents a different SSH identity than the one that was confirmed; if it was reinstalled, add it again", ErrChanged, addr)
			}
			return err
		}}, nil
}

func (s *Setup) knows(addr string, key ssh.PublicKey) (bool, error) {
	p := s.path(knownHosts)
	if !fileExists(p) {
		return false, nil
	}
	check, err := knownhosts.New(p)
	if err != nil {
		return false, fmt.Errorf("read root's known_hosts: %w", err)
	}
	err = check(addr, &net.TCPAddr{}, key)
	var ke *knownhosts.KeyError
	if errors.As(err, &ke) {
		if len(ke.Want) == 0 {
			return false, nil
		}
		for _, w := range ke.Want { // known by a key of another type: ssh would ask for that one
			if w.Key.Type() == key.Type() {
				return false, fmt.Errorf("%w: %w: %s presents a different SSH identity than the one this host knows; someone may be in between", ErrInvalid, ErrChanged, addr)
			}
		}
		return false, nil
	}
	return err == nil, err
}

// errSeen ends a handshake once the host has shown its key: nobody has accepted that key yet,
// so nothing goes further, not even a user name.
var errSeen = errors.New("only the SSH identity was asked for")

func (s *Setup) hostKey(ctx context.Context, host string) (key ssh.PublicKey, addr string, err error) {
	addr = host
	if _, _, err := net.SplitHostPort(host); err != nil {
		addr = net.JoinHostPort(strings.Trim(host, "[]"), "22")
	}
	c, err := signIn(ctx, addr, &ssh.ClientConfig{User: "virtomir", Timeout: 15 * time.Second,
		HostKeyAlgorithms: s.hostKeyAlgorithms(addr),
		HostKeyCallback:   func(_ string, _ net.Addr, k ssh.PublicKey) error { key = k; return errSeen }})
	if err == nil {
		c.Close()
	}
	if key != nil {
		return key, addr, nil
	}
	return nil, addr, fmt.Errorf("cannot reach %s over SSH: %w", host, err)
}

// hostKeyAlgorithms is what to ask addr for: the kinds of key it is known by first, as ssh
// does (a server has several, and another one than the known would look like a changed host),
// then the order OpenSSH prefers.
func (s *Setup) hostKeyAlgorithms(addr string) []string {
	all := []string{ssh.KeyAlgoED25519, ssh.KeyAlgoECDSA256, ssh.KeyAlgoECDSA384, ssh.KeyAlgoECDSA521, ssh.KeyAlgoRSASHA512, ssh.KeyAlgoRSASHA256}
	check, err := knownhosts.New(s.path(knownHosts))
	if err != nil {
		return all
	}
	var ke *knownhosts.KeyError
	if !errors.As(check(addr, &net.TCPAddr{}, noKey{}), &ke) {
		return all
	}
	var first, rest []string
	for _, a := range all {
		if slices.ContainsFunc(ke.Want, func(w knownhosts.KnownKey) bool {
			return w.Key.Type() == a || w.Key.Type() == ssh.KeyAlgoRSA && strings.HasPrefix(a, "rsa-")
		}) {
			first = append(first, a)
		} else {
			rest = append(rest, a)
		}
	}
	return append(first, rest...)
}

// noKey is nobody's key: known_hosts answers it with the keys it has.
type noKey struct{}

func (noKey) Type() string                        { return "none" }
func (noKey) Marshal() []byte                     { return []byte("none") }
func (noKey) Verify([]byte, *ssh.Signature) error { return errors.New("not a key") }

var errDial = errors.New("unreachable")

// signIn opens an SSH connection to addr; a connection that cannot be made wraps errDial.
func signIn(ctx context.Context, addr string, cfg *ssh.ClientConfig) (*ssh.Client, error) {
	var d net.Dialer
	conn, err := d.DialContext(ctx, "tcp", addr)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", errDial, err)
	}
	if dl, ok := ctx.Deadline(); ok {
		_ = conn.SetDeadline(dl)
	}
	c, chans, reqs, err := ssh.NewClientConn(conn, addr, cfg)
	if err != nil {
		conn.Close()
		return nil, err
	}
	return ssh.NewClient(c, chans, reqs), nil
}

// hostKeyCheck accepts a host it has not met (the ssh that follows records it) and refuses
// one whose identity changed.
func (s *Setup) hostKeyCheck() (ssh.HostKeyCallback, error) {
	p := s.path(knownHosts)
	if !fileExists(p) {
		return ssh.InsecureIgnoreHostKey(), nil
	}
	known, err := knownhosts.New(p)
	if err != nil {
		return nil, fmt.Errorf("read root's known_hosts: %w", err)
	}
	return func(host string, remote net.Addr, key ssh.PublicKey) error {
		err := known(host, remote, key)
		var ke *knownhosts.KeyError
		if errors.As(err, &ke) && len(ke.Want) == 0 {
			return nil // never met: trust it now, like StrictHostKeyChecking=accept-new
		}
		return err
	}, nil
}
