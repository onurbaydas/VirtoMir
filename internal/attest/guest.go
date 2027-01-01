package attest

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"sync"
	"time"

	sevabi "github.com/google/go-sev-guest/abi"
	sevpb "github.com/google/go-sev-guest/proto/sevsnp"
	sevverify "github.com/google/go-sev-guest/verify"
	sevtrust "github.com/google/go-sev-guest/verify/trust"
	tdxabi "github.com/google/go-tdx-guest/abi"
	tdxpb "github.com/google/go-tdx-guest/proto/tdx"
	tdxverify "github.com/google/go-tdx-guest/verify"
	tdxtrust "github.com/google/go-tdx-guest/verify/trust"
)

// Report is what the processor says about a confidential machine, as the machine's kernel
// hands it out (Linux 6.7 and newer, /sys/kernel/config/tsm/report).
type Report struct {
	Provider string `json:"provider"` // sev_guest or tdx_guest
	Report   []byte `json:"report"`
	Certs    []byte `json:"certs,omitempty"`
}

// NonceSize is how much of the asker's goes into a report.
const NonceSize = 64

// GuestScript asks for a report inside the machine; it reads the nonce and writes what
// ParseReport reads.
const GuestScript = `set -u
c=/sys/kernel/config
[ -d $c/tsm/report ] || { modprobe configfs; modprobe sev-guest; modprobe tdx-guest; mountpoint -q $c || mount -t configfs none $c; } >/dev/null 2>&1
[ -d $c/tsm/report ] || { echo none; exit 0; }
d=$c/tsm/report/virtomir-$$
mkdir "$d" 2>/dev/null || { echo none; exit 0; }
trap 'rmdir "$d"' EXIT
cat > "$d/inblob" || { echo failed; exit 0; }
echo report
cat "$d/provider" || echo unknown
base64 "$d/outblob" | tr -d '\n'; echo
base64 "$d/auxblob" 2>/dev/null | tr -d '\n'; echo`

// ErrNoReport: this machine's processor does not speak for it.
var ErrNoReport = errors.New("no report of the processor in this machine: it is not confidential with AMD SEV-SNP or Intel TDX, or its kernel is older than 6.7")

// ParseReport reads the script's answer.
func ParseReport(out []byte) (Report, error) {
	l := bytes.Split(out, []byte("\n"))
	if len(l) < 4 || string(l[0]) != "report" {
		if string(bytes.TrimSpace(out)) == "none" {
			return Report{}, ErrNoReport
		}
		return Report{}, errors.New("the machine's kernel gave no report")
	}
	r := Report{Provider: string(bytes.TrimSpace(l[1]))}
	var err error
	if r.Report, err = base64.StdEncoding.DecodeString(string(l[2])); err != nil || len(r.Report) == 0 {
		return r, errors.New("the machine's kernel gave no report")
	}
	r.Certs, _ = base64.StdEncoding.DecodeString(string(l[3]))
	return r, nil
}

// Proven is what a genuine report says.
type Proven struct {
	Kind string `json:"kind"` // SEV-SNP or TDX
	// Parts are the measurements: firmware, and kernel where the processor knows it.
	Parts map[string]string `json:"parts"`
	// Warnings are what could not be asked or is not as good as it could be.
	Warnings []string `json:"warnings,omitempty"`
}

// Digest names what was started.
func (p Proven) Digest() string {
	h := sha256.Sum256([]byte(p.Kind + "\n" + p.Parts[Firmware] + "\n" + p.Parts[Kernel]))
	return hex.EncodeToString(h[:])
}

// Changed lists the parts that differ.
func (p Proven) Changed(from Proven) []string {
	out := []string{}
	for _, k := range []string{Firmware, Kernel} {
		if p.Parts[k] != from.Parts[k] {
			out = append(out, k)
		}
	}
	return out
}

// Judge checks reports. The certificates of processors come from their makers' sites.
type Judge struct {
	Get func(ctx context.Context, url string) (http.Header, []byte, error)

	now      time.Time // for tests
	sevRoots map[string][]*sevtrust.AMDRootCerts

	mu   sync.Mutex
	kept map[string]fetched
}

type fetched struct {
	head http.Header
	body []byte
	at   time.Time
}

// NewJudge asks AMD and Intel through client.
func NewJudge(client *http.Client) *Judge {
	return &Judge{Get: func(ctx context.Context, url string) (http.Header, []byte, error) {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
		if err != nil {
			return nil, nil, err
		}
		r, err := client.Do(req)
		if err != nil {
			return nil, nil, err
		}
		defer r.Body.Close()
		if r.StatusCode != http.StatusOK {
			return nil, nil, fmt.Errorf("%s answers %s", req.URL.Host, r.Status)
		}
		b, err := io.ReadAll(io.LimitReader(r.Body, 8<<20))
		return r.Header, b, err
	}}
}

// get keeps answers for half a day: the makers allow only a few questions.
func (j *Judge) get(ctx context.Context, url string) (http.Header, []byte, error) {
	j.mu.Lock()
	f, ok := j.kept[url]
	j.mu.Unlock()
	if ok && time.Since(f.at) < 12*time.Hour {
		return f.head, f.body, nil
	}
	h, b, err := j.Get(ctx, url)
	if err != nil {
		return nil, nil, err
	}
	j.mu.Lock()
	defer j.mu.Unlock()
	if j.kept == nil || len(j.kept) > 500 {
		j.kept = map[string]fetched{}
	}
	j.kept[url] = fetched{h, b, time.Now()}
	return h, b, nil
}

// asker remembers whether a site could not be reached: then nothing is known, which is not
// the same as a wrong report.
type asker struct {
	j      *Judge
	ctx    context.Context
	failed error
}

