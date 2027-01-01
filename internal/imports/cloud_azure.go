package imports

// Azure: managed disks are read and written directly through the short-lived address the
// platform gives for one, as a fixed VHD, so it takes no storage account.

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/binary"
	"encoding/xml"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"golang.org/x/sync/errgroup"

	"github.com/onurbaydas/virtomir/internal/virt"
)

type azureCloud struct {
	rest
	c     Cloud
	token string
	until time.Time
	sizes map[string]int64 // disk ID → bytes
}

const (
	azureCompute = "api-version=2024-07-01"
	azureDisks   = "api-version=2024-03-02"
	azureNetwork = "api-version=2024-05-01"
)

func newAzure(c Cloud) *azureCloud {
	a := &azureCloud{rest: rest{name: "Azure", base: "https://management.azure.com", http: cloudHTTP()}, c: c}
	a.head = func(h http.Header) { h.Set("Authorization", "Bearer "+a.token) }
	return a
}

func (a *azureCloud) close() { a.http.CloseIdleConnections() }

func (a *azureCloud) signIn(ctx context.Context) error {
	if time.Until(a.until) > 5*time.Minute {
		return nil
	}
	login := &rest{name: "Azure's sign-in", http: a.http}
	var got struct {
		Token   string `json:"access_token"`
		Expires int    `json:"expires_in"`
	}
	_, err := login.do(ctx, http.MethodPost, "https://login.microsoftonline.com/"+url.PathEscape(a.c.Tenant)+"/oauth2/v2.0/token",
		url.Values{"grant_type": {"client_credentials"}, "client_id": {a.c.ID}, "client_secret": {strings.TrimSpace(a.c.Secret)}, "scope": {"https://management.azure.com/.default"}}, &got)
	if err != nil {
		return err
	}
	a.token, a.until = got.Token, time.Now().Add(time.Duration(got.Expires)*time.Second)
	return nil
}

func (a *azureCloud) call(ctx context.Context, method, path string, body, into any) (http.Header, error) {
	if err := a.signIn(ctx); err != nil {
		return nil, err
	}
	var h http.Header
	err := retry(ctx, func() (err error) { h, err = a.do(ctx, method, path, body, into); return err })
	return h, err
}

func azurePages[T any](ctx context.Context, a *azureCloud, path string) ([]T, error) {
	var all []T
	for path != "" {
		var got struct {
			Value []T    `json:"value"`
			Next  string `json:"nextLink"`
		}
		if _, err := a.call(ctx, http.MethodGet, path, nil, &got); err != nil {
			return nil, err
		}
		all = append(all, got.Value...)
		path = got.Next
		if path != "" && !strings.HasPrefix(path, a.base+"/") {
			return nil, sourcef("Azure continues a list at another address.")
		}
	}
	return all, nil
}

type azureRef struct {
	ID string `json:"id"`
}

type azureVMDisk struct {
	Name    string   `json:"name"`
	OS      string   `json:"osType"`
	LUN     int      `json:"lun"`
	Managed azureRef `json:"managedDisk"`
}

type azureVM struct {
	ID         string `json:"id"`
	Name       string `json:"name"`
	Location   string `json:"location"`
	Properties struct {
		Hardware struct {
			Size string `json:"vmSize"`
		} `json:"hardwareProfile"`
		Storage struct {
			OS   azureVMDisk   `json:"osDisk"`
			Data []azureVMDisk `json:"dataDisks"`
		} `json:"storageProfile"`
		Network struct {
			NICs []azureRef `json:"networkInterfaces"`
		} `json:"networkProfile"`
		Security struct {
			Type string `json:"securityType"`
			UEFI struct {
				SecureBoot bool `json:"secureBootEnabled"`
				TPM        bool `json:"vTpmEnabled"`
			} `json:"uefiSettings"`
		} `json:"securityProfile"`
	} `json:"properties"`
	power string
}

type azureDisk struct {
	ID         string `json:"id"`
	Properties struct {
		Generation string `json:"hyperVGeneration"`
		Bytes      int64  `json:"diskSizeBytes"`
		Supported  struct {
			Arch string `json:"architecture"`
		} `json:"supportedCapabilities"`
	} `json:"properties"`
}

type azureNIC struct {
	ID         string `json:"id"`
	Properties struct {
		MAC string `json:"macAddress"`
		IPs []struct {
			Properties struct {
				Subnet azureRef `json:"subnet"`
			} `json:"properties"`
		} `json:"ipConfigurations"`
	} `json:"properties"`
}

