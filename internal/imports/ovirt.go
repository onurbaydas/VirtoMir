package imports

// oVirt, Red Hat Virtualization and Oracle Linux Virtualization Manager: the engine's REST API
// for the inventory, and an image transfer (ovirt-imageio) for the contents of a disk. The
// engine puts snapshots together itself.

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/onurbaydas/virtomir/internal/virt"
)

type ovirt struct {
	rest
	images *http.Client // trusts the engine's own authority besides the system's
	sizes  map[string]int64
}

func dialOVirt(ctx context.Context, c Connection) (source, error) {
	at, err := httpsHost(c.Address, "")
	if err != nil {
		return nil, err
	}
	if c.Username == "" || c.Password == "" {
		return nil, invalidf("Give the user with its profile, like admin@internal, and the password.")
	}
	if !strings.Contains(c.Username, "@") {
		c.Username += "@internal"
	}
	o := &ovirt{rest: rest{name: "The engine", base: at + "/ovirt-engine", http: pinned(c.Fingerprint)}}
	var token struct {
		Access string `json:"access_token"`
		Error  string `json:"error"`
	}
	_, err = o.do(ctx, http.MethodPost, "/sso/oauth/token", url.Values{"grant_type": {"password"}, "scope": {"ovirt-app-api"}, "username": {c.Username}, "password": {c.Password}}, &token)
	if err != nil || token.Access == "" {
		if s := statusOf(err); err != nil && s != http.StatusBadRequest && s != http.StatusUnauthorized {
			return nil, err
		}
		return nil, sourcef("The engine refuses the user or the password. The user has its profile, like admin@internal (or admin@ovirt@internalsso with Keycloak).")
	}
	o.head = func(h http.Header) {
		h.Set("Authorization", "Bearer "+token.Access)
		h.Set("Version", "4")
	}
	return o, nil
}

func (o *ovirt) close() {
	o.http.CloseIdleConnections()
	if o.images != nil {
		o.images.CloseIdleConnections()
	}
}

type ovirtDisk struct {
	ID        string `json:"id"`
	Bootable  flag   `json:"bootable"`
	Interface string `json:"interface"`
	Disk      struct {
		ID          string `json:"id"`
		Name        string `json:"name"`
		Alias       string `json:"alias"`
		Provisioned number `json:"provisioned_size"`
		Storage     string `json:"storage_type"`
	} `json:"disk"`
}

type ovirtVM struct {
	ID     string `json:"id"`
	Name   string `json:"name"`
	Status string `json:"status"`
	Memory number `json:"memory"`
	TPM    flag   `json:"tpm_enabled"`
	CPU    struct {
		Topology struct {
			Cores   number `json:"cores"`
			Sockets number `json:"sockets"`
			Threads number `json:"threads"`
		} `json:"topology"`
	} `json:"cpu"`
	BIOS struct {
		Type string `json:"type"`
	} `json:"bios"`
	OS struct {
		Type string `json:"type"`
	} `json:"os"`
	Cluster struct {
		ID string `json:"id"`
	} `json:"cluster"`
	Disks struct {
		List []ovirtDisk `json:"disk_attachment"`
	} `json:"disk_attachments"`
	NICs struct {
		List []struct {
			Name      string `json:"name"`
			Interface string `json:"interface"`
			MAC       struct {
				Address string `json:"address"`
			} `json:"mac"`
			Profile struct {
				ID string `json:"id"`
			} `json:"vnic_profile"`
		} `json:"nic"`
	} `json:"nics"`
}

type ovirtCluster struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	BIOS string `json:"bios_type"`
}

type ovirtProfile struct {
	ID      string `json:"id"`
	Name    string `json:"name"`
	Network struct {
		Name string `json:"name"`
	} `json:"network"`
}

func (o *ovirt) list(ctx context.Context) ([]Machine, error) {
	var clusters struct {
		List []ovirtCluster `json:"cluster"`
	}
	if _, err := o.do(ctx, http.MethodGet, "/api/clusters", nil, &clusters); err != nil {
		return nil, err
	}
	var profiles struct {
		List []ovirtProfile `json:"vnic_profile"`
	}
	if _, err := o.do(ctx, http.MethodGet, "/api/vnicprofiles?follow=network", nil, &profiles); err != nil {
		return nil, err
	}
	var vms []ovirtVM
	const page = 200
	for n := 1; n <= 500; n++ {
		var got struct {
			List []ovirtVM `json:"vm"`
		}
		q := url.Values{"follow": {"disk_attachments.disk,nics"}, "search": {fmt.Sprintf("sortby name asc page %d", n)}, "max": {fmt.Sprint(page)}}
		if _, err := o.do(ctx, http.MethodGet, "/api/vms?"+q.Encode(), nil, &got); err != nil {
			return nil, err
		}
		vms = append(vms, got.List...)
		if len(got.List) < page {
			break
		}
	}
	o.sizes = map[string]int64{}
	for _, v := range vms {
		for _, d := range v.Disks.List {
			o.sizes[d.Disk.ID] = int64(d.Disk.Provisioned)
		}
	}
	return ovirtMachines(vms, clusters.List, profiles.List), nil
}

