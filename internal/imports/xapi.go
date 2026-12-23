package imports

// XCP-ng, XenServer and Citrix Hypervisor through XAPI: JSON-RPC for the inventory, and
// /export_raw_vdi for the contents of a disk.

import (
	"bytes"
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
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/onurbaydas/virtomir/internal/virt"
)

type xapi struct {
	base    string
	http    *http.Client
	session string
	sizes   map[string]uint64 // VDI → bytes, from the last list
}

var xapiAddress = regexp.MustCompile(`^([A-Za-z0-9][A-Za-z0-9.-]*|\[[0-9A-Fa-f:]+\])(:\d{1,5})?$`)

func fingerprintOf(cert *x509.Certificate) string {
	sum := sha256.Sum256(cert.Raw)
	return strings.ReplaceAll(fmt.Sprintf("% X", sum[:]), " ", ":")
}

func bareHex(s string) string {
	return strings.ToLower(strings.NewReplacer(":", "", " ", "").Replace(s))
}

// pinned trusts a certificate an authority signed for the host, or the one with the fingerprint.
func pinned(fingerprint string) *http.Client {
	// Without a fingerprint Go checks the certificate (cleanHTTP makes an UntrustedCert of its refusal).
	conf := &tls.Config{MinVersion: tls.VersionTLS12, InsecureSkipVerify: fingerprint != ""}
	verify := func(cs tls.ConnectionState) error {
		leaf := cs.PeerCertificates[0]
		for _, f := range strings.Split(fingerprint, ",") { // OpenStack's services may have one each
			if f != "" && bareHex(f) == bareHex(fingerprintOf(leaf)) {
				return nil
			}
		}
		if cs.ServerName == "" { // reached by IP address: nothing here says which, so only the fingerprint counts
			return &UntrustedCert{fingerprintOf(leaf)}
		}
		opts := x509.VerifyOptions{DNSName: cs.ServerName, Intermediates: x509.NewCertPool()}
		for _, c := range cs.PeerCertificates[1:] {
			opts.Intermediates.AddCert(c)
		}
		if _, err := leaf.Verify(opts); err != nil {
			return &UntrustedCert{fingerprintOf(leaf)}
		}
		return nil
	}
	if conf.InsecureSkipVerify {
		conf.VerifyConnection = verify
	}
	return &http.Client{
		Transport: &http.Transport{TLSClientConfig: conf, TLSHandshakeTimeout: 10 * time.Second, ResponseHeaderTimeout: time.Minute},
		// The session travels in the address: it goes to no other host.
		CheckRedirect: func(r *http.Request, via []*http.Request) error {
			if r.URL.Scheme != "https" || r.URL.Host != via[0].URL.Host || len(via) > 5 {
				return sourcef("The disk is served by %s: connect to that host instead.", r.URL.Hostname())
			}
			return nil
		},
	}
}

func dialXAPI(ctx context.Context, c Connection) (source, error) {
	host := strings.TrimSuffix(strings.TrimPrefix(c.Address, "https://"), "/")
	if !xapiAddress.MatchString(host) {
		return nil, invalidf("The address is the name or IP address of the XCP-ng or XenServer host (the pool's master).")
	}
	if c.Username == "" || c.Password == "" {
		return nil, invalidf("Give the user (usually root) and the password.")
	}
	x := &xapi{base: "https://" + host, http: pinned(c.Fingerprint)}
	if err := x.call(ctx, "session.login_with_password", &x.session, c.Username, c.Password, "1.0", "virtomir"); err != nil {
		return nil, err
	}
	return x, nil
}

func (x *xapi) close() {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_ = x.call(ctx, "session.logout", nil, x.session)
	x.http.CloseIdleConnections()
}

