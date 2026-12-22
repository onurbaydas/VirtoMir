package hypervisors

// Machines on their way between these hypervisors and QEMU/KVM. Coming here they are a source
// of internal/imports; going there internal/virt hands their disks over.

import (
	"archive/tar"
	"bufio"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/url"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"

	"gopkg.in/yaml.v3"

	"github.com/onurbaydas/virtomir/internal/imports"
	"github.com/onurbaydas/virtomir/internal/virt"
)

// Place is where a machine from QEMU/KVM goes.
type Place struct {
	Name    string `json:"name"`
	Network string `json:"network"`
	Storage string `json:"storage"`
	Group   string `json:"group"`
}

// Receiver takes machines from QEMU/KVM; it is a source for the way back, too.
type Receiver interface {
	imports.Foreign
	Receive(ctx context.Context, m imports.Outgoing, to Place, report func(string)) (id string, err error)
}

// check looks at what every receiver refuses.
func (p *Place) check(o Options, m imports.Outgoing) error {
	s := Spec{Name: p.Name, Network: p.Network, Storage: p.Storage, Group: p.Group, VCPUs: m.VCPUs, MemoryMiB: int64(m.MemoryMiB), Type: "vm"}
	if len(o.Types) == 0 {
		s.Type = ""
	}
	o.Images, o.Kernels = nil, nil
	err := s.check(o, 0, 0)
	*p = Place{Name: s.Name, Network: s.Network, Storage: s.Storage, Group: s.Group}
	return err
}

func gibOf(n int64) int64 { return (n + 1<<30 - 1) >> 30 }

const onlyMachines = "It is a container; only virtual machines can become one of QEMU/KVM."

// ---- Incus --------------------------------------------------------------------------------

// CopyList implements imports.Foreign.
func (h *incus) CopyList(ctx context.Context) ([]imports.Machine, error) {
	var is []incusInstance
	if _, err := h.call(ctx, http.MethodGet, "/1.0/instances?recursion=2&all-projects=true", nil, &is); err != nil {
		return nil, err
	}
	var env struct {
		Environment struct {
			Architecture string `json:"kernel_architecture"`
		} `json:"environment"`
	}
	if _, err := h.call(ctx, http.MethodGet, "/1.0", nil, &env); err != nil {
		return nil, err
	}
	out := []imports.Machine{}
	for _, i := range is {
		out = append(out, h.importable(i, env.Environment.Architecture))
	}
	return out, nil
}

func (h *incus) importable(i incusInstance, arch string) imports.Machine {
	x := h.machine(i)
	cfg := i.ExpandedConfig
	m := imports.Machine{ID: x.ID, Name: x.Name, Host: x.Group, State: map[string]string{"running": "running", "paused": "running", "stopped": "off"}[x.State],
		OS: "linux", VCPUs: max(1, x.VCPUs), MemoryMiB: uint64(max(1024, x.MemoryMiB)), UEFI: cfg["security.csm"] != "true"}
	if m.State == "" {
		m.State = "other"
	}
	m.SecureBoot = m.UEFI && cfg["security.secureboot"] != "false"
	if strings.Contains(strings.ToLower(cfg["image.os"]+cfg["image.description"]), "windows") {
		m.OS = "windows"
	}
	if i.Type != "virtual-machine" {
		m.Blocked = onlyMachines
	} else {
		m.Blocked = imports.WrongArch(arch)
	}
	for _, name := range sortedKeys(i.Devices) {
		switch d := i.Devices[name]; d["type"] {
		case "disk":
			if d["path"] != "/" || d["pool"] == "" {
				m.Notes = append(m.Notes, "Its extra disk "+name+" stays behind.")
				continue
			}
			size := parseSize(d["size"])
			if size == 0 {
				size = 10 << 30 // Incus' default for virtual machines
			}
			m.Disks = append(m.Disks, imports.NewDisk(name, uint64(size), x.ID, "scsi"))
		case "nic":
			net := d["network"]
			if net == "" {
				net = d["parent"]
			}
			m.NICs = append(m.NICs, imports.NewNIC(net, cfg["volatile."+name+".hwaddr"], true))
		case "tpm":
			m.TPM = true
			m.Notes = append(m.Notes, "Its TPM starts empty here: have BitLocker's recovery key at hand.")
		case "none":
		default:
			m.Notes = append(m.Notes, "The device "+name+" ("+d["type"]+") stays behind.")
		}
	}
	if m.UEFI {
		m.Notes = append(m.Notes, "Its UEFI boot entries stay behind. If it does not find its system, pick the boot file once in the firmware's menu.")
	}
	return m
}