type azureSize struct {
	Name  string `json:"name"`
	Cores int    `json:"numberOfCores"`
	MiB   uint64 `json:"memoryInMB"`
}

func (a *azureCloud) list(ctx context.Context) ([]Machine, error) {
	sub := "/subscriptions/" + url.PathEscape(a.c.Project) + "/providers/"
	vms, err := azurePages[azureVM](ctx, a, sub+"Microsoft.Compute/virtualMachines?"+azureCompute)
	if err != nil {
		return nil, err
	}
	disks, err := azurePages[azureDisk](ctx, a, sub+"Microsoft.Compute/disks?"+azureDisks)
	if err != nil {
		return nil, err
	}
	nics, err := azurePages[azureNIC](ctx, a, sub+"Microsoft.Network/networkInterfaces?"+azureNetwork)
	if err != nil {
		return nil, err
	}
	a.sizes = map[string]int64{}
	for _, d := range disks {
		a.sizes[strings.ToLower(d.ID)] = d.Properties.Bytes
	}
	sizes := map[string]azureSize{}
	seen := map[string]bool{}
	for _, v := range vms {
		if seen[v.Location] {
			continue
		}
		seen[v.Location] = true
		all, err := azurePages[azureSize](ctx, a, sub+"Microsoft.Compute/locations/"+url.PathEscape(v.Location)+"/vmSizes?"+azureCompute)
		if err != nil {
			return nil, err
		}
		for _, s := range all {
			sizes[strings.ToLower(s.Name)] = s
		}
	}
	if err := a.signIn(ctx); err != nil { // not from several goroutines
		return nil, err
	}
	g, up := errgroup.WithContext(ctx)
	g.SetLimit(8)
	for i := range vms {
		g.Go(func() error {
			var view struct {
				Statuses []struct {
					Code string `json:"code"`
				} `json:"statuses"`
			}
			if err := retry(up, func() error {
				_, err := a.do(up, http.MethodGet, vms[i].ID+"/instanceView?"+azureCompute, nil, &view)
				return err
			}); err != nil {
				return err
			}
			for _, s := range view.Statuses {
				if p, ok := strings.CutPrefix(s.Code, "PowerState/"); ok {
					vms[i].power = p
				}
			}
			return nil
		})
	}
	if err := g.Wait(); err != nil {
		return nil, err
	}
	return azureMachines(vms, disks, nics, sizes), nil
}

func azureMachines(vms []azureVM, disks []azureDisk, nics []azureNIC, sizes map[string]azureSize) []Machine {
	disk := func(id string) (d azureDisk) {
		for _, x := range disks {
			if strings.EqualFold(x.ID, id) {
				return x
			}
		}
		return d
	}
	var ms []Machine
	for _, v := range vms {
		p := v.Properties
		size := sizes[strings.ToLower(p.Hardware.Size)]
		os := disk(p.Storage.OS.Managed.ID)
		m := Machine{ID: v.ID, Name: v.Name, Host: v.Location, State: "other", OS: map[string]string{"Windows": "windows", "Linux": "linux"}[p.Storage.OS.OS],
			VCPUs: max(1, size.Cores), MemoryMiB: max(1024, size.MiB), UEFI: os.Properties.Generation == "V2", SecureBoot: p.Security.UEFI.SecureBoot, TPM: p.Security.UEFI.TPM}
		switch v.power {
		case "deallocated":
			m.State = "off"
		case "running", "starting":
			m.State = "running"
		case "stopped":
			m.Blocked = "It is shut down, but Azure still keeps its hardware: stop it in the portal, so that it reads \"Stopped (deallocated)\"."
		}
		if p.Security.Type == "ConfidentialVM" {
			m.Blocked = "It is a confidential machine, whose disk only starts on Azure's hardware."
		}
		if os.Properties.Supported.Arch == "Arm64" {
			m.Blocked = wrongArch("aarch64")
		} else if w := wrongArch("x86_64"); w != "" {
			m.Blocked = w
		}
		data := slices.Clone(p.Storage.Data)
		slices.SortFunc(data, func(a, b azureVMDisk) int { return a.LUN - b.LUN })
		for _, d := range append([]azureVMDisk{p.Storage.OS}, data...) {
			if d.Managed.ID == "" {
				m.Blocked = "The disk " + d.Name + " is not a managed disk."
			}
			m.Disks = append(m.Disks, Disk{Name: d.Name, CapacityBytes: uint64(disk(d.Managed.ID).Properties.Bytes), ref: d.Managed.ID, bus: "sata"})
		}
		for _, n := range p.Network.NICs {
			for _, x := range nics {
				if !strings.EqualFold(x.ID, n.ID) {
					continue
				}
				network := "network"
				if len(x.Properties.IPs) > 0 { // …/virtualNetworks/<net>/subnets/<subnet>
					if f := strings.Split(x.Properties.IPs[0].Properties.Subnet.ID, "/"); len(f) > 3 {
						network = f[len(f)-3] + " / " + f[len(f)-1]
					}
				}
				m.NICs = append(m.NICs, NIC{Network: network, MAC: macFrom(x.Properties.MAC)})
			}
		}
		desktopNotes(&m)
		ms = append(ms, m)
	}
	return ms
}

