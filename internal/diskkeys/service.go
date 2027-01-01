package diskkeys

import (
	"bytes"
	"cmp"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"

	"github.com/onurbaydas/virtomir/internal/kmip"
	"github.com/onurbaydas/virtomir/internal/webaddr"
)

// Kinds of key services.
const (
	Builtin = "builtin" // the sealed file of this store
	Transit = "transit" // Vault or OpenBao wraps the key; only the wrapped form is kept here
	KV      = "kv"      // Vault or OpenBao keeps the key (KV version 2)
	KMIP    = "kmip"    // a KMIP 1.4 key server keeps the key
)

// BuiltinID is the service that always exists.
const BuiltinID = "builtin"

// Service is where keys are kept.
type Service struct {
	ID      string `json:"id"`
	Name    string `json:"name"`
	Kind    string `json:"kind"`
	Address string `json:"address,omitempty"` // https://vault:8200, or host:port for KMIP
	// Vault: the namespace (Enterprise, OpenBao), the engine's mount and the transit key.
	Namespace string `json:"namespace,omitempty"`
	Mount     string `json:"mount,omitempty"`
	KeyName   string `json:"keyName,omitempty"`
	// Sign-in: a token, or an AppRole.
	Token    string `json:"token,omitempty"`
	RoleID   string `json:"roleId,omitempty"`
	SecretID string `json:"secretId,omitempty"`
	// PEM: the CA of the server ("" for the system's), and the client certificate KMIP needs.
	CACert     string `json:"caCert,omitempty"`
	ClientCert string `json:"clientCert,omitempty"`
	ClientKey  string `json:"clientKey,omitempty"`

	Version int  `json:"version"`
	Deleted bool `json:"deleted,omitempty"`
}

// Public is the service without its secrets.
func (s Service) Public() Service {
	s.Token, s.SecretID, s.ClientKey = "", "", ""
	return s
}

var (
	mountRE = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]*(/[A-Za-z0-9][A-Za-z0-9_-]*)*$`)
	nameRE  = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]{0,99}$`)
)

func (s *Service) check() error {
	s.Name, s.Address = strings.TrimSpace(s.Name), strings.TrimRight(strings.TrimSpace(s.Address), "/")
	if s.Name == "" || len(s.Name) > 80 {
		return invalidf("give the key service a name of at most 80 characters")
	}
	if _, err := s.tls(); err != nil {
		return err
	}
	switch s.Kind {
	case Transit, KV:
		s.Mount = cmp.Or(strings.Trim(s.Mount, "/"), map[string]string{Transit: "transit", KV: "secret"}[s.Kind])
		if err := webaddr.Base(s.Address); err != nil {
			return invalidf("%v", err)
		}
		if !strings.HasPrefix(strings.ToLower(s.Address), "https://") && !loopback(s.Address) {
			return invalidf("the key service must be reached over https: keys would cross the network readable")
		}
		if s.Kind == Transit {
			s.KeyName = cmp.Or(s.KeyName, "virtomir")
			if !nameRE.MatchString(s.KeyName) {
				return invalidf("%q is not the name of a transit key", s.KeyName)
			}
		}
		if !mountRE.MatchString(s.Mount) || s.Namespace != "" && !mountRE.MatchString(strings.Trim(s.Namespace, "/")) {
			return invalidf("the mount or the namespace has characters that are not allowed")
		}
		if strings.ContainsAny(s.Token, " \r\n\t") || s.Token == "" && (s.RoleID == "" || s.SecretID == "") {
			return invalidf("sign in with a token, or with the role ID and secret ID of an AppRole")
		}
	case KMIP:
		if _, port, err := net.SplitHostPort(s.Address); err != nil || port == "" {
			if s.Address == "" || strings.ContainsAny(s.Address, "/ @") {
				return invalidf("the address of a KMIP server looks like kms.example.com:5696")
			}
			s.Address = net.JoinHostPort(strings.Trim(s.Address, "[]"), "5696")
		}
		if s.CACert == "" || s.ClientCert == "" || s.ClientKey == "" {
			return invalidf("KMIP needs the server's CA certificate, a client certificate and its private key (PEM)")
		}
	default:
		return invalidf("a key service is transit, kv or kmip")
	}
	return nil
}

