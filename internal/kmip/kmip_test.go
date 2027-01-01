package kmip

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/hex"
	"errors"
	"math/big"
	"net"
	"strings"
	"testing"
	"time"
)

// The worked examples of the KMIP specification (9.1.2).
func TestEncodingOfTheSpecification(t *testing.T) {
	for want, it := range map[string]item{
		"42002002000000040000000800000000":                                                 integer(0x420020, 8),
		"4200200500000004000000FF00000000":                                                 enum(0x420020, 255),
		"420020070000000B48656C6C6F20576F726C640000000000":                                 text(0x420020, "Hello World"),
		"42002008000000030102030000000000":                                                 octets(0x420020, []byte{1, 2, 3}),
		"42002001000000204200040500000004000000FE000000004200050200000004000000FF00000000": structure(0x420020, enum(0x420004, 254), integer(0x420005, 255)),
	} {
		raw := it.append(nil)
		if got := strings.ToUpper(hex.EncodeToString(raw)); got != want {
			t.Errorf("encoded %s, want %s", got, want)
		}
		back, rest, err := parse(raw, 0)
		if err != nil || len(rest) != 0 || !bytes.Equal(back.append(nil), raw) {
			t.Errorf("%s does not read back: %v", want, err)
		}
	}
}

func FuzzParse(f *testing.F) {
	f.Add(structure(1, text(2, "x"), integer(3, 4)).append(nil))
	f.Fuzz(func(t *testing.T, b []byte) { _, _, _ = parse(b, 0) })
}

// server is a key server with just the operations the client uses.
type server struct {
	objects map[string][]byte
	active  map[string]bool
	ops     []uint32
}

func (s *server) answer(req item) item {
	b, _ := req.get(tagBatchItem)
	op, _ := b.num(tagOperation)
	p, _ := b.get(tagRequestPayload)
	s.ops = append(s.ops, op)
	id := p.str(tagUniqueIdentifier)
	fail := func(reason uint32, msg string) item {
		return structure(tagBatchItem, enum(tagOperation, op), enum(tagResultStatus, 1), enum(tagResultReason, reason), text(tagResultMessage, msg))
	}
	ok := func(kids ...item) item {
		return structure(tagBatchItem, enum(tagOperation, op), enum(tagResultStatus, 0), structure(tagResponsePayload, kids...))
	}
	if _, known := s.objects[id]; !known && op != opRegister && op != opQuery {
		return fail(reasonNotFound, "no such object")
	}
	switch op {
	case opQuery:
		return ok(text(tagVendorIdentifier, "test server"))
	case opRegister:
		m, _ := p.get(tagSecretData, tagKeyBlock, tagKeyValue, tagKeyMaterial)
		s.objects["id-1"] = bytes.Clone(m.data)
		return ok(text(tagUniqueIdentifier, "id-1"))
	case opActivate:
		s.active[id] = true
	case opGet:
		return ok(enum(tagObjectType, objectSecretData), text(tagUniqueIdentifier, id), structure(tagSecretData, enum(tagSecretDataType, secretTypePassword),
			structure(tagKeyBlock, enum(tagKeyFormatType, keyFormatOpaque), structure(tagKeyValue, octets(tagKeyMaterial, s.objects[id])))))
	case opRevoke:
		s.active[id] = false
	case opDestroy:
		if s.active[id] {
			return fail(reasonWrongKeyState, "still active")
		}
		delete(s.objects, id)
	}
	return ok(text(tagUniqueIdentifier, id))
}

func certs(t *testing.T) (tls.Certificate, *x509.CertPool) {
	t.Helper()
	key, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	tpl := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "test"}, NotAfter: time.Now().Add(time.Hour), IsCA: true, BasicConstraintsValid: true,
		IPAddresses: []net.IP{net.IPv4(127, 0, 0, 1)}, KeyUsage: x509.KeyUsageCertSign | x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth, x509.ExtKeyUsageClientAuth}}
	der, err := x509.CreateCertificate(rand.Reader, tpl, tpl, key.Public(), key)
	if err != nil {
		t.Fatal(err)
	}
	leaf, _ := x509.ParseCertificate(der)
	pool := x509.NewCertPool()
	pool.AddCert(leaf)
	return tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key}, pool
}

func TestSecretLife(t *testing.T) {
	cert, pool := certs(t)
	ln, err := tls.Listen("tcp", "127.0.0.1:0", &tls.Config{Certificates: []tls.Certificate{cert}, ClientAuth: tls.RequireAndVerifyClientCert, ClientCAs: pool})
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	s := &server{objects: map[string][]byte{}, active: map[string]bool{}}
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			if req, err := read(conn); err == nil {
				_, _ = conn.Write(structure(tagResponseMessage, structure(tagResponseHeader, integer(tagBatchCount, 1)), s.answer(req)).append(nil))
			}
			conn.Close()
		}
	}()
	ctx := context.Background()
	c := &Client{Address: ln.Addr().String(), TLS: &tls.Config{Certificates: []tls.Certificate{cert}, RootCAs: pool}}
	if v, err := c.Vendor(ctx); err != nil || v != "test server" {
		t.Fatalf("query: %q %v", v, err)
	}
	id, err := c.Register(ctx, "disk", []byte("a secret"))
	if err != nil || !s.active[id] {
		t.Fatalf("register: %q %v", id, err)
	}
	if got, err := c.Get(ctx, id); err != nil || string(got) != "a secret" {
		t.Fatalf("get: %q %v", got, err)
	}
	if err := c.Destroy(ctx, id); err != nil || len(s.objects) != 0 {
		t.Fatalf("destroy: %v", err)
	}
	var ke *Error
	if _, err := c.Get(ctx, id); !errors.As(err, &ke) || !ke.NotFound() {
		t.Fatalf("get after destroy: %v", err)
	}
	if err := c.Destroy(ctx, id); err != nil {
		t.Errorf("destroying twice: %v", err)
	}
	// Without a client certificate the server hears nothing.
	if _, err := (&Client{Address: c.Address, TLS: &tls.Config{RootCAs: pool}}).Get(ctx, id); err == nil {
		t.Error("a client without a certificate was served")
	}
	if _, err := (&Client{Address: c.Address, TLS: &tls.Config{InsecureSkipVerify: true}}).Get(ctx, id); err == nil {
		t.Error("an unchecked server was used")
	}
}