// access opens a disk; the address is a secret for as long as it lives.
func (a *azureCloud) access(ctx context.Context, disk, how string) (string, error) {
	h, err := a.call(ctx, http.MethodPost, disk+"/beginGetAccess?"+azureDisks, map[string]any{"access": how, "durationInSeconds": 86400}, nil)
	if err != nil {
		return "", err
	}
	var got struct {
		SAS   string `json:"accessSAS"`
		Upper string `json:"accessSas"`
	}
	err = a.async(ctx, h, &got)
	if err == nil && got.SAS+got.Upper == "" {
		err = sourcef("Azure gives no address for the disk.")
	}
	if got.SAS == "" {
		got.SAS = got.Upper
	}
	return got.SAS, err
}

func (a *azureCloud) endAccess(ctx context.Context, disk string) error {
	h, err := a.call(ctx, http.MethodPost, disk+"/endGetAccess?"+azureDisks, nil, nil)
	if err != nil {
		return err
	}
	return a.async(ctx, h, nil)
}

// async follows an operation to its end.
func (a *azureCloud) async(ctx context.Context, h http.Header, into any) error {
	at := h.Get("Location")
	if at == "" {
		at = h.Get("Azure-Asyncoperation")
		into = nil
	}
	if at == "" {
		return nil
	}
	if !strings.HasPrefix(at, a.base+"/") {
		return sourcef("Azure continues at another address.")
	}
	return wait(ctx, "Azure", time.Hour, func() (bool, error) {
		if err := a.signIn(ctx); err != nil {
			return false, err
		}
		ctx, cancel := context.WithTimeout(ctx, time.Minute)
		defer cancel()
		res, err := a.send(ctx, http.MethodGet, at, nil, nil)
		if err != nil {
			return false, err
		}
		defer res.Body.Close()
		raw, err := io.ReadAll(io.LimitReader(res.Body, 1<<20))
		if err != nil {
			return false, sourcef("Azure broke off: %v", err)
		}
		if res.StatusCode == http.StatusAccepted {
			return false, nil
		}
		s := struct {
			Status string `json:"status"`
		}{}
		_ = decodeJSON(raw, &s)
		switch s.Status {
		case "InProgress", "Running", "Accepted", "Updating":
			return false, nil
		case "Failed", "Canceled":
			return false, sourcef("Azure: %s", plain(raw))
		}
		if into != nil {
			return true, decodeJSON(raw, into)
		}
		return true, nil
	})
}

func (a *azureCloud) blob(ctx context.Context, method, sas, query string, head http.Header, body []byte) (*http.Response, error) {
	u, err := url.Parse(sas)
	if err != nil || u.Scheme != "https" {
		return nil, sourcef("Azure gives an address that cannot be used.")
	}
	if query != "" {
		u.RawQuery += "&" + query
	}
	var in io.Reader
	if body != nil {
		in = bytes.NewReader(body)
	}
	req, err := http.NewRequestWithContext(ctx, method, u.String(), in)
	if err != nil {
		return nil, sourcef("Azure gives an address that cannot be used.")
	}
	req.Header.Set("X-Ms-Version", "2021-12-02")
	for k, v := range head {
		req.Header[k] = v
	}
	res, err := a.http.Do(req)
	if err != nil {
		return nil, cleanHTTP(err, "Azure's storage")
	}
	if res.StatusCode >= 300 {
		raw, _ := io.ReadAll(io.LimitReader(res.Body, 64<<10))
		res.Body.Close()
		return nil, &answerError{res.StatusCode, "Azure's storage answered " + res.Status + ": " + plain(raw)}
	}
	return res, nil
}

