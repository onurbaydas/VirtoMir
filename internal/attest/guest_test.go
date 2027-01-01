package attest

import (
	"context"
	"encoding/base64"
	"encoding/binary"
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	sevabi "github.com/google/go-sev-guest/abi"
	sevtest "github.com/google/go-sev-guest/testing"
	sevtrust "github.com/google/go-sev-guest/verify/trust"
	tdxabi "github.com/google/go-tdx-guest/abi"
	tdxpb "github.com/google/go-tdx-guest/proto/tdx"
	tdxdata "github.com/google/go-tdx-guest/testing/testdata"
)

func offline(context.Context, string) (http.Header, []byte, error) {
	return nil, nil, errors.New("no way out")
}

func TestTDX(t *testing.T) {
	q, err := tdxabi.QuoteToProto(tdxdata.RawQuote)
	if err != nil {
		t.Fatal(err)
	}
	nonce := q.(*tdxpb.QuoteV4).TdQuoteBody.ReportData
	j := &Judge{Get: offline, now: time.Date(2023, 7, 1, 1, 0, 0, 0, time.UTC)}
	r := Report{Provider: "tdx_guest", Report: tdxdata.RawQuote}
	p, err := j.Verify(t.Context(), r, nonce)
	if err != nil {
		t.Fatal(err)
	}
	if len(p.Parts[Firmware]) != 96 || p.Parts[Kernel] == "" || len(p.Warnings) != 1 {
		t.Fatalf("%+v", p)
	}
	if _, err := j.Verify(t.Context(), r, make([]byte, 64)); !errors.Is(err, ErrFalse) {
		t.Errorf("another nonce: %v", err)
	}
	r.Report = append([]byte{}, r.Report...)
	r.Report[200] ^= 1 // inside the measured part
	if _, err := j.Verify(t.Context(), r, nonce); !errors.Is(err, ErrFalse) {
		t.Errorf("changed: %v", err)
	}
}

func TestSEV(t *testing.T) {
	now := time.Date(2026, 5, 1, 0, 0, 0, 0, time.UTC)
	signer, err := sevtest.DefaultTestOnlyCertChain("Milan-B1", now)
	if err != nil {
		t.Fatal(err)
	}
	certs, err := signer.CertTableBytes()
	if err != nil {
		t.Fatal(err)
	}
	nonce := []byte(strings.Repeat("n", 64))
	signed := func(debug bool) Report {
		whole := sevtest.CreateRawReport(&sevtest.TestReportOptions{ReportData: nonce})
		raw := whole[:sevabi.ReportSize]
		binary.LittleEndian.PutUint64(raw[8:], sevabi.SnpPolicyToBytes(sevabi.SnpPolicy{Debug: debug}))
		copy(raw[0x90:], strings.Repeat("m", 48))
		copy(raw[0x1a0:], signer.HWID[:])
		for _, at := range []int{0x38, 0x180, 0x1e0, 0x1f0} { // the firmware's versions
			binary.LittleEndian.PutUint64(raw[at:], uint64(signer.TCB))
		}
		r, s, err := signer.Sign(sevabi.SignedComponent(raw))
		if err != nil {
			t.Fatal(err)
		}
		if err := sevabi.SetSignature(r, s, raw); err != nil {
			t.Fatal(err)
		}
		return Report{Provider: "sev_guest", Report: raw, Certs: certs}
	}
	j := &Judge{Get: offline, now: now.Add(time.Hour), sevRoots: map[string][]*sevtrust.AMDRootCerts{
		"Milan": {{Product: "Milan", ProductLine: "Milan", ProductCerts: &sevtrust.ProductCerts{Ark: signer.Ark, Ask: signer.Ask, Asvk: signer.Asvk}}},
	}}
	good := signed(false)
	p, err := j.Verify(t.Context(), good, nonce)
	if err != nil {
		t.Fatal(err)
	}
	if p.Parts[Firmware] != strings.Repeat("6d", 48) {
		t.Fatalf("%+v", p)
	}
	if _, err := j.Verify(t.Context(), signed(true), nonce); !errors.Is(err, ErrFalse) || !strings.Contains(err.Error(), "memory") {
		t.Errorf("debugging: %v", err)
	}
	bad := good
	bad.Report = append([]byte{}, good.Report...)
	bad.Report[0x95] ^= 1
	if _, err := j.Verify(t.Context(), bad, nonce); err == nil {
		t.Error("a changed measurement was believed")
	}
	// Not AMD's own keys.
	j.sevRoots = nil
	if _, err := j.Verify(t.Context(), good, nonce); err == nil {
		t.Error("made-up roots were believed")
	}
	// Without certificates AMD has to be asked; not reaching it proves nothing either way.
	good.Certs = nil
	if _, err := j.Verify(t.Context(), good, nonce); err == nil || errors.Is(err, ErrFalse) {
		t.Errorf("no certificates: %v", err)
	}
}

func TestParseReport(t *testing.T) {
	b := base64.StdEncoding.EncodeToString
	r, err := ParseReport([]byte("report\nsev_guest\n" + b([]byte("abc")) + "\n" + b([]byte("d")) + "\n"))
	if err != nil || r.Provider != "sev_guest" || string(r.Report) != "abc" || string(r.Certs) != "d" {
		t.Fatal(r, err)
	}
	if _, err := ParseReport([]byte("none\n")); !errors.Is(err, ErrNoReport) {
		t.Fatal(err)
	}
	if _, err := ParseReport([]byte("report\n\n\n\n")); err == nil || errors.Is(err, ErrNoReport) {
		t.Fatal(err)
	}
}