func ovirtMachines(vms []ovirtVM, clusters []ovirtCluster, profiles []ovirtProfile) []Machine {
	var ms []Machine
	for _, v := range vms {
		if v.Name == "HostedEngine" || v.Name == "" {
			continue // the engine itself
		}
		t := v.CPU.Topology
		m := Machine{ID: v.ID, Name: v.Name, State: map[string]string{"down": "off", "up": "running", "powering_up": "running"}[v.Status], TPM: bool(v.TPM),
			VCPUs: int(max(1, t.Cores) * max(1, t.Sockets) * max(1, t.Threads)), MemoryMiB: uint64(max(0, v.Memory)) >> 20}
		if m.State == "" {
			m.State = "other"
		}
		bios := v.BIOS.Type
		for _, c := range clusters {
			if c.ID == v.Cluster.ID {
				m.Host = c.Name
				if bios == "" || bios == "cluster_default" {
					bios = c.BIOS
				}
			}
		}
		m.SecureBoot = bios == "q35_secure_boot"
		m.UEFI = m.SecureBoot || bios == "q35_ovmf"
		switch os := v.OS.Type; {
		case strings.HasPrefix(os, "windows"):
			m.OS = "windows"
		case os != "" && os != "other" && !strings.Contains(os, "freebsd"):
			m.OS = "linux"
		}
		disks := slices.Clone(v.Disks.List)
		slices.SortStableFunc(disks, func(a, b ovirtDisk) int {
			switch {
			case bool(a.Bootable && !b.Bootable):
				return -1
			case bool(b.Bootable && !a.Bootable):
				return 1
			}
			return strings.Compare(a.Disk.Alias, b.Disk.Alias)
		})
		for _, d := range disks {
			name := d.Disk.Alias
			if name == "" {
				name = d.Disk.Name
			}
			if d.Disk.Storage != "" && d.Disk.Storage != "image" {
				m.Blocked = "The disk " + name + " is a LUN or a volume of another system, which the engine does not hand out: detach it first."
			}
			bus := map[string]string{"virtio": "virtio", "virtio_scsi": "scsi"}[d.Interface]
			if bus == "" {
				bus = "sata"
			}
			m.Disks = append(m.Disks, Disk{Name: name, CapacityBytes: uint64(max(0, d.Disk.Provisioned)), ref: d.Disk.ID, bus: bus})
		}
		for _, n := range v.NICs.List {
			network := "(none)"
			for _, p := range profiles {
				if p.ID == n.Profile.ID {
					network = p.Network.Name
					if network == "" || p.Name != network && p.Name != "" {
						network = strings.TrimSpace(network + " / " + p.Name)
					}
				}
			}
			m.NICs = append(m.NICs, NIC{Network: network, MAC: macFrom(n.MAC.Address), virtio: strings.Contains(n.Interface, "virtio")})
		}
		desktopNotes(&m)
		ms = append(ms, m)
	}
	return ms
}