func loopback(addr string) bool {
	u, err := url.Parse(addr)
	if err != nil {
		return false
	}
	ip := net.ParseIP(u.Hostname())
	return u.Hostname() == "localhost" || ip != nil && ip.IsLoopback()
}

func (s Service) tls() (*tls.Config, error) {
	c := &tls.Config{MinVersion: tls.VersionTLS12}
	if s.CACert != "" {
		c.RootCAs = x509.NewCertPool()
		if !c.RootCAs.AppendCertsFromPEM([]byte(s.CACert)) {
			return nil, invalidf("the CA certificate is not PEM")
		}
	}
	if s.ClientCert != "" || s.ClientKey != "" {
		pair, err := tls.X509KeyPair([]byte(s.ClientCert), []byte(s.ClientKey))
		if err != nil {
			return nil, invalidf("the client certificate and its key do not fit together: %v", err)
		}
		c.Certificates = []tls.Certificate{pair}
	}
	return c, nil
}

// keeper is what a service does with one key.
type keeper interface {
	// put stores secret for key id and returns what finds it again.
	put(ctx context.Context, id string, secret []byte) (Material, error)
	get(ctx context.Context, m Material) ([]byte, error)
	drop(ctx context.Context, m Material) error
	// test tells who answers.
	test(ctx context.Context) (string, error)
}

func (s Service) keeper() (keeper, error) {
	switch s.Kind {
	case Builtin:
		return local{}, nil
	case KMIP:
		c, err := s.tls()
		if err != nil {
			return nil, err
		}
		return kmipKeeper{s, &kmip.Client{Address: s.Address, TLS: c}}, nil
	case Transit, KV:
		c, err := s.tls()
		if err != nil {
			return nil, err
		}
		v := &vault{s: s, http: &http.Client{Timeout: 15 * time.Second, Transport: &http.Transport{TLSClientConfig: c, Proxy: http.ProxyFromEnvironment, DisableKeepAlives: true},
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}}
		if s.Kind == Transit {
			return transitKeeper{v}, nil
		}
		return kvKeeper{v}, nil
	}
	return nil, invalidf("a key service is transit, kv or kmip")
}

type local struct{}

func (local) put(_ context.Context, _ string, secret []byte) (Material, error) {
	return Material{Service: BuiltinID, Secret: secret}, nil
}

func (local) get(_ context.Context, m Material) ([]byte, error) {
	if len(m.Secret) == 0 {
		return nil, &Refusal{"the built-in store does not have this key"}
	}
	return m.Secret, nil
}
func (local) drop(context.Context, Material) error { return nil }
func (local) test(context.Context) (string, error) { return "built-in store", nil }

type kmipKeeper struct {
	s Service
	c *kmip.Client
}

func (k kmipKeeper) wrap(err error) error {
	var e *kmip.Error
	if err == nil || errors.As(err, &e) {
		if err != nil {
			return &Refusal{e.Error()}
		}
		return nil
	}
	return &AwayError{k.s.Name, err}
}

func (k kmipKeeper) put(ctx context.Context, id string, secret []byte) (Material, error) {
	ref, err := k.c.Register(ctx, "virtomir-"+id+"-"+time.Now().UTC().Format("20060102T150405"), secret)
	return Material{Service: k.s.ID, Ref: ref}, k.wrap(err)
}