func (x *xapi) call(ctx context.Context, method string, into any, params ...any) error {
	body, err := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": 1, "method": method, "params": params})
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, x.base+"/jsonrpc", bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	res, err := x.http.Do(req)
	if err != nil {
		return x.clean(err)
	}
	defer res.Body.Close()
	var answer struct {
		Result json.RawMessage
		Error  *struct {
			Message string
			Data    any
		}
	}
	if err := json.NewDecoder(io.LimitReader(res.Body, 256<<20)).Decode(&answer); err != nil {
		return sourcef("%s does not answer like XCP-ng or XenServer (HTTP %d).", strings.TrimPrefix(x.base, "https://"), res.StatusCode)
	}
	if e := answer.Error; e != nil {
		var detail []string
		if list, ok := e.Data.([]any); ok {
			for _, d := range list {
				detail = append(detail, fmt.Sprint(d))
			}
		}
		switch e.Message {
		case "SESSION_AUTHENTICATION_FAILED":
			return sourcef("The user or the password is wrong.")
		case "HOST_IS_SLAVE":
			return sourcef("This host is not the master of its pool: connect to %s.", strings.Join(detail, " "))
		}
		return sourcef("%s: %s %s", method, e.Message, strings.Join(detail, " "))
	}
	if into == nil {
		return nil
	}
	return json.Unmarshal(answer.Result, into)
}

func (x *xapi) clean(err error) error {
	return cleanHTTP(err, strings.TrimPrefix(x.base, "https://"))
}

// number is an int64, which XAPI writes as a string or as a number.
type number int64

func (n *number) UnmarshalJSON(b []byte) error {
	v, err := strconv.ParseInt(strings.Trim(string(b), `"`), 10, 64)
	*n = number(v)
	return err
}

type (
	xapiVM struct {
		UUID          string            `json:"uuid"`
		Name          string            `json:"name_label"`
		Power         string            `json:"power_state"`
		Template      bool              `json:"is_a_template"`
		Snapshot      bool              `json:"is_a_snapshot"`
		ControlDomain bool              `json:"is_control_domain"`
		Memory        number            `json:"memory_static_max"`
		VCPUs         number            `json:"VCPUs_max"`
		BootPolicy    string            `json:"HVM_boot_policy"`
		BootParams    map[string]string `json:"HVM_boot_params"`
		Platform      map[string]string `json:"platform"`
		Other         map[string]string `json:"other_config"`
		Host          string            `json:"resident_on"`
		VTPMs         []string          `json:"VTPMs"`
	}
	xapiVBD struct {
		VM       string `json:"VM"`
		VDI      string `json:"VDI"`
		Type     string `json:"type"`
		Device   string `json:"userdevice"`
		Bootable bool   `json:"bootable"`
		Empty    bool   `json:"empty"`
	}
	xapiVDI struct {
		Name string `json:"name_label"`
		Size number `json:"virtual_size"`
	}
	xapiVIF struct {
		VM      string `json:"VM"`
		Network string `json:"network"`
		MAC     string `json:"MAC"`
		Device  string `json:"device"`
	}
	xapiNamed struct {
		Name string `json:"name_label"`
	}
)

func (x *xapi) list(ctx context.Context) ([]Machine, error) {
	var (
		vms  map[string]xapiVM
		vbds map[string]xapiVBD
		vdis map[string]xapiVDI
		vifs map[string]xapiVIF
		nets map[string]xapiNamed
	)
	for _, q := range []struct {
		class string
		into  any
	}{{"VM", &vms}, {"VBD", &vbds}, {"VDI", &vdis}, {"VIF", &vifs}, {"network", &nets}} {
		if err := x.call(ctx, q.class+".get_all_records", q.into, x.session); err != nil {
			return nil, err
		}
	}
	x.sizes = map[string]uint64{}
	for ref, v := range vdis {
		x.sizes[ref] = uint64(max(0, v.Size))
	}
	return xapiMachines(vms, vbds, vdis, vifs, nets), nil
}