func random() string {
	b := make([]byte, 6)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

// after runs what cleans up, also when the copy was cancelled.
func after(ctx context.Context, f func(ctx context.Context)) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Minute)
	defer cancel()
	f(ctx)
}

// CopyDisk implements imports.Foreign: the root disk of the instance ref, out of a backup.
func (h *incus) CopyDisk(ctx context.Context, ref, dir string, report func(string)) (virt.ImportSource, error) {
	name := "virtomir-" + random()
	all, err := instancePath(ref, "/backups")
	if err != nil {
		return virt.ImportSource{}, err
	}
	one, _ := instancePath(ref, "/backups/"+name)
	file, _ := instancePath(ref, "/backups/"+name+"/export")
	report("Incus writes a backup")
	err = h.change(ctx, http.MethodPost, all, map[string]any{"name": name, "instance_only": true, "optimized_storage": false, "compression_algorithm": "none",
		"expires_at": time.Now().Add(24 * time.Hour)}, nil)
	if err != nil {
		return virt.ImportSource{}, err
	}
	defer after(ctx, func(ctx context.Context) { _ = h.change(ctx, http.MethodDelete, one, nil, nil) })
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, h.base+file, nil)
	if err != nil {
		return virt.ImportSource{}, err
	}
	res, err := h.http.Do(req)
	if err != nil {
		return virt.ImportSource{}, fmt.Errorf("incus does not answer: %w", err)
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return virt.ImportSource{}, refusedf("Incus refused to hand the backup out (%s)", res.Status)
	}
	t := tar.NewReader(bufio.NewReaderSize(res.Body, 1<<20))
	for {
		e, err := t.Next()
		if errors.Is(err, io.EOF) {
			return virt.ImportSource{}, refusedf("the backup of Incus holds no disk")
		}
		if err != nil {
			return virt.ImportSource{}, refusedf("the backup of Incus broke off: %v", err)
		}
		if strings.TrimPrefix(e.Name, "./") == "backup/virtual-machine.img" {
			return imports.SaveRaw(ctx, dir, t, e.Size, false, report)
		}
	}
}

// incusMetadata is the metadata half of an image.
func incusMetadata(m imports.Outgoing) ([]byte, error) {
	raw, err := yaml.Marshal(map[string]any{"architecture": m.Arch, "creation_date": time.Now().Unix(),
		"properties": map[string]string{"description": m.Name + " from VirtoMir", "os": m.OS}})
	if err != nil {
		return nil, err
	}
	var b bytes.Buffer
	t := tar.NewWriter(&b)
	if err := t.WriteHeader(&tar.Header{Name: "metadata.yaml", Mode: 0o644, Size: int64(len(raw)), Typeflag: tar.TypeReg}); err != nil {
		return nil, err
	}
	if _, err := t.Write(raw); err != nil {
		return nil, err
	}
	return b.Bytes(), t.Close()
}