func (k kmipKeeper) get(ctx context.Context, m Material) ([]byte, error) {
	b, err := k.c.Get(ctx, m.Ref)
	return b, k.wrap(err)
}
func (k kmipKeeper) drop(ctx context.Context, m Material) error {
	return k.wrap(k.c.Destroy(ctx, m.Ref))
}
func (k kmipKeeper) test(ctx context.Context) (string, error) {
	v, err := k.c.Vendor(ctx)
	return v, k.wrap(err)
}

// vault speaks the HTTP API HashiCorp Vault and OpenBao share.
type vault struct {
	s    Service
	http *http.Client
}

func (v *vault) call(ctx context.Context, method, path string, in, out any) error {
	token := v.s.Token
	if token == "" {
		var a struct {
			Auth struct {
				Token string `json:"client_token"`
			} `json:"auth"`
		}
		if err := v.send(ctx, "", http.MethodPost, "auth/approle/login", map[string]string{"role_id": v.s.RoleID, "secret_id": v.s.SecretID}, &a); err != nil {
			return err
		}
		token = a.Auth.Token
	}
	return v.send(ctx, token, method, path, in, out)
}

func (v *vault) send(ctx context.Context, token, method, path string, in, out any) error {
	if err := webaddr.Base(v.s.Address); err != nil {
		return err
	}
	var body io.Reader
	if in != nil {
		raw, err := json.Marshal(in)
		if err != nil {
			return err
		}
		body = bytes.NewReader(raw)
	}
	req, err := http.NewRequestWithContext(ctx, method, v.s.Address+"/v1/"+path, body)
	if err != nil {
		return err
	}
	if token != "" {
		req.Header.Set("X-Vault-Token", token)
	}
	req.Header.Set("X-Vault-Request", "true")
	if v.s.Namespace != "" {
		req.Header.Set("X-Vault-Namespace", v.s.Namespace)
	}
	res, err := v.http.Do(req)
	if err != nil {
		return &AwayError{v.s.Name, err}
	}
	defer res.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(res.Body, 1<<20))
	if err != nil {
		return &AwayError{v.s.Name, err}
	}
	if res.StatusCode >= 300 {
		var e struct {
			Errors []string `json:"errors"`
		}
		_ = json.Unmarshal(raw, &e)
		msg := strings.Join(e.Errors, "; ")
		switch {
		case res.StatusCode == http.StatusServiceUnavailable: // sealed
			return &AwayError{v.s.Name, errors.New(cmp.Or(msg, "it is sealed or in maintenance"))}
		case res.StatusCode >= 500, res.StatusCode == http.StatusTooManyRequests, res.StatusCode < 400:
			return &AwayError{v.s.Name, fmt.Errorf("it answered %s %s", res.Status, msg)}
		case res.StatusCode == http.StatusForbidden:
			return &Refusal{v.s.Name + " refused: the token may not do this, or has expired"}
		case res.StatusCode == http.StatusNotFound:
			return &Refusal{v.s.Name + " does not know this key or mount " + msg}
		}
		return &Refusal{v.s.Name + " refused: " + cmp.Or(msg, res.Status)}
	}
	if out == nil || len(raw) == 0 {
		return nil
	}
	if err := json.Unmarshal(raw, out); err != nil {
		return &AwayError{v.s.Name, errors.New("its answer is not what Vault answers")}
	}
	return nil
}

func (v *vault) test(ctx context.Context) (string, error) {
	var out struct {
		Data struct {
			DisplayName string `json:"display_name"`
		} `json:"data"`
	}
	err := v.call(ctx, http.MethodGet, "auth/token/lookup-self", nil, &out)
	return out.Data.DisplayName, err
}

// renew keeps a token that can be renewed from running out.
func (v *vault) renew(ctx context.Context) error {
	if v.s.Token == "" {
		return nil
	}
	return v.call(ctx, http.MethodPost, "auth/token/renew-self", map[string]string{}, nil)
}

type transitKeeper struct{ *vault }

type transitData struct {
	Data struct {
		Ciphertext string `json:"ciphertext"`
		Plaintext  string `json:"plaintext"`
	} `json:"data"`
}

