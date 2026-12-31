package imports

// Public clouds, both ways (#75): instances come here like machines of any other platform, and
// a machine's disks go there as an image. Nothing runs in the cloud for it but the cloud's own
// services, and what is made on the way (snapshots, images, objects) is deleted again.

import (
	"context"
	"encoding/binary"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"strings"
	"time"
)

// The clouds.
const (
	AWS    = "aws"
	Azure  = "azure"
	Google = "gcp"
	Oracle = "oci"
)

// Cloud is an account. Which fields it has depends on the kind.
type Cloud struct {
	Name   string `json:"name"` // what it is called here
	Kind   string `json:"kind"`
	Region string `json:"region"`           // AWS, Azure (location), Oracle; elsewhere where new machines go first
	ID     string `json:"id,omitempty"`     // access key ID, client ID, user OCID
	Tenant string `json:"tenant,omitempty"` // Azure tenant, Oracle tenancy
	// Project: Azure subscription, Oracle compartment. Google's is in its key.
	Project     string `json:"project,omitempty"`
	Group       string `json:"group,omitempty"`       // Azure: the resource group new disks go to
	Bucket      string `json:"bucket,omitempty"`      // Google, Oracle: where files pass through
	Fingerprint string `json:"fingerprint,omitempty"` // Oracle: of the API key
	Secret      string `json:"secret"`                // secret access key, client secret, service account key, private key, token
}

var (
	cloudWord   = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._:-]*$`)
	cloudBucket = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{1,254}$`)
)

// Check finds what is missing or cannot be right.
func (c Cloud) Check() error {
	need := func(what, v string, ok *regexp.Regexp) error {
		if v == "" {
			return invalidf("Fill in the %s.", what)
		}
		if !ok.MatchString(v) {
			return invalidf("The %s looks wrong.", what)
		}
		return nil
	}
	type field struct {
		what, value string
		ok          *regexp.Regexp
	}
	var fields []field
	switch c.Kind {
	case AWS:
		fields = []field{{"region (like eu-central-1)", c.Region, cloudWord}, {"access key ID", c.ID, cloudWord}}
	case Azure:
		fields = []field{{"region (like westeurope)", c.Region, cloudWord}, {"tenant ID", c.Tenant, cloudWord}, {"client ID", c.ID, cloudWord}, {"subscription ID", c.Project, cloudWord}, {"resource group", c.Group, regexp.MustCompile(`^[\w().-]*[\w()-]$`)}}
	case Google:
		if c.Bucket != "" { // only for copying machines
			fields = []field{{"bucket", c.Bucket, cloudBucket}}
		}
	case Oracle:
		fields = []field{{"region (like eu-frankfurt-1)", c.Region, cloudWord}, {"tenancy OCID", c.Tenant, cloudWord}, {"user OCID", c.ID, cloudWord}, {"compartment OCID", c.Project, cloudWord}, {"fingerprint of the API key", c.Fingerprint, regexp.MustCompile(`^([0-9a-fA-F]{2}:){15}[0-9a-fA-F]{2}$`)}}
		if c.Bucket != "" {
			fields = append(fields, field{"bucket", c.Bucket, cloudBucket})
		}
	case Scaleway:
		fields = []field{{"project ID", c.Project, cloudWord}}
	case Hetzner, DigitalOcean, Vultr, Linode: // their token is enough
	default:
		return invalidf("Choose the cloud from the list.")
	}
	for _, f := range fields {
		if err := need(f.what, f.value, f.ok); err != nil {
			return err
		}
	}
	if strings.TrimSpace(c.Secret) == "" {
		return invalidf("Fill in the secret.")
	}
	if c.Kind == Google || c.Kind == Oracle {
		_, err := c.open()
		return err
	}
	return nil
}

// cloudAPI is what a cloud can do here.
type cloudAPI interface {
	source
	// export makes an image (or disks) of the machine's disks and says what it made.
	export(ctx context.Context, m Outgoing, report func(string)) (string, error)
}

func (c Cloud) open() (cloudAPI, error) {
	switch c.Kind {
	case AWS:
		return newAWS(c), nil
	case Azure:
		return newAzure(c), nil
	case Google:
		return newGoogle(c)
	case Oracle:
		return newOracle(c)
	}
	return nil, invalidf("Machines cannot be copied from or to this cloud.")
}

var errNoBucket = invalidf("Copying disks needs a bucket they pass through: name one in the settings of the cloud account.")

// Outgoing is a machine on its way to a cloud, switched off or read at one point in time.
type Outgoing struct {
	Name       string
	OS         string // linux, windows, or "" when nobody knows
	UEFI       bool
	SecureBoot bool
	TPM        bool
	Arch       string // x86_64, aarch64
	VCPUs      int
	MemoryMiB  uint64
	Disks      []OutgoingDisk
}

// OutgoingDisk is one disk; the machine boots from the first.
type OutgoingDisk struct {
	Name string
	Size int64
	Bus  string // virtio, scsi, sata … as it has it now
	Data []Run  // where it is not empty, in order
	R    io.ReaderAt
	// Qcow2 writes the disk to a temporary file, for the cloud that takes nothing else.
	Qcow2 func(ctx context.Context, report func(string)) (path string, done func(), err error)
}