// Receive makes an image of the disk, an instance from the image, and deletes the image.
func (h *incus) Receive(ctx context.Context, m imports.Outgoing, to Place, report func(string)) (string, error) {
	if len(m.Disks) != 1 {
		return "", refusedf("Incus takes machines with one disk this way, and this one has %d; detach the others first", len(m.Disks))
	}
	o, err := h.Options(ctx)
	if err != nil {
		return "", err
	}
	if to.Group == "" {
		to.Group = "default"
	}
	if err := to.check(o, m); err != nil {
		return "", err
	}
	meta, err := incusMetadata(m)
	if err != nil {
		return "", err
	}
	report("Writing a qcow2 file")
	file, done, err := m.Disks[0].Qcow2(ctx, report)
	if err != nil {
		return "", err
	}
	defer done()
	f, err := os.Open(file)
	if err != nil {
		return "", err
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return "", err
	}
	project := "?project=" + url.QueryEscape(to.Group)
	pr, pw := io.Pipe()
	defer pr.Close()
	form := multipart.NewWriter(pw)
	go func() {
		err := func() error {
			p, err := form.CreateFormFile("metadata", "metadata.tar")
			if err != nil {
				return err
			}
			if _, err := p.Write(meta); err != nil {
				return err
			}
			if p, err = form.CreateFormFile("rootfs.img", "disk.qcow2"); err != nil {
				return err
			}
			if _, err := io.Copy(p, &told{r: f, total: st.Size(), what: "To Incus", report: report}); err != nil {
				return err
			}
			return form.Close()
		}()
		pw.CloseWithError(err)
	}()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, h.base+"/1.0/images"+project, pr)
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", form.FormDataContentType())
	res, err := h.http.Do(req)
	if err != nil {
		return "", fmt.Errorf("incus does not answer: %w", err)
	}
	defer res.Body.Close()
	var r incusReply
	if err := json.NewDecoder(io.LimitReader(res.Body, 16<<20)).Decode(&r); err != nil {
		return "", fmt.Errorf("incus answered %s with something else than JSON", res.Status)
	}
	if r.Type == "error" {
		return "", refusedf("%s", r.Error)
	}
	fingerprint, err := h.imageOf(ctx, r.Operation, report)
	if err != nil {
		return "", err
	}
	defer after(ctx, func(ctx context.Context) {
		_ = h.change(ctx, http.MethodDelete, "/1.0/images/"+url.PathEscape(fingerprint)+project, nil, nil)
	})
	report("Creating " + to.Name + "…")
	config := map[string]string{"limits.cpu": strconv.Itoa(m.VCPUs), "limits.memory": fmt.Sprintf("%dMiB", m.MemoryMiB), "security.secureboot": strconv.FormatBool(m.UEFI && m.SecureBoot)}
	if !m.UEFI {
		config["security.csm"] = "true"
	}
	devices := map[string]any{"root": map[string]string{"type": "disk", "path": "/", "pool": to.Storage, "size": fmt.Sprintf("%dGiB", gibOf(m.Disks[0].Size))},
		"eth0": map[string]string{"type": "nic", "network": to.Network}}
	if m.TPM {
		devices["vtpm"] = map[string]string{"type": "tpm"}
	}
	err = h.change(ctx, http.MethodPost, "/1.0/instances"+project, map[string]any{"name": to.Name, "type": "virtual-machine", "profiles": []string{}, "config": config, "devices": devices,
		"source": map[string]string{"type": "image", "fingerprint": fingerprint}}, report)
	if err != nil {
		return "", err
	}
	return to.Group + ":" + to.Name, nil
}

// imageOf waits for an upload to become an image.
func (h *incus) imageOf(ctx context.Context, operation string, report func(string)) (string, error) {
	report("Incus unpacks the image")
	for {
		var op struct {
			Status   string `json:"status"`
			Err      string `json:"err"`
			Metadata struct {
				Fingerprint string `json:"fingerprint"`
			} `json:"metadata"`
		}
		if _, err := h.call(ctx, http.MethodGet, operation+"/wait?timeout=10", nil, &op); err != nil {
			return "", err
		}
		switch {
		case op.Status == "Success" && op.Metadata.Fingerprint != "":
			return op.Metadata.Fingerprint, nil
		case op.Status == "Success", op.Status == "Failure", op.Status == "Cancelled":
			return "", refusedf("Incus did not take the image: %s", op.Err)
		}
	}
}