// authority builds the client for the transfers: their certificates are signed by the engine's
// own authority, which the engine hands out over the connection trusted already.
func (o *ovirt) authority(ctx context.Context) (*http.Client, error) {
	if o.images != nil {
		return o.images, nil
	}
	roots, err := x509.SystemCertPool()
	if err != nil {
		roots = x509.NewCertPool()
	}
	res, err := o.send(ctx, http.MethodGet, "/services/pki-resource?resource=ca-certificate&format=X509-PEM-CA", nil, nil)
	if err != nil {
		return nil, err
	}
	defer res.Body.Close()
	pem, err := io.ReadAll(io.LimitReader(res.Body, 1<<20))
	if err != nil {
		return nil, err
	}
	roots.AppendCertsFromPEM(pem)
	o.images = &http.Client{
		Transport:     &http.Transport{TLSClientConfig: &tls.Config{MinVersion: tls.VersionTLS12, RootCAs: roots}, TLSHandshakeTimeout: 10 * time.Second, ResponseHeaderTimeout: 5 * time.Minute},
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	return o.images, nil
}

type ovirtTransfer struct {
	ID       string `json:"id"`
	Phase    string `json:"phase"`
	Proxy    string `json:"proxy_url"`
	Transfer string `json:"transfer_url"`
}

func (o *ovirt) fetch(ctx context.Context, ref, dir string, report func(string)) (virt.ImportSource, error) {
	size := o.sizes[ref]
	if size <= 0 {
		return virt.ImportSource{}, sourcef("The engine does not say how large the disk is.")
	}
	client, err := o.authority(ctx)
	if err != nil {
		return virt.ImportSource{}, err
	}
	var t ovirtTransfer
	if _, err := o.do(ctx, http.MethodPost, "/api/imagetransfers", map[string]any{"disk": map[string]string{"id": ref}, "direction": "download", "format": "raw"}, &t); err != nil {
		return virt.ImportSource{}, err
	}
	at := "/api/imagetransfers/" + url.PathEscape(t.ID)
	end := "/cancel"
	defer func() {
		tidy(ctx, func(ctx context.Context) { _, _ = o.do(ctx, http.MethodPost, at+end, map[string]any{}, nil) })
	}()
	err = wait(ctx, "The image transfer", 5*time.Minute, func() (bool, error) {
		if t.Phase == "initializing" || t.Phase == "" {
			if _, err := o.do(ctx, http.MethodGet, at, nil, &t); err != nil {
				return false, err
			}
		}
		if t.Phase != "initializing" && t.Phase != "transferring" {
			return false, sourcef("The engine does not hand out the disk (%s); its events say why.", strings.ReplaceAll(t.Phase, "_", " "))
		}
		return t.Phase == "transferring", nil
	})
	if err != nil {
		return virt.ImportSource{}, err
	}
	file := filepath.Join(dir, "disk.raw")
	var last error
	for _, address := range []string{t.Transfer, t.Proxy} { // the host itself is faster, when it can be reached
		if address == "" {
			continue
		}
		last = o.download(ctx, client, address, file, size, report)
		if last == nil {
			end = "/finalize"
			return virt.ImportSource{Path: file, Format: "raw", Done: func() { _ = os.Remove(file) }}, nil
		}
		_ = os.Remove(file)
		if ctx.Err() != nil {
			break
		}
	}
	if last == nil {
		last = sourcef("The engine names no address for the disk.")
	}
	return virt.ImportSource{}, last
}

type imageioExtent struct {
	Start  int64 `json:"start"`
	Length int64 `json:"length"`
	Zero   bool  `json:"zero"`
}

func (o *ovirt) download(ctx context.Context, client *http.Client, address, file string, size int64, report func(string)) error {
	c := &rest{name: "The disk service (ovirt-imageio)", http: client}
	var extents []imageioExtent
	if _, err := c.do(ctx, http.MethodGet, address+"/extents", nil, &extents); err != nil {
		if statusOf(err) == 0 { // it cannot be reached at all
			return err
		}
		extents = []imageioExtent{{Length: size}} // before 1.4 there were none
	}
	f, err := os.OpenFile(file, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	defer f.Close()
	const chunk = 64 << 20
	for _, e := range extents {
		if e.Start < 0 || e.Length < 0 || e.Start+e.Length > size {
			return sourcef("The disk service describes more than the disk has.")
		}
		for at := e.Start; !e.Zero && at < e.Start+e.Length; at += chunk {
			n := min(chunk, e.Start+e.Length-at)
			report(fmt.Sprintf("%d %%", at*100/size))
			if err := o.part(ctx, c, address, f, at, n); err != nil {
				return err
			}
		}
	}
	return f.Truncate(size)
}

func (o *ovirt) part(ctx context.Context, c *rest, address string, f *os.File, at, n int64) error {
	var err error
	for try := range 3 { // a long copy survives a short break
		if try > 0 {
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(pollEvery):
			}
		}
		var res *http.Response
		res, err = c.send(ctx, http.MethodGet, address, nil, http.Header{"Range": {fmt.Sprintf("bytes=%d-%d", at, at+n-1)}})
		if err == nil {
			if res.StatusCode != http.StatusPartialContent && !(at == 0 && res.ContentLength == n) {
				res.Body.Close()
				return sourcef("The disk service does not hand out parts of a disk.")
			}
			err = sparseAt(f, res.Body, at, n)
			res.Body.Close()
		}
		if err == nil || ctx.Err() != nil || errors.Is(err, os.ErrClosed) {
			break
		}
	}
	return err
}

// sparseAt writes n bytes at an offset and leaves holes where they are zero.
func sparseAt(f *os.File, r io.Reader, at, n int64) error {
	buf := make([]byte, 1<<20)
	for n > 0 {
		b := buf[:min(int64(len(buf)), n)]
		if _, err := io.ReadFull(r, b); err != nil {
			return sourcef("The copy was cut off: %v", err)
		}
		if slices.ContainsFunc(b, func(c byte) bool { return c != 0 }) {
			if _, err := f.WriteAt(b, at); err != nil {
				return err
			}
		}
		at, n = at+int64(len(b)), n-int64(len(b))
	}
	return nil
}
