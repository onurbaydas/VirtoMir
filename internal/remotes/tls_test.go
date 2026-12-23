package remotes

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"errors"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"
)

// A certificate an authority signed for another host must not pass because this one is
// reached by its IP address. The authorities of a process are read once: the test runs again
// in a process of its own that trusts the test's authority.
func TestCertificateOfAnotherHost(t *testing.T) {
	const env = "VIRTOMIR_TEST_CA_DIR"
	dir := os.Getenv(env)
	if dir == "" {
		dir = t.TempDir()
		cmd := exec.Command(os.Args[0], "-test.run=^TestCertificateOfAnotherHost$", "-test.v")
		cmd.Env = append(os.Environ(), env+"="+dir, "SSL_CERT_FILE="+filepath.Join(dir, "ca.pem"), "SSL_CERT_DIR="+dir)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("%v\n%s", err, out)
		}
		return
	}
	caKey, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	ca := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "test authority"}, NotBefore: time.Now().Add(-time.Hour),
		NotAfter: time.Now().Add(time.Hour), IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign}
	caDER, err := x509.CreateCertificate(rand.Reader, ca, ca, &caKey.PublicKey, caKey)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "ca.pem"), pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: caDER}), 0o600); err != nil {
		t.Fatal(err)
	}
	serve := func(names []string, ips []net.IP) (*httptest.Server, *int) {
		key, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
		leaf := &x509.Certificate{SerialNumber: big.NewInt(2), NotBefore: ca.NotBefore, NotAfter: ca.NotAfter, DNSNames: names, IPAddresses: ips,
			ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}}
		der, err := x509.CreateCertificate(rand.Reader, leaf, ca, &key.PublicKey, caKey)
		if err != nil {
			t.Fatal(err)
		}
		seen := new(int)
		srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { *seen++; _, _ = w.Write([]byte("{}")) }))
		srv.TLS = &tls.Config{Certificates: []tls.Certificate{{Certificate: [][]byte{der}, PrivateKey: key}}}
		srv.StartTLS()
		t.Cleanup(srv.Close)
		return srv, seen
	}
	good, _ := serve(nil, []net.IP{net.IPv4(127, 0, 0, 1)})
	if err := (Remote{Name: "lab", URL: good.URL, Token: "t"}).Do(t.Context(), "GET", "/", "", nil, nil); err != nil {
		t.Errorf("a certificate for this address: %v", err)
	}
	other, seen := serve([]string{"evil.example"}, nil)
	var u *Untrusted
	if err := (Remote{Name: "lab", URL: other.URL, Token: "t"}).Do(t.Context(), "GET", "/", "", nil, nil); !errors.As(err, &u) || *seen != 0 {
		t.Errorf("a certificate for evil.example: %v, and the token was sent %d times", err, *seen)
	}
}