// told reports how much was read.
type told struct {
	r        io.Reader
	n, total int64
	what     string
	last     time.Time
	report   func(string)
}

func (t *told) Read(p []byte) (int, error) {
	n, err := t.r.Read(p)
	t.n += int64(n)
	if time.Since(t.last) > time.Second && t.total > 0 {
		t.last = time.Now()
		t.report(fmt.Sprintf("%s: %d %%", t.what, t.n*100/t.total))
	}
	return n, err
}

// ---- KubeVirt ------------------------------------------------------------------------------

type kubeDisk struct {
	Name      string         `json:"name"`
	BootOrder int            `json:"bootOrder"`
	Disk      map[string]any `json:"disk"`
}

type kubeMoving struct {
	Spec struct {
		Template struct {
			Spec struct {
				Architecture string `json:"architecture"`
				Domain       struct {
					Firmware struct {
						Bootloader struct {
							EFI *struct {
								SecureBoot *bool `json:"secureBoot"`
							} `json:"efi"`
						} `json:"bootloader"`
					} `json:"firmware"`
					Devices struct {
						Disks      []kubeDisk `json:"disks"`
						Interfaces []struct {
							Name  string `json:"name"`
							Model string `json:"model"`
							MAC   string `json:"macAddress"`
						} `json:"interfaces"`
						TPM *struct{} `json:"tpm"`
					} `json:"devices"`
					Features struct {
						HyperV *struct{} `json:"hyperv"`
					} `json:"features"`
				} `json:"domain"`
				Networks []struct {
					Name   string `json:"name"`
					Multus *struct {
						Network string `json:"networkName"`
					} `json:"multus"`
				} `json:"networks"`
				Volumes []struct {
					Name  string `json:"name"`
					Claim *struct {
						Name string `json:"claimName"`
					} `json:"persistentVolumeClaim"`
					Data *struct {
						Name string `json:"name"`
					} `json:"dataVolume"`
				} `json:"volumes"`
			} `json:"spec"`
		} `json:"template"`
	} `json:"spec"`
}

// CopyList implements imports.Foreign.
func (h *kubeVirt) CopyList(ctx context.Context) ([]imports.Machine, error) {
	c, err := h.client()
	if err != nil {
		return nil, err
	}
	var raw struct{ Items []json.RawMessage }
	if err := c.call(ctx, http.MethodGet, "/apis/kubevirt.io/v1/virtualmachines", nil, &raw); err != nil {
		return nil, err
	}
	var claims struct {
		Items []struct {
			Metadata struct{ Name, Namespace string } `json:"metadata"`
			Status   struct {
				Capacity map[string]string `json:"capacity"`
			} `json:"status"`
		}
	}
	if err := c.call(ctx, http.MethodGet, "/api/v1/persistentvolumeclaims", nil, &claims); err != nil {
		return nil, err
	}
	sizes := map[string]int64{}
	for _, p := range claims.Items {
		sizes[p.Metadata.Namespace+"/"+p.Metadata.Name] = kubeQuantity(p.Status.Capacity["storage"])
	}
	out := []imports.Machine{}
	for _, r := range raw.Items {
		var v kubeVM
		var k kubeMoving
		if err := errors.Join(json.Unmarshal(r, &v), json.Unmarshal(r, &k)); err != nil {
			return nil, err
		}
		out = append(out, kubeImportable(v, k, sizes))
	}
	return out, nil
}