// Run is a part of a disk.
type Run struct{ Offset, Length int64 }

// Export copies the machine to the cloud. It returns what was made there, for people to read.
func Export(ctx context.Context, c Cloud, m Outgoing, report func(string)) (string, error) {
	if len(m.Disks) == 0 {
		return "", invalidf("The machine has no disks.")
	}
	api, err := c.open()
	if err != nil {
		return "", err
	}
	defer api.close()
	if !c.Copies() {
		return "", errNoBucket
	}
	return api.export(ctx, m, report)
}

// cloudTransport is replaced in tests.
var cloudTransport http.RoundTripper = &http.Transport{Proxy: http.ProxyFromEnvironment, TLSHandshakeTimeout: 10 * time.Second, ResponseHeaderTimeout: 5 * time.Minute, MaxIdleConnsPerHost: 16, ForceAttemptHTTP2: true}

func cloudHTTP() *http.Client {
	return &http.Client{Transport: cloudTransport, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
}

// blocks gives the numbers of the blocks of a size that hold something.
func blocks(data []Run, size, block int64, each func(i int64) error) error {
	last := int64(-1)
	for _, r := range data {
		if r.Length <= 0 {
			continue
		}
		for i := max(last+1, r.Offset/block); i*block < min(size, r.Offset+r.Length); i++ {
			if err := each(i); err != nil {
				return err
			}
			last = i
		}
	}
	return nil
}

// readBlock reads block i, with zeros behind the end of the disk.
func (d OutgoingDisk) readBlock(buf []byte, i int64) error {
	at := i * int64(len(buf))
	n := min(int64(len(buf)), d.Size-at)
	clear(buf[max(0, n):])
	if n <= 0 {
		return nil
	}
	got, err := d.R.ReadAt(buf[:n], at)
	if int64(got) == n {
		err = nil
	}
	return err
}

func allZero(b []byte) bool {
	for len(b) >= 8 {
		if binary.LittleEndian.Uint64(b) != 0 {
			return false
		}
		b = b[8:]
	}
	for _, c := range b {
		if c != 0 {
			return false
		}
	}
	return true
}

// reader reads the whole disk in order, its empty parts without asking for them, and zeros up
// to size.
func (d OutgoingDisk) reader(size int64) io.Reader { return &diskReader{d: d, size: size} }

type diskReader struct {
	d        OutgoingDisk
	at, size int64
	run      int
}

func (r *diskReader) Read(p []byte) (int, error) {
	if r.at >= r.size {
		return 0, io.EOF
	}
	p = p[:min(int64(len(p)), r.size-r.at)]
	for r.run < len(r.d.Data) && r.d.Data[r.run].Offset+r.d.Data[r.run].Length <= r.at {
		r.run++
	}
	if r.run == len(r.d.Data) || r.at < r.d.Data[r.run].Offset {
		if r.run < len(r.d.Data) {
			p = p[:min(int64(len(p)), r.d.Data[r.run].Offset-r.at)]
		}
		clear(p)
		r.at += int64(len(p))
		return len(p), nil
	}
	x := r.d.Data[r.run]
	n, err := r.d.R.ReadAt(p[:min(int64(len(p)), x.Offset+x.Length-r.at)], r.at)
	r.at += int64(n)
	if n > 0 {
		err = nil
	}
	return n, err
}

var notCloudName = regexp.MustCompile(`[^a-z0-9]+`)

// cloudName is a name every cloud takes, and new each time.
func cloudName(name string) string {
	s := strings.Trim(notCloudName.ReplaceAllString(strings.ToLower(name), "-"), "-")
	if s == "" || s[0] < 'a' {
		s = "vm-" + s
	}
	if len(s) > 40 {
		s = strings.Trim(s[:40], "-")
	}
	return s + "-" + time.Now().UTC().Format("20060102-150405")
}

func gib(n int64) int64 { return (n + 1<<30 - 1) >> 30 }

// retry repeats a request that a busy service refused.
func retry(ctx context.Context, f func() error) error {
	var err error
	for try := range 6 {
		if err = f(); err == nil || ctx.Err() != nil {
			return err
		}
		if s := statusOf(err); s != 0 && s < 500 && s != http.StatusTooManyRequests && s != http.StatusRequestTimeout {
			return err
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(pollEvery / 4 << try):
		}
	}
	return err
}

// progress reports at most once a second.
func progress(what string, total int64, report func(string)) func(done int64) {
	last := time.Time{}
	return func(done int64) {
		if time.Since(last) < time.Second {
			return
		}
		last = time.Now()
		if total <= 0 {
			report(fmt.Sprintf("%s%d MiB copied", what, done>>20))
		} else {
			report(fmt.Sprintf("%s: %d %%", what, min(100, done*100/total)))
		}
	}
}

func dataBytes(data []Run) (n int64) {
	for _, r := range data {
		n += r.Length
	}
	return n
}