func (a *azureCloud) fetch(ctx context.Context, ref, dir string, report func(string)) (virt.ImportSource, error) {
	sas, err := a.access(ctx, ref, "Read")
	if err != nil {
		return virt.ImportSource{}, err
	}
	defer tidy(ctx, func(ctx context.Context) { _ = a.endAccess(ctx, ref) })
	res, err := a.blob(ctx, http.MethodHead, sas, "", nil, nil)
	if err != nil {
		return virt.ImportSource{}, err
	}
	res.Body.Close()
	size := res.ContentLength - 512 // the footer of a fixed VHD
	if size <= 0 {
		return virt.ImportSource{}, sourcef("Azure does not say how large the disk is.")
	}
	var pages struct {
		Ranges []struct {
			Start int64 `xml:"Start"`
			End   int64 `xml:"End"`
		} `xml:"PageRange"`
	}
	if res, err = a.blob(ctx, http.MethodGet, sas, "comp=pagelist", nil, nil); err == nil {
		err = xml.NewDecoder(io.LimitReader(res.Body, 256<<20)).Decode(&pages)
		res.Body.Close()
	}
	var data []Run
	if err != nil {
		data = []Run{{0, size}} // all of it, then
	}
	for _, r := range pages.Ranges {
		if r.Start < size {
			data = append(data, Run{r.Start, min(r.End+1, size) - r.Start})
		}
	}
	file := filepath.Join(dir, "disk.raw")
	f, err := os.OpenFile(file, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return virt.ImportSource{}, err
	}
	const part = 8 << 20
	say := progress("From Azure", size, report)
	g, up := errgroup.WithContext(ctx)
	g.SetLimit(8)
	err = blocks(data, size, part, func(i int64) error {
		if up.Err() != nil {
			return up.Err()
		}
		say(i * part)
		g.Go(func() error {
			return retry(up, func() error {
				n := min(part, size-i*part)
				res, err := a.blob(up, http.MethodGet, sas, "", http.Header{"X-Ms-Range": {fmt.Sprintf("bytes=%d-%d", i*part, i*part+n-1)}}, nil)
				if err != nil {
					return err
				}
				defer res.Body.Close()
				if err := sparseAt(f, res.Body, i*part, n); err != nil {
					return &answerError{http.StatusServiceUnavailable, err.Error()}
				}
				return nil
			})
		})
		return nil
	})
	if werr := g.Wait(); werr != nil {
		err = werr
	}
	if err == nil {
		err = f.Truncate(size)
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		_ = os.Remove(file)
		return virt.ImportSource{}, err
	}
	return virt.ImportSource{Path: file, Format: "raw", Done: func() { _ = os.Remove(file) }}, nil
}

// vhdFooter ends a fixed VHD of size bytes.
func vhdFooter(size int64, now time.Time) []byte {
	b := make([]byte, 512)
	copy(b, "conectix")
	be := binary.BigEndian
	be.PutUint32(b[8:], 2)
	be.PutUint32(b[12:], 0x00010000)
	be.PutUint64(b[16:], ^uint64(0)) // no dynamic header
	be.PutUint32(b[24:], uint32(now.Unix()-946684800))
	copy(b[28:], "vtmr")
	be.PutUint32(b[32:], 0x00010000)
	copy(b[36:], "Wi2k")
	be.PutUint64(b[40:], uint64(size))
	be.PutUint64(b[48:], uint64(size))
	c, h, s := vhdGeometry(size / 512)
	be.PutUint16(b[56:], uint16(c))
	b[58], b[59] = byte(h), byte(s)
	be.PutUint32(b[60:], 2) // fixed
	_, _ = rand.Read(b[68:84])
	var sum uint32
	for _, x := range b {
		sum += uint32(x)
	}
	be.PutUint32(b[64:], ^sum)
	return b
}

// vhdGeometry is the algorithm of the VHD specification's appendix.
func vhdGeometry(sectors int64) (cylinders, heads, perTrack int64) {
	sectors = min(sectors, 65535*16*255)
	var th int64
	if sectors >= 65535*16*63 {
		perTrack, heads = 255, 16
		th = sectors / perTrack
	} else {
		perTrack = 17
		th = sectors / perTrack
		heads = max(4, (th+1023)/1024)
		if th >= heads*1024 || heads > 16 {
			perTrack, heads = 31, 16
			th = sectors / perTrack
		}
		if th >= heads*1024 {
			perTrack, heads = 63, 16
			th = sectors / perTrack
		}
	}
	return th / heads, heads, perTrack
}