func kubeImportable(v kubeVM, k kubeMoving, sizes map[string]int64) imports.Machine {
	x := v.machine(kubeVMI{})
	s := k.Spec.Template.Spec
	m := imports.Machine{ID: x.ID, Name: x.Name, Host: x.Group, State: map[string]string{"running": "running", "stopped": "off"}[x.State], OS: "linux",
		VCPUs: x.VCPUs, MemoryMiB: uint64(max(256, x.MemoryMiB)), TPM: s.Domain.Devices.TPM != nil}
	if m.State == "" {
		m.State = "other"
	}
	if s.Domain.Features.HyperV != nil {
		m.OS = "windows"
	}
	if e := s.Domain.Firmware.Bootloader.EFI; e != nil {
		m.UEFI, m.SecureBoot = true, e.SecureBoot == nil || *e.SecureBoot
	}
	arch := map[string]string{"": "x86_64", "amd64": "x86_64", "arm64": "aarch64"}[s.Architecture]
	if arch == "" {
		arch = s.Architecture
	}
	m.Blocked = imports.WrongArch(arch)
	if m.TPM {
		m.Notes = append(m.Notes, "Its TPM starts empty here: have BitLocker's recovery key at hand.")
	}
	disks := slices.Clone(s.Domain.Devices.Disks)
	slices.SortStableFunc(disks, func(a, b kubeDisk) int { // 0: no order of its own, after the others
		oa, ob := a.BootOrder, b.BootOrder
		if oa == 0 {
			oa = 1 << 20
		}
		if ob == 0 {
			ob = 1 << 20
		}
		return oa - ob
	})
	for _, d := range disks {
		if d.Disk == nil {
			continue // a CD or a LUN
		}
		for _, vol := range s.Volumes {
			if vol.Name != d.Name {
				continue
			}
			claim := ""
			if vol.Claim != nil {
				claim = vol.Claim.Name
			} else if vol.Data != nil {
				claim = vol.Data.Name
			}
			if claim == "" {
				if !strings.HasPrefix(d.Name, "cloudinit") {
					m.Notes = append(m.Notes, "The disk "+d.Name+" lives only as long as the machine runs in the cluster, and stays behind.")
				}
				continue
			}
			bus, _ := d.Disk["bus"].(string)
			if bus != "virtio" && bus != "scsi" {
				bus = "sata"
			}
			m.Disks = append(m.Disks, imports.NewDisk(d.Name, uint64(sizes[x.Group+"/"+claim]), x.ID+"/"+claim, bus))
		}
	}
	for _, n := range s.Domain.Devices.Interfaces {
		net := "pod network"
		for _, w := range s.Networks {
			if w.Name == n.Name && w.Multus != nil {
				net = w.Multus.Network
			}
		}
		m.NICs = append(m.NICs, imports.NewNIC(net, n.MAC, n.Model == "" || n.Model == "virtio"))
	}
	return m
}

type kubeExport struct {
	Status struct {
		Phase   string `json:"phase"`
		Service string `json:"serviceName"`
		Links   struct {
			Internal *kubeLinks `json:"internal"`
			External *kubeLinks `json:"external"`
		} `json:"links"`
		Conditions []struct {
			Type, Status, Message string
		} `json:"conditions"`
	} `json:"status"`
}

type kubeLinks struct {
	Cert    string `json:"cert"`
	Volumes []struct {
		Name    string `json:"name"`
		Formats []struct {
			Format string `json:"format"`
			URL    string `json:"url"`
		} `json:"formats"`
	} `json:"volumes"`
}

// link finds the disk of a claim, compressed if it can be.
func (l *kubeLinks) link(claim string) (address string, zipped bool) {
	if l == nil {
		return "", false
	}
	for _, v := range l.Volumes {
		if v.Name != claim {
			continue
		}
		for _, f := range v.Formats {
			switch f.Format {
			case "gzip":
				return f.URL, true
			case "raw":
				address = f.URL
			}
		}
	}
	return address, false
}