func xapiMachines(vms map[string]xapiVM, vbds map[string]xapiVBD, vdis map[string]xapiVDI, vifs map[string]xapiVIF, nets map[string]xapiNamed) []Machine {
	var ms []Machine
	for ref, v := range vms {
		if v.Template || v.Snapshot || v.ControlDomain {
			continue
		}
		m := Machine{ID: v.UUID, Name: v.Name, State: map[string]string{"Halted": "off", "Running": "running"}[v.Power], VCPUs: int(v.VCPUs), MemoryMiB: uint64(max(0, v.Memory)) >> 20,
			UEFI: v.BootParams["firmware"] == "uefi", TPM: len(v.VTPMs) > 0}
		if m.State == "" {
			m.State = "other"
		}
		m.SecureBoot = m.UEFI && v.Platform["secureboot"] == "true"
		base := strings.ToLower(v.Other["base_template_name"] + " " + v.Name)
		m.OS = "linux"
		if strings.Contains(base, "windows") || v.Platform["viridian"] == "true" {
			m.OS = "windows"
		} else if v.Other["base_template_name"] == "" || strings.HasPrefix(base, "other") {
			m.OS = ""
		}
		if v.BootPolicy == "" {
			m.Blocked = "It is paravirtualized (PV) and has no boot loader of its own for KVM: install a normal kernel and convert it to HVM first."
		}
		if m.TPM {
			m.Notes = append(m.Notes, tpmNote)
		}
		if m.OS == "windows" {
			m.Notes = append(m.Notes, "Uninstall the XenServer or XCP-ng tools in Windows before you copy it: their drivers stay in the way here.")
		} else {
			if m.UEFI {
				m.Notes = append(m.Notes, "Its UEFI boot entries stay behind. If it does not find its system, pick the boot file once in the firmware's menu.")
			}
			m.Notes = append(m.Notes, initramfsNote)
		}
		type dev struct {
			Disk
			n    int
			boot bool
		}
		var disks []dev
		for _, b := range vbds {
			if b.VM != ref || b.Type != "Disk" || b.Empty {
				continue
			}
			n, _ := strconv.Atoi(b.Device)
			disks = append(disks, dev{Disk{Name: "disk " + b.Device, CapacityBytes: uint64(max(0, vdis[b.VDI].Size)), ref: b.VDI, bus: "sata"}, n, b.Bootable})
		}
		// HVM boots the first disk, whatever "bootable" says; device numbers are the order.
		slices.SortFunc(disks, func(a, b dev) int { return a.n - b.n })
		for _, d := range disks {
			m.Disks = append(m.Disks, d.Disk)
		}
		var cards []xapiVIF
		for _, f := range vifs {
			if f.VM == ref {
				cards = append(cards, f)
			}
		}
		slices.SortFunc(cards, func(a, b xapiVIF) int { return strings.Compare(a.Device, b.Device) })
		for _, f := range cards {
			m.NICs = append(m.NICs, NIC{Network: nets[f.Network].Name, MAC: macFrom(f.MAC)})
		}
		ms = append(ms, m)
	}
	return ms
}

func (x *xapi) fetch(ctx context.Context, ref, dir string, report func(string)) (virt.ImportSource, error) {
	size := x.sizes[ref]
	if size == 0 {
		return virt.ImportSource{}, sourcef("The host does not say how large the disk is.")
	}
	q := url.Values{"session_id": {x.session}, "vdi": {ref}, "format": {"raw"}}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, x.base+"/export_raw_vdi?"+q.Encode(), nil)
	if err != nil {
		return virt.ImportSource{}, errors.New("the disk's address cannot be made")
	}
	res, err := x.http.Do(req)
	if err != nil {
		return virt.ImportSource{}, x.clean(err)
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return virt.ImportSource{}, sourcef("The host refused to export the disk (HTTP %d).", res.StatusCode)
	}
	file := filepath.Join(dir, "disk.raw")
	f, err := os.OpenFile(file, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return virt.ImportSource{}, err
	}
	err = writeSparse(f, res.Body, size, report)
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		_ = os.Remove(file)
		return virt.ImportSource{}, err
	}
	// Raw by contract: a guest could have written another format's magic bytes to its disk.
	return virt.ImportSource{Path: file, Format: "raw", Done: func() { _ = removeFile(file) }}, nil
}

// writeSparse writes exactly size bytes and leaves holes where they are zero.
func writeSparse(f *os.File, r io.Reader, size uint64, report func(string)) error {
	buf, zero := make([]byte, 1<<20), make([]byte, 1<<20)
	var at uint64
	last := time.Now()
	for at < size {
		n, err := io.ReadFull(r, buf[:min(uint64(len(buf)), size-at)])
		if n > 0 && !bytes.Equal(buf[:n], zero[:n]) {
			if _, err := f.WriteAt(buf[:n], int64(at)); err != nil {
				return err
			}
		}
		at += uint64(n)
		if err != nil {
			if at == size {
				break
			}
			return sourcef("The copy ended early, after %d of %d bytes.", at, size)
		}
		if time.Since(last) > 2*time.Second {
			last = time.Now()
			report(fmt.Sprintf("%d %%", at*100/size))
		}
	}
	return f.Truncate(int64(size))
}

func removeFile(path string) error { return os.Remove(path) }
