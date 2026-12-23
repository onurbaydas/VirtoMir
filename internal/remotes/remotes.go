// Package remotes keeps the other VirtoMir installations machines can be copied to (#61): not
// members of this cluster, but a lab, another site or a customer, each reached with an API
// token over HTTPS. The tokens stay on the host (<state-dir>/remotes.json, 0600).
package remotes

import (
	"context"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/onurbaydas/virtomir/internal/atomicfile"
	"github.com/onurbaydas/virtomir/internal/webaddr"
)

// Secret is what the API shows instead of a stored token; sending it back keeps the token.
const Secret = "••••••••"

// ErrInvalid: a setting that cannot work.
var ErrInvalid = errors.New("invalid")

type invalid string

func (e invalid) Error() string        { return string(e) }
func (e invalid) Is(target error) bool { return target == ErrInvalid }

// Untrusted: the certificate is neither signed by an authority nor pinned; a person compares
// the fingerprint and sends it back.
type Untrusted struct{ Fingerprint string }

func (e *Untrusted) Error() string {
	return "The certificate is not signed by an authority this host trusts. Compare its SHA-256 fingerprint with the one shown on the other VirtoMir: " + e.Fingerprint
}

// Remote is one installation.
type Remote struct {
	Name  string `json:"name"`
	URL   string `json:"url"` // https://host:8420
	Token string `json:"token"`
	// Fingerprint pins a self-signed certificate (SHA-256).
	Fingerprint string `json:"fingerprint,omitempty"`
}

// Store is the list, kept in a file.
type Store struct {
	path string
	mu   sync.Mutex
	list []Remote
}

// Open reads path; a missing file is an empty list.
func Open(path string) (*Store, error) {
	s := &Store{path: path}
	b, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return s, nil
	}
	if err != nil {
		return s, err
	}
	if err := json.Unmarshal(b, &s.list); err != nil {
		s.list = nil
		return s, atomicfile.Quarantine(path, err)
	}
	return s, nil
}

// List returns the installations without their tokens.
func (s *Store) List() []Remote {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := slices.Clone(s.list)
	for i := range out {
		out[i].Token = Secret
	}
	if out == nil {
		out = []Remote{}
	}
	return out
}

// Get returns one with its token.
func (s *Store) Get(name string) (Remote, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	i := slices.IndexFunc(s.list, func(r Remote) bool { return r.Name == name })
	if i < 0 {
		return Remote{}, false
	}
	return s.list[i], true
}

var nameRE = regexp.MustCompile(`^[\p{L}\p{N}][\p{L}\p{N} ._-]{0,62}$`)

// Complete checks r and puts the stored token in where Secret stands. The token only goes
// to the address it was given for.
func (s *Store) Complete(r Remote) (Remote, error) {
	r.Name, r.URL, r.Token = strings.TrimSpace(r.Name), strings.TrimRight(strings.TrimSpace(r.URL), "/"), strings.TrimSpace(r.Token)
	if !nameRE.MatchString(r.Name) {
		return r, invalid("Give the installation a short name (letters, digits, spaces, . _ -).")
	}
	if !strings.Contains(r.URL, "://") {
		r.URL = "https://" + r.URL
	}
	u, err := url.Parse(r.URL)
	if err != nil || u.Scheme != "https" || u.Host == "" || u.User != nil || strings.Trim(u.Path, "/") != "" || u.RawQuery != "" {
		return r, invalid("The address looks like https://virtomir.example.com:8420 (HTTPS only: the token travels with every request).")
	}
	if u.Port() == "" {
		u.Host += ":8420"
	}
	r.URL = "https://" + u.Host
	if r.Token == Secret {
		old, ok := s.Get(r.Name)
		if !ok || old.URL != r.URL {
			return r, invalid("Enter the API token again: the address changed.")
		}
		r.Token = old.Token
	}
	if r.Token == "" {
		return r, invalid("Give an API token of an administrator there (Account → API tokens).")
	}
	return r, nil
}

// Put adds or replaces a completed remote.
func (s *Store) Put(r Remote) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	next := slices.DeleteFunc(slices.Clone(s.list), func(o Remote) bool { return o.Name == r.Name })
	next = append(next, r)
	slices.SortFunc(next, func(a, b Remote) int { return strings.Compare(a.Name, b.Name) })
	return s.save(next)
}

// Delete forgets one; false when there is none by that name.
func (s *Store) Delete(name string) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	next := slices.DeleteFunc(slices.Clone(s.list), func(o Remote) bool { return o.Name == name })
	if len(next) == len(s.list) {
		return false, nil
	}
	return true, s.save(next)
}

func (s *Store) save(next []Remote) error {
	b, err := json.MarshalIndent(next, "", "  ")
	if err != nil {
		return err
	}
	if err := atomicfile.Write(s.path, b, 0o600); err != nil {
		return err
	}
	s.list = next
	return nil
}

func hexOf(s string) string { return strings.ToLower(strings.NewReplacer(":", "", " ", "").Replace(s)) }

func fingerprintOf(c *x509.Certificate) string { return fmt.Sprintf("%x", sha256.Sum256(c.Raw)) }

func (r Remote) client() *http.Client {
	// Go checks the certificate, unless one is pinned: then it has to be exactly that one.
	pinned := r.Fingerprint != ""
	conf := &tls.Config{MinVersion: tls.VersionTLS12, InsecureSkipVerify: pinned}
	if pinned {
		conf.VerifyConnection = func(cs tls.ConnectionState) error {
			if got := fingerprintOf(cs.PeerCertificates[0]); got != hexOf(r.Fingerprint) {
				return &Untrusted{got}
			}
			return nil
		}
	}
	return &http.Client{
		Transport: &http.Transport{Proxy: http.ProxyFromEnvironment, TLSClientConfig: conf, TLSHandshakeTimeout: 10 * time.Second},
		// The token goes to this address only.
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
}

// Do calls the other installation's API and decodes its answer into out (nil: ignored). body
// may be a long stream.
func (r Remote) Do(ctx context.Context, method, path, contentType string, body io.Reader, out any) error {
	base := r.URL
	if err := webaddr.Base(base); err != nil {
		return fmt.Errorf("%s: %w", r.Name, err)
	}
	req, err := http.NewRequestWithContext(ctx, method, base+path, body)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+r.Token)
	req.Header.Set("User-Agent", "VirtoMir")
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	c := r.client()
	defer c.CloseIdleConnections()
	resp, err := c.Do(req)
	if err != nil {
		var u *Untrusted
		if errors.As(err, &u) {
			return u
		}
		var cv *tls.CertificateVerificationError
		if errors.As(err, &cv) && len(cv.UnverifiedCertificates) > 0 {
			return &Untrusted{fingerprintOf(cv.UnverifiedCertificates[0])}
		}
		var ue *url.Error
		if errors.As(err, &ue) {
			err = ue.Err
		}
		return fmt.Errorf("%s: %w", r.Name, err)
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 16<<20))
	if resp.StatusCode >= 300 {
		var e struct{ Error string }
		if json.Unmarshal(raw, &e) != nil || e.Error == "" {
			e.Error = resp.Status
		}
		if resp.StatusCode == http.StatusUnauthorized {
			e.Error = "it does not accept the API token"
		}
		return fmt.Errorf("%s: %s", r.Name, e.Error)
	}
	if err != nil {
		return fmt.Errorf("%s: %w", r.Name, err)
	}
	if out == nil {
		return nil
	}
	if err := json.Unmarshal(raw, out); err != nil {
		return fmt.Errorf("%s did not answer like a VirtoMir", r.Name)
	}
	return nil
}