// CopyDisk implements imports.Foreign: ref is namespace:machine/claim. KubeVirt's export
// server hands the disk out; where it has no address outside the cluster, the way leads
// through the Kubernetes API server.
func (h *kubeVirt) CopyDisk(ctx context.Context, ref, dir string, report func(string)) (virt.ImportSource, error) {
	c, err := h.client()
	if err != nil {
		return virt.ImportSource{}, err
	}
	id, claim, _ := strings.Cut(ref, "/")
	ns, vm, _ := strings.Cut(id, ":")
	name, token := "virtomir-"+random(), random()+random()+random()+random()
	secrets := "/api/v1/namespaces/" + url.PathEscape(ns) + "/secrets"
	exports := "/apis/export.kubevirt.io/v1beta1/namespaces/" + url.PathEscape(ns) + "/virtualmachineexports"
	if err := c.call(ctx, http.MethodPost, secrets, map[string]any{"metadata": map[string]string{"name": name}, "stringData": map[string]string{"token": token}}, nil); err != nil {
		return virt.ImportSource{}, err
	}
	defer after(ctx, func(ctx context.Context) {
		_ = c.call(ctx, http.MethodDelete, exports+"/"+name, nil, nil)
		_ = c.call(ctx, http.MethodDelete, secrets+"/"+name, nil, nil)
	})
	report("KubeVirt prepares the disk")
	err = c.call(ctx, http.MethodPost, exports, map[string]any{"apiVersion": "export.kubevirt.io/v1beta1", "kind": "VirtualMachineExport", "metadata": map[string]string{"name": name},
		"spec": map[string]any{"tokenSecretRef": name, "ttlDuration": "24h", "source": map[string]string{"apiGroup": "kubevirt.io", "kind": "VirtualMachine", "name": vm}}}, nil)
	if err != nil {
		return virt.ImportSource{}, err
	}
	var e kubeExport
	err = waitFor(ctx, 10*time.Minute, func() (bool, error) {
		err := c.call(ctx, http.MethodGet, exports+"/"+name, nil, &e)
		return e.Status.Phase == "Ready", err
	})
	if err != nil {
		why := ""
		for _, x := range e.Status.Conditions {
			if x.Status != "True" && x.Message != "" {
				why = ": " + x.Message
			}
		}
		return virt.ImportSource{}, fmt.Errorf("KubeVirt's export does not become ready%s: %w", why, err)
	}
	address, zipped := e.Status.Links.External.link(claim)
	client := c.ws
	if address != "" {
		client = trusting(e.Status.Links.External.Cert)
	} else if address, zipped = e.Status.Links.Internal.link(claim); address != "" {
		u, err := url.Parse(address)
		if err != nil {
			return virt.ImportSource{}, err
		}
		service, _, _ := strings.Cut(u.Hostname(), ".")
		address = c.server + "/api/v1/namespaces/" + url.PathEscape(ns) + "/services/https:" + url.PathEscape(service) + ":443/proxy" + u.EscapedPath()
	} else {
		return virt.ImportSource{}, refusedf("KubeVirt offers the disk %s only as files, not as a disk", claim)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, address, nil)
	if err != nil {
		return virt.ImportSource{}, err
	}
	req.Header.Set("X-Kubevirt-Export-Token", token)
	if client == c.ws && c.token != "" {
		req.Header.Set("Authorization", "Bearer "+c.token)
	}
	res, err := client.Do(req)
	if err != nil {
		return virt.ImportSource{}, fmt.Errorf("the disk cannot be fetched: %w", err)
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return virt.ImportSource{}, refusedf("KubeVirt refused to hand the disk out (%s)", res.Status)
	}
	return imports.SaveRaw(ctx, dir, res.Body, 0, zipped, report)
}

// trusting is a client for the certificate a cluster names, or the usual authorities.
func trusting(ca string) *http.Client {
	conf := &tls.Config{MinVersion: tls.VersionTLS12}
	if pool, err := x509.SystemCertPool(); err == nil {
		pool.AppendCertsFromPEM([]byte(ca))
		conf.RootCAs = pool
	}
	return &http.Client{Transport: &http.Transport{TLSClientConfig: conf, Proxy: http.ProxyFromEnvironment, TLSHandshakeTimeout: 10 * time.Second, DisableKeepAlives: true}}
}

var pollEvery = 2 * time.Second // shorter in tests

