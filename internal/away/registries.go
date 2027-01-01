package away

import (
	"cmp"
	"context"
	"encoding/base64"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/onurbaydas/virtomir/internal/imports"
)

// login to a registry; short ones come from a cloud account and end in hours.
type login struct {
	host, user, secret string
	short              bool
	until              time.Time
}

const hub = "docker.io"

var registryHost = regexp.MustCompile(`^[a-z0-9]([a-z0-9.-]*[a-z0-9])?(:[0-9]{1,5})?$`)

// registry is the host part of an image name as engines.NormalizeRef writes it.
func registry(h string) string {
	h = strings.ToLower(strings.TrimSpace(h))
	h = strings.TrimPrefix(strings.TrimPrefix(h, "https://"), "http://")
	h, _, _ = strings.Cut(h, "/")
	if h == "" || h == "index.docker.io" || h == "registry-1.docker.io" || h == "hub.docker.com" || h == "registry.hub.docker.com" {
		return hub
	}
	return h
}

// dockerHost is what Kubernetes calls a registry in a pull secret.
func dockerHost(h string) string {
	if h == hub {
		return "https://index.docker.io/v1/"
	}
	return h
}

// Registries that are signed in to, without the secrets.
func (s *Service) Registries() []Registry {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := []Registry{}
	for _, r := range s.k.Registries {
		out = append(out, Registry{Host: r.Host, User: r.User})
	}
	slices.SortFunc(out, func(a, b Registry) int { return cmp.Compare(a.Host, b.Host) })
	return out
}

// PutRegistry saves a sign-in that works.
func (s *Service) PutRegistry(ctx context.Context, r Registry) error {
	r.Host, r.User, r.Secret = registry(r.Host), strings.TrimSpace(r.User), strings.TrimSpace(r.Secret)
	if !registryHost.MatchString(r.Host) {
		return invalidf("a registry is a host like ghcr.io or registry.example.com:5000")
	}
	if r.User == "" || r.Secret == "" {
		return invalidf("fill in the user name and the password or access token")
	}
	if err := s.tryLogin(ctx, r); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.change(func(k *kept) error {
		k.Registries = slices.DeleteFunc(k.Registries, func(o Registry) bool { return o.Host == r.Host })
		k.Registries = append(k.Registries, r)
		return nil
	})
}

// DeleteRegistry forgets a sign-in.
func (s *Service) DeleteRegistry(host string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.change(func(k *kept) error {
		n := len(k.Registries)
		if k.Registries = slices.DeleteFunc(k.Registries, func(o Registry) bool { return o.Host == host }); len(k.Registries) == n {
			return missingf("there is no sign-in to %s", host)
		}
		return nil
	})
}

var challenge = regexp.MustCompile(`([a-z_]+)="([^"]*)"`)

// tryLogin signs in to a registry the way engines do.
func (s *Service) tryLogin(ctx context.Context, r Registry) error {
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	c := &http.Client{Transport: s.Transport, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	host := r.Host
	if host == hub {
		host = "registry-1.docker.io"
	}
	get := func(address, bearer string, basic bool) (*http.Response, error) {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, address, nil)
		if err != nil {
			return nil, invalidf("%s is not an address", r.Host)
		}
		if bearer != "" {
			req.Header.Set("Authorization", "Bearer "+bearer)
		}
		if basic {
			req.SetBasicAuth(r.User, r.Secret)
		}
		res, err := c.Do(req)
		if err != nil {
			return nil, refusedf("%s does not answer over https: %v", r.Host, err)
		}
		return res, nil
	}
	base := "https://" + host + "/v2/"
	res, err := get(base, "", false)
	if err != nil {
		return err
	}
	res.Body.Close()
	if res.StatusCode == http.StatusOK {
		return refusedf("%s lets everybody in; it needs no sign-in", r.Host)
	}
	how := res.Header.Get("WWW-Authenticate")
	if res.StatusCode != http.StatusUnauthorized || how == "" {
		return refusedf("%s does not answer like a registry (%s)", r.Host, res.Status)
	}
	wrong := refusedf("%s does not accept this user name and password", r.Host)
	if strings.HasPrefix(strings.ToLower(how), "basic") {
		if res, err = get(base, "", true); err != nil {
			return err
		}
		res.Body.Close()
		if res.StatusCode != http.StatusOK {
			return wrong
		}
		return nil
	}
	p := map[string]string{}
	for _, m := range challenge.FindAllStringSubmatch(how, -1) {
		p[m[1]] = m[2]
	}
	realm, err := url.Parse(p["realm"])
	if err != nil || realm.Scheme != "https" || realm.Host == "" {
		return refusedf("%s asks for a sign-in VirtoMir does not know", r.Host)
	}
	q := realm.Query()
	if p["service"] != "" {
		q.Set("service", p["service"])
	}
	q.Set("account", r.User)
	realm.RawQuery = q.Encode()
	if res, err = get(realm.String(), "", true); err != nil {
		return err
	}
	defer res.Body.Close()
	var t struct {
		Token  string `json:"token"`
		Access string `json:"access_token"`
	}
	if res.StatusCode != http.StatusOK || decode(res.Body, &t) != nil {
		return wrong
	}
	again, err := get(base, cmp.Or(t.Token, t.Access), false)
	if err != nil {
		return err
	}
	_, _ = io.Copy(io.Discard, io.LimitReader(again.Body, 1<<16))
	again.Body.Close()
	if again.StatusCode == http.StatusUnauthorized {
		return wrong
	}
	return nil
}

