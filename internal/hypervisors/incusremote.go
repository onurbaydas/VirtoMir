package hypervisors

// An Incus server on another host. It trusts this host's client certificate after one use of
// the token "incus config trust add" prints there; the token also says where the server is and
// which certificate it has, so nothing else has to be typed.

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"errors"
	"math/big"
	"net"
	"net/http"
	"regexp"
	"strings"
	"time"
)

func newRemoteIncus(r Remote, cert, key string) *incus {
	conf := &tls.Config{MinVersion: tls.VersionTLS13, InsecureSkipVerify: r.Fingerprint != "", // it is compared with the token's fingerprint instead
		VerifyConnection: func(s tls.ConnectionState) error {
			sum := sha256.Sum256(s.PeerCertificates[0].Raw)
			if !strings.EqualFold(hex.EncodeToString(sum[:]), r.Fingerprint) {
				return errors.New("the server has another certificate than when it was added; remove it here and add it again if that is right")
			}
			return nil
		}}
	if pair, err := tls.X509KeyPair([]byte(cert), []byte(key)); err == nil {
		conf.Certificates = []tls.Certificate{pair}
	}
	return &incus{id: r.ID(), name: r.Name, address: r.Address, base: "https://" + r.Address, http: &http.Client{Transport: &http.Transport{
		TLSClientConfig: conf, MaxIdleConnsPerHost: 4, TLSHandshakeTimeout: 5 * time.Second, IdleConnTimeout: time.Minute,
		DialContext: (&net.Dialer{Timeout: 5 * time.Second}).DialContext,
	}}}
}

func (h *incus) close() { h.http.CloseIdleConnections() }

func clientCertificate() (cert, key string, err error) {
	k, err := ecdsa.GenerateKey(elliptic.P384(), rand.Reader)
	if err != nil {
		return "", "", err
	}
	serial, err := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 120))
	if err != nil {
		return "", "", err
	}
	t := &x509.Certificate{SerialNumber: serial, Subject: pkix.Name{CommonName: "virtomir"}, NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().AddDate(20, 0, 0),
		KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth}, BasicConstraintsValid: true}
	der, err := x509.CreateCertificate(rand.Reader, t, t, &k.PublicKey, k)
	if err != nil {
		return "", "", err
	}
	raw, err := x509.MarshalPKCS8PrivateKey(k)
	if err != nil {
		return "", "", err
	}
	return string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})), string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: raw})), nil
}

var incusAddressRE = regexp.MustCompile(`^([A-Za-z0-9_]([A-Za-z0-9_.-]{0,252})|\[[0-9a-fA-F:.]+(%[A-Za-z0-9._-]+)?\]):[0-9]{1,5}$`)

type incusToken struct {
	Fingerprint string    `json:"fingerprint"`
	Addresses   []string  `json:"addresses"`
	Secret      string    `json:"secret"`
	Expires     time.Time `json:"expires_at"`
}

func readIncusToken(s string) (incusToken, error) {
	var t incusToken
	raw, err := base64.StdEncoding.DecodeString(strings.TrimSpace(s))
	if err == nil {
		err = json.Unmarshal(raw, &t)
	}
	if err != nil || t.Secret == "" || len(t.Fingerprint) != 64 || len(t.Addresses) == 0 {
		return t, invalidf("this is not a token of Incus; on the other host, run: incus config trust add virtomir")
	}
	if !t.Expires.IsZero() && time.Now().After(t.Expires) {
		return t, invalidf("the token has expired; make a new one: incus config trust add virtomir")
	}
	return t, nil
}

// addIncus has the server trust this host and keeps it.
func (m *Manager) addIncus(ctx context.Context, r Remote) (Info, error) {
	t, err := readIncusToken(r.Token)
	if err != nil {
		return Info{}, err
	}
	if r.Address != "" { // where the token's addresses cannot be reached from here
		if _, _, err := net.SplitHostPort(r.Address); err != nil {
			r.Address = net.JoinHostPort(strings.Trim(r.Address, "[]"), "8443")
		}
		if strings.ContainsAny(r.Address, "/?#@ \\") {
			return Info{}, invalidf("the address must look like incus-01.example.com:8443")
		}
		t.Addresses = []string{r.Address}
	}
	if _, err := m.Get(r.ID()); err == nil {
		return Info{}, refusedf("there is already a host called %s", r.Name)
	}
	m.mu.Lock()
	if m.cfg.ClientCert == "" {
		cert, key, err := clientCertificate()
		if err != nil {
			m.mu.Unlock()
			return Info{}, err
		}
		m.cfg.ClientCert, m.cfg.ClientKey = cert, key
	}
	cert, key := m.cfg.ClientCert, m.cfg.ClientKey
	m.mu.Unlock()

	r.Fingerprint = strings.ToLower(t.Fingerprint)
	var last error
	for _, a := range t.Addresses {
		if !incusAddressRE.MatchString(a) { // the token says so, and it came from somebody else
			last = invalidf("%q is not an address", a)
			continue
		}
		r := Remote{Kind: Incus, Name: r.Name, Address: a, Token: r.Token, Fingerprint: r.Fingerprint}
		h := newRemoteIncus(r, cert, key)
		try, cancel := context.WithTimeout(ctx, 8*time.Second)
		if _, last = h.call(try, http.MethodGet, "/1.0", nil, nil); last == nil {
			_, last = h.call(try, http.MethodPost, "/1.0/certificates", map[string]any{"type": "client", "name": "virtomir", "trust_token": strings.TrimSpace(r.Token)}, nil)
			if last != nil && strings.Contains(last.Error(), "already") {
				last = nil // trusted from an earlier time
			}
		}
		var info Info
		if last == nil {
			info = h.Info(try)
		}
		cancel()
		h.close()
		if last == nil && info.State == "running" {
			r.Token = ""
			return info, m.keepRemote(r)
		}
		if last == nil {
			last = refusedf("%s", info.Message)
		}
	}
	return Info{}, refusedf("the Incus server cannot be reached with this token (%v). It listens on the network after: incus config set core.https_address :8443", last)
}