func waitFor(ctx context.Context, most time.Duration, f func() (bool, error)) error {
	ctx, cancel := context.WithTimeout(ctx, most)
	defer cancel()
	for {
		if ok, err := f(); ok || err != nil {
			return err
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(pollEvery):
		}
	}
}

// Receive uploads the disks into data volumes and defines the machine, switched off.
func (h *kubeVirt) Receive(ctx context.Context, m imports.Outgoing, to Place, report func(string)) (string, error) {
	c, err := h.client()
	if err != nil {
		return "", err
	}
	o, err := h.Options(ctx)
	if err != nil {
		return "", err
	}
	if err := to.check(o, m); err != nil {
		return "", err
	}
	var conf struct {
		Status struct {
			Proxy *string `json:"uploadProxyURL"`
			CA    *string `json:"uploadProxyCA"`
		} `json:"status"`
	}
	if err := c.call(ctx, http.MethodGet, "/apis/cdi.kubevirt.io/v1beta1/cdiconfigs/config", nil, &conf); err != nil {
		return "", err
	}
	if conf.Status.Proxy == nil || *conf.Status.Proxy == "" {
		return "", refusedf("the cluster does not take uploads from outside yet: give the service cdi-uploadproxy an address (Ingress, Route or LoadBalancer) and name it in the CDI resource as spec.config.uploadProxyURLOverride")
	}
	proxy := *conf.Status.Proxy
	if !strings.Contains(proxy, "://") {
		proxy = "https://" + proxy
	}
	ca := ""
	if conf.Status.CA != nil {
		ca = *conf.Status.CA
		if b, err := base64.StdEncoding.DecodeString(ca); err == nil {
			ca = string(b)
		}
	}
	upload := trusting(ca)
	ns := url.PathEscape(to.Group)
	dvs := "/apis/cdi.kubevirt.io/v1beta1/namespaces/" + ns + "/datavolumes"
	var made []string
	fail := func(err error) (string, error) {
		after(ctx, func(ctx context.Context) {
			for _, d := range made {
				_ = c.call(ctx, http.MethodDelete, dvs+"/"+d, nil, nil)
			}
		})
		return "", err
	}
	disks, volumes := []any{}, []any{}
	for i, d := range m.Disks {
		name := fmt.Sprintf("%s-%d", to.Name, i)
		storage := map[string]any{"resources": map[string]any{"requests": map[string]string{"storage": fmt.Sprintf("%dGi", gibOf(d.Size))}}}
		if to.Storage != "" {
			storage["storageClassName"] = to.Storage
		}
		err := c.call(ctx, http.MethodPost, dvs, map[string]any{"apiVersion": "cdi.kubevirt.io/v1beta1", "kind": "DataVolume",
			"metadata": map[string]any{"name": name, "annotations": map[string]string{"cdi.kubevirt.io/storage.bind.immediate.requested": "true"}},
			"spec":     map[string]any{"source": map[string]any{"upload": map[string]any{}}, "storage": storage}}, nil)
		if err != nil {
			return fail(err)
		}
		made = append(made, name)
		phase := func(want string) error {
			var dv struct {
				Status struct {
					Phase string `json:"phase"`
				} `json:"status"`
			}
			err := waitFor(ctx, 30*time.Minute, func() (bool, error) {
				err := c.call(ctx, http.MethodGet, dvs+"/"+name, nil, &dv)
				if err == nil && dv.Status.Phase == "Failed" {
					err = refusedf("the cluster gave up on it")
				}
				return dv.Status.Phase == want, err
			})
			if err != nil {
				return fmt.Errorf("the volume %s stays %s: %w", name, dv.Status.Phase, err)
			}
			return nil
		}
		report("The cluster makes the volume " + name)
		if err := phase("UploadReady"); err != nil {
			return fail(err)
		}
		if err := c.upload(ctx, upload, proxy, ns, name, d, fmt.Sprintf("Disk %d of %d", i+1, len(m.Disks)), report); err != nil {
			return fail(err)
		}
		report("The cluster takes the disk over")
		if err := phase("Succeeded"); err != nil {
			return fail(err)
		}
		bus := "sata"
		if d.Bus == "virtio" || d.Bus == "scsi" {
			bus = d.Bus
		}
		disks = append(disks, map[string]any{"name": name, "bootOrder": i + 1, "disk": map[string]string{"bus": bus}})
		volumes = append(volumes, map[string]any{"name": name, "dataVolume": map[string]string{"name": name}})
	}
	if err := c.call(ctx, http.MethodPost, "/apis/kubevirt.io/v1/namespaces/"+ns+"/virtualmachines", kubeMachine(m, to, disks, volumes), nil); err != nil {
		return fail(err)
	}
	return to.Group + ":" + to.Name, nil
}