func (a *asker) fetch(url string) (http.Header, []byte, error) {
	h, b, err := a.j.get(a.ctx, url)
	if err != nil {
		a.failed = err
	}
	return h, b, err
}

type amdSite struct{ *asker }

func (s amdSite) Get(url string) ([]byte, error) { _, b, err := s.fetch(url); return b, err }

type intelSite struct{ *asker }

func (s intelSite) Get(url string) (map[string][]string, []byte, error) { return s.fetch(url) }

var (
	_ sevtrust.HTTPSGetter = amdSite{}
	_ tdxtrust.HTTPSGetter = intelSite{}
)

// Verify checks that a genuine processor made the report for this nonce, and that the host
// cannot look into the machine.
func (j *Judge) Verify(ctx context.Context, r Report, nonce []byte) (Proven, error) {
	if len(nonce) != NonceSize {
		return Proven{}, errors.New("a nonce has 64 bytes")
	}
	switch r.Provider {
	case "sev_guest":
		return j.sev(ctx, r, nonce)
	case "tdx_guest":
		return j.tdx(ctx, r, nonce)
	}
	return Proven{}, fmt.Errorf("reports of %q cannot be checked", clean(r.Provider))
}

func (j *Judge) sev(ctx context.Context, r Report, nonce []byte) (Proven, error) {
	p := Proven{Kind: "SEV-SNP", Parts: map[string]string{}}
	if len(r.Report) != sevabi.ReportSize {
		return p, falsef("the report has a wrong size")
	}
	rep, err := sevabi.ReportToProto(r.Report)
	if err != nil {
		return p, falsef("the report cannot be read")
	}
	// What the report says for itself first: it costs no question to AMD.
	if !bytes.Equal(rep.ReportData, nonce) {
		return p, falsef("the report is an old one")
	}
	policy, err := sevabi.ParseSnpPolicy(rep.Policy)
	if err != nil {
		return p, falsef("the report's policy cannot be read")
	}
	if policy.Debug {
		return p, falsef("the host may look into this machine's memory (debugging is allowed)")
	}
	site := &asker{j: j, ctx: ctx}
	try := func(product *sevpb.SevProduct, revoked bool) error {
		o := &sevverify.Options{Getter: amdSite{site}, Now: j.at(), TrustedRoots: j.sevRoots, Product: product, CheckRevocations: revoked}
		a := &sevpb.Attestation{Report: rep, CertificateChain: &sevpb.CertificateChain{}}
		if len(r.Certs) > 0 {
			if full, err := sevabi.ReportCertsToProto(append(bytes.Clone(r.Report), r.Certs...)); err == nil {
				a = full
			}
		}
		a.Product = product
		if product == nil && a.CertificateChain.VcekCert == nil && a.CertificateChain.VlekCert == nil {
			return sevverify.SnpReportContext(ctx, rep, o)
		}
		return sevverify.SnpAttestationContext(ctx, a, o)
	}
	// Reports before version 3 do not name the processor's generation.
	products := []*sevpb.SevProduct{nil}
	if rep.Cpuid1EaxFms == 0 {
		products = []*sevpb.SevProduct{{Name: sevpb.SevProduct_SEV_PRODUCT_MILAN}, {Name: sevpb.SevProduct_SEV_PRODUCT_GENOA}}
	}
	for _, product := range products {
		site.failed = nil
		if err = try(product, true); err == nil {
			break
		}
		if site.failed != nil {
			if again := try(product, false); again == nil {
				p.Warnings = append(p.Warnings, "AMD could not be asked whether this processor's certificate was withdrawn: "+site.failed.Error())
				err = nil
				break
			}
		}
	}
	if err != nil {
		if site.failed != nil {
			return p, fmt.Errorf("the processor's certificate could not be fetched from AMD: %w", site.failed)
		}
		return p, falsef("%v", err)
	}
	p.Parts[Firmware] = hex.EncodeToString(rep.Measurement)
	return p, nil
}

func (j *Judge) tdx(ctx context.Context, r Report, nonce []byte) (Proven, error) {
	p := Proven{Kind: "TDX", Parts: map[string]string{}}
	any, err := tdxabi.QuoteToProto(r.Report)
	if err != nil {
		return p, falsef("the report cannot be read")
	}
	q, ok := any.(*tdxpb.QuoteV4)
	if !ok || q.TdQuoteBody == nil {
		return p, falsef("the report is of an unknown kind")
	}
	b := q.TdQuoteBody
	if !bytes.Equal(b.ReportData, nonce) {
		return p, falsef("the report is an old one")
	}
	if len(b.TdAttributes) != 8 || b.TdAttributes[0] != 0 { // the whole first byte is for debugging
		return p, falsef("the host may look into this machine's memory (debugging is allowed)")
	}
	site := &asker{j: j, ctx: ctx}
	err = tdxverify.TdxQuote(q, &tdxverify.Options{GetCollateral: true, CheckRevocations: true, Getter: intelSite{site}, Now: j.at()})
	if err != nil && site.failed != nil {
		if err = tdxverify.TdxQuote(q, &tdxverify.Options{Now: j.at()}); err == nil {
			p.Warnings = append(p.Warnings, "Intel could not be asked whether this processor is up to date and its certificate still counts: "+site.failed.Error())
		}
	}
	if err != nil {
		return p, falsef("%v", err)
	}
	p.Parts[Firmware] = hex.EncodeToString(b.MrTd)
	if len(b.Rtmrs) >= 3 {
		h := sha256.New()
		h.Write(b.Rtmrs[1])
		h.Write(b.Rtmrs[2])
		p.Parts[Kernel] = hex.EncodeToString(h.Sum(nil))
	}
	return p, nil
}

func (j *Judge) at() time.Time {
	if j.now.IsZero() {
		return time.Now()
	}
	return j.now
}