func (a *azureCloud) export(ctx context.Context, m Outgoing, _ map[string]*Known, report func(string)) (Made, error) {
	if m.Arch != "x86_64" && m.Arch != "aarch64" {
		return Made{}, invalidf("Azure has no machines for %s.", m.Arch)
	}
	name := cloudName(m.Name)
	var made []string
	fail := func(err error) (Made, error) {
		tidy(ctx, func(ctx context.Context) {
			for _, id := range made {
				_ = a.endAccess(ctx, id)
				_, _ = a.call(ctx, http.MethodDelete, id+"?"+azureDisks, nil, nil)
			}
		})
		return Made{}, err
	}
	for i, d := range m.Disks {
		size := (d.Size + 1<<20 - 1) >> 20 << 20 // Azure wants whole MiB
		id := "/subscriptions/" + url.PathEscape(a.c.Project) + "/resourceGroups/" + url.PathEscape(a.c.Group) + "/providers/Microsoft.Compute/disks/" + name + "-" + strconv.Itoa(i)
		p := map[string]any{"creationData": map[string]any{"createOption": "Upload", "uploadSizeBytes": size + 512}}
		if i == 0 {
			p["osType"] = map[bool]string{true: "Windows", false: "Linux"}[m.OS == "windows"]
			p["hyperVGeneration"] = map[bool]string{true: "V2", false: "V1"}[m.UEFI]
			p["supportedCapabilities"] = map[string]string{"architecture": map[bool]string{true: "Arm64", false: "x64"}[m.Arch == "aarch64"]}
			if m.UEFI && (m.TPM || m.SecureBoot) {
				p["securityProfile"] = map[string]string{"securityType": "TrustedLaunch"}
			}
		}
		h, err := a.call(ctx, http.MethodPut, id+"?"+azureDisks, map[string]any{"location": a.c.Region, "sku": map[string]string{"name": "StandardSSD_LRS"}, "properties": p, "tags": map[string]string{"made-by": "virtomir"}}, nil)
		if err != nil {
			return fail(err)
		}
		made = append(made, id)
		if err := a.async(ctx, h, nil); err != nil {
			return fail(err)
		}
		sas, err := a.access(ctx, id, "Write")
		if err != nil {
			return fail(err)
		}
		if err := a.upload(ctx, sas, d, size, progress(fmt.Sprintf("Disk %d of %d to Azure", i+1, len(m.Disks)), dataBytes(d.Data), report)); err != nil {
			return fail(err)
		}
		if err := a.endAccess(ctx, id); err != nil {
			return fail(err)
		}
	}
	return Made{Text: fmt.Sprintf("%d managed disk(s) %s-0 … in the resource group %s; create the virtual machine from the first", len(made), name, a.c.Group), Image: made[0], Parts: made}, nil
}

func (a *azureCloud) upload(ctx context.Context, sas string, d OutgoingDisk, size int64, done func(int64)) error {
	put := func(ctx context.Context, at int64, b []byte) error {
		return retry(ctx, func() error {
			res, err := a.blob(ctx, http.MethodPut, sas, "comp=page", http.Header{"X-Ms-Page-Write": {"update"}, "X-Ms-Range": {fmt.Sprintf("bytes=%d-%d", at, at+int64(len(b))-1)}}, b)
			if err == nil {
				res.Body.Close()
			}
			return err
		})
	}
	const page = 4 << 20
	g, up := errgroup.WithContext(ctx)
	g.SetLimit(8)
	var sent int64
	err := blocks(d.Data, d.Size, page, func(i int64) error {
		if up.Err() != nil {
			return up.Err()
		}
		b := make([]byte, min(page, size-i*page))
		if err := (OutgoingDisk{Size: d.Size - i*page, R: offsetReader{d.R, i * page}}).readBlock(b, 0); err != nil {
			return err
		}
		sent += int64(len(b))
		done(sent)
		if allZero(b) {
			return nil
		}
		g.Go(func() error { return put(up, i*page, b) })
		return nil
	})
	if werr := g.Wait(); werr != nil {
		err = werr
	}
	if err != nil {
		return err
	}
	return put(ctx, size, vhdFooter(size, time.Now()))
}

type offsetReader struct {
	r    io.ReaderAt
	base int64
}

func (o offsetReader) ReadAt(p []byte, at int64) (int, error) { return o.r.ReadAt(p, o.base+at) }