func kubeMachine(m imports.Outgoing, to Place, disks, volumes []any) map[string]any {
	devices := map[string]any{"disks": disks, "interfaces": []any{map[string]any{"name": "default", "masquerade": map[string]any{}}}, "rng": map[string]any{}}
	if m.OS == "windows" {
		devices["interfaces"] = []any{map[string]any{"name": "default", "masquerade": map[string]any{}, "model": "e1000e"}}
	}
	if m.TPM {
		devices["tpm"] = map[string]any{}
	}
	domain := map[string]any{"cpu": map[string]any{"cores": m.VCPUs}, "memory": map[string]any{"guest": fmt.Sprintf("%dMi", m.MemoryMiB)}, "devices": devices}
	if m.UEFI {
		domain["firmware"] = map[string]any{"bootloader": map[string]any{"efi": map[string]any{"secureBoot": m.SecureBoot}}}
		if m.SecureBoot {
			domain["features"] = map[string]any{"smm": map[string]any{"enabled": true}}
		}
	}
	spec := map[string]any{"domain": domain, "volumes": volumes, "networks": []any{map[string]any{"name": "default", "pod": map[string]any{}}}}
	if m.Arch == "aarch64" {
		spec["architecture"] = "arm64"
	}
	return map[string]any{"apiVersion": "kubevirt.io/v1", "kind": "VirtualMachine", "metadata": map[string]any{"name": to.Name, "namespace": to.Group},
		"spec": map[string]any{"runStrategy": "Halted", "template": map[string]any{"metadata": map[string]any{"labels": map[string]string{"kubevirt.io/domain": to.Name}}, "spec": spec}}}
}

// upload sends one disk, compressed, through CDI's proxy.
func (c *kubeClient) upload(ctx context.Context, client *http.Client, proxy, ns, claim string, d imports.OutgoingDisk, what string, report func(string)) error {
	var token struct {
		Status struct {
			Token string `json:"token"`
		} `json:"status"`
	}
	if err := c.call(ctx, http.MethodPost, "/apis/upload.cdi.kubevirt.io/v1beta1/namespaces/"+ns+"/uploadtokenrequests", map[string]any{"apiVersion": "upload.cdi.kubevirt.io/v1beta1", "kind": "UploadTokenRequest",
		"metadata": map[string]string{"name": claim}, "spec": map[string]string{"pvcName": claim}}, &token); err != nil {
		return err
	}
	pr, pw := io.Pipe()
	defer pr.Close()
	go func() {
		z, _ := gzip.NewWriterLevel(pw, gzip.BestSpeed)
		_, err := io.Copy(z, &told{r: d.Reader(), total: d.Size, what: what, report: report})
		if err == nil {
			err = z.Close()
		}
		pw.CloseWithError(err)
	}()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimRight(proxy, "/")+"/v1beta1/upload", pr)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+token.Status.Token)
	req.Header.Set("Content-Type", "application/octet-stream")
	res, err := client.Do(req)
	if err != nil {
		return fmt.Errorf("the upload to %s broke off: %w", proxy, err)
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		b, _ := io.ReadAll(io.LimitReader(res.Body, 500))
		return refusedf("the cluster refused the upload (%s): %s", res.Status, strings.TrimSpace(string(b)))
	}
	return nil
}