// Login is the sign-in for an image, or for a registry; an empty user is none.
func (s *Service) Login(ctx context.Context, ref string) (user, secret string) {
	host, _, _ := strings.Cut(ref, "/")
	l := s.loginOf(ctx, registry(host))
	return l.user, l.secret
}

var ecr = regexp.MustCompile(`^[0-9]{12}\.dkr\.ecr\.([a-z0-9-]+)\.amazonaws\.com(\.cn)?$`)

// loginOf a registry: what was saved, or what a cloud account gives for its own registries.
// Without one the image may still be public, so nothing here is an error.
func (s *Service) loginOf(ctx context.Context, host string) login {
	s.mu.Lock()
	for _, r := range s.k.Registries {
		if r.Host == host {
			s.mu.Unlock()
			return login{host: host, user: r.User, secret: r.Secret}
		}
	}
	l, ok := s.logins[host]
	s.mu.Unlock()
	if ok && time.Now().Before(l.until) {
		return l
	}
	kind := ""
	region := ecr.FindStringSubmatch(host)
	switch {
	case region != nil:
		kind = imports.AWS
	case strings.HasSuffix(host, "-docker.pkg.dev"):
		kind = imports.Google
	case strings.HasSuffix(host, ".azurecr.io"):
		kind = imports.Azure
	default:
		return login{}
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	for _, a := range s.accounts.List() {
		if a.Kind != kind {
			continue
		}
		full, ok := s.accounts.Get(a.Name)
		if !ok {
			continue
		}
		l, err := s.cloudLogin(ctx, full, host, region)
		if err != nil {
			continue // another account may have it
		}
		s.mu.Lock()
		s.logins[host] = l
		s.mu.Unlock()
		return l
	}
	return login{}
}

func (s *Service) cloudLogin(ctx context.Context, a imports.Cloud, host string, region []string) (login, error) {
	l := login{host: host, short: true, until: time.Now().Add(30 * time.Minute)}
	cs, err := imports.DialCloud(a, s.Transport)
	if err != nil {
		return l, err
	}
	defer cs.Close()
	switch a.Kind {
	case imports.Azure: // a registry takes the account itself
		l.user, l.secret = a.ID, strings.TrimSpace(a.Secret)
		return l, s.tryLogin(ctx, Registry{host, l.user, l.secret})
	case imports.Google:
		l.user = "oauth2accesstoken"
		l.secret, err = cs.Token(ctx)
		return l, err
	}
	var got struct {
		AuthorizationData []struct{ AuthorizationToken, ProxyEndpoint string }
	}
	if err := cs.AWS(ctx, region[1], "ecr", http.MethodPost, "/", "AmazonEC2ContainerRegistry_V20150921.GetAuthorizationToken", map[string]any{}, &got); err != nil {
		return l, err
	}
	for _, d := range got.AuthorizationData {
		raw, err := base64.StdEncoding.DecodeString(d.AuthorizationToken)
		user, secret, ok := strings.Cut(string(raw), ":")
		if err == nil && ok && strings.TrimPrefix(d.ProxyEndpoint, "https://") == host {
			l.user, l.secret = user, secret
			return l, nil
		}
	}
	return l, fmt.Errorf("%s belongs to another account", host)
}