func (v transitKeeper) put(ctx context.Context, _ string, secret []byte) (Material, error) {
	var out transitData
	err := v.call(ctx, http.MethodPost, v.s.Mount+"/encrypt/"+v.s.KeyName, map[string]string{"plaintext": base64.StdEncoding.EncodeToString(secret)}, &out)
	if err == nil && out.Data.Ciphertext == "" {
		err = &AwayError{v.s.Name, errors.New("its answer has no ciphertext")}
	}
	return Material{Service: v.s.ID, Ref: out.Data.Ciphertext}, err
}

func (v transitKeeper) get(ctx context.Context, m Material) ([]byte, error) {
	var out transitData
	if err := v.call(ctx, http.MethodPost, v.s.Mount+"/decrypt/"+v.s.KeyName, map[string]string{"ciphertext": m.Ref}, &out); err != nil {
		return nil, err
	}
	b, err := base64.StdEncoding.DecodeString(out.Data.Plaintext)
	if err != nil || len(b) == 0 {
		return nil, &AwayError{v.s.Name, errors.New("its answer has no key")}
	}
	return b, nil
}

// drop: the wrapped key is nowhere but here, so forgetting it is enough.
func (v transitKeeper) drop(context.Context, Material) error { return nil }

func (v transitKeeper) test(ctx context.Context) (string, error) {
	who, err := v.vault.test(ctx)
	if err != nil {
		return "", err
	}
	m, err := v.put(ctx, "", []byte("test")) // also makes the transit key when the policy allows it
	if err != nil {
		return "", err
	}
	if b, err := v.get(ctx, m); err != nil || string(b) != "test" {
		return "", errors.Join(&Refusal{v.s.Name + " wraps keys but does not unwrap them"}, err)
	}
	return who, nil
}

// rotate makes a new version of the transit key.
func (v transitKeeper) rotate(ctx context.Context) error {
	return v.call(ctx, http.MethodPost, v.s.Mount+"/keys/"+v.s.KeyName+"/rotate", map[string]string{}, nil)
}

func (v transitKeeper) rewrap(ctx context.Context, m Material) (Material, error) {
	var out transitData
	err := v.call(ctx, http.MethodPost, v.s.Mount+"/rewrap/"+v.s.KeyName, map[string]string{"ciphertext": m.Ref}, &out)
	if err == nil && out.Data.Ciphertext == "" {
		err = &AwayError{v.s.Name, errors.New("its answer has no ciphertext")}
	}
	if err != nil {
		return m, err
	}
	m.Ref = out.Data.Ciphertext
	return m, nil
}

type kvKeeper struct{ *vault }

func (v kvKeeper) put(ctx context.Context, id string, secret []byte) (Material, error) {
	ref := "virtomir/" + id + "-" + time.Now().UTC().Format("20060102T150405.000000")
	err := v.call(ctx, http.MethodPost, v.s.Mount+"/data/"+ref, map[string]any{"options": map[string]int{"cas": 0}, "data": map[string]string{"passphrase": string(secret)}}, nil)
	return Material{Service: v.s.ID, Ref: ref}, err
}

func (v kvKeeper) get(ctx context.Context, m Material) ([]byte, error) {
	var out struct {
		Data struct {
			Data struct {
				Passphrase string `json:"passphrase"`
			} `json:"data"`
		} `json:"data"`
	}
	if err := v.call(ctx, http.MethodGet, v.s.Mount+"/data/"+m.Ref, nil, &out); err != nil {
		return nil, err
	}
	if out.Data.Data.Passphrase == "" {
		return nil, &Refusal{v.s.Name + " has no key at " + m.Ref}
	}
	return []byte(out.Data.Data.Passphrase), nil
}

func (v kvKeeper) drop(ctx context.Context, m Material) error {
	return v.call(ctx, http.MethodDelete, v.s.Mount+"/metadata/"+m.Ref, nil, nil)
}
