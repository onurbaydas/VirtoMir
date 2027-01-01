package imports

// Oracle Cloud Infrastructure: an image is made of the instance and exported to the bucket as
// qcow2, and the other way round. Requests are signed with the API key of a user.

import (
	"bytes"
	"context"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/onurbaydas/virtomir/internal/virt"
)

type oracleCloud struct {
	c         Cloud
	key       *rsa.PrivateKey
	http      *http.Client
	namespace string
}

func newOracle(c Cloud) (*oracleCloud, error) {
	key, err := parseRSA(c.Secret)
	if err != nil {
		return nil, err
	}
	return &oracleCloud{c: c, key: key, http: cloudHTTP()}, nil
}

func (o *oracleCloud) close() { o.http.CloseIdleConnections() }

func (o *oracleCloud) core(path string) string {
	return "https://iaas." + o.c.Region + ".oraclecloud.com/20160918" + path
}
func (o *oracleCloud) store(path string) string {
	return "https://objectstorage." + o.c.Region + ".oraclecloud.com" + path
}

// send signs and sends a request. Uploads (raw) are signed without their contents, as Object
// Storage takes them.
func (o *oracleCloud) send(ctx context.Context, method, address string, body []byte, raw bool) (*http.Response, error) {
	var in io.Reader
	if body != nil {
		in = bytes.NewReader(body)
	}
	req, err := http.NewRequestWithContext(ctx, method, address, in)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Date", time.Now().UTC().Format(http.TimeFormat))
	names := []string{"date", "(request-target)", "host"}
	if method == http.MethodPost || method == http.MethodPut {
		kind := "application/json"
		if raw {
			kind = "application/octet-stream"
		}
		req.Header.Set("Content-Type", kind)
		if !raw {
			sum := sha256.Sum256(body)
			req.Header.Set("X-Content-Sha256", base64.StdEncoding.EncodeToString(sum[:]))
			req.Header.Set("Content-Length", fmt.Sprint(len(body)))
			names = append(names, "content-length", "content-type", "x-content-sha256")
		}
	}
	var lines []string
	for _, n := range names {
		v := req.Header.Get(n)
		switch n {
		case "(request-target)":
			v = strings.ToLower(method) + " " + req.URL.RequestURI()
		case "host":
			v = req.URL.Host
		}
		lines = append(lines, n+": "+v)
	}
	sum := sha256.Sum256([]byte(strings.Join(lines, "\n")))
	sig, err := rsa.SignPKCS1v15(rand.Reader, o.key, crypto.SHA256, sum[:])
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", fmt.Sprintf(`Signature version="1",headers="%s",keyId="%s/%s/%s",algorithm="rsa-sha256",signature="%s"`,
		strings.Join(names, " "), o.c.Tenant, o.c.ID, strings.ToLower(o.c.Fingerprint), base64.StdEncoding.EncodeToString(sig)))
	res, err := o.http.Do(req)
	if err != nil {
		return nil, cleanHTTP(err, "Oracle Cloud")
	}
	if res.StatusCode >= 300 {
		defer res.Body.Close()
		raw, _ := io.ReadAll(io.LimitReader(res.Body, 64<<10))
		return nil, &answerError{res.StatusCode, "Oracle Cloud answered " + res.Status + ": " + plain(raw)}
	}
	return res, nil
}

func (o *oracleCloud) call(ctx context.Context, method, address string, body, into any) (http.Header, error) {
	var raw []byte
	if body != nil {
		var err error
		if raw, err = json.Marshal(body); err != nil {
			return nil, err
		}
	}
	var h http.Header
	err := retry(ctx, func() error {
		ctx, cancel := context.WithTimeout(ctx, time.Minute)
		defer cancel()
		res, err := o.send(ctx, method, address, raw, false)
		if err != nil {
			return err
		}
		defer res.Body.Close()
		h = res.Header
		b, err := io.ReadAll(io.LimitReader(res.Body, 64<<20))
		if err != nil {
			return sourcef("Oracle Cloud broke off: %v", err)
		}
		if into != nil && len(b) > 0 {
			return decodeJSON(b, into)
		}
		return nil
	})
	return h, err
}

func oraclePages[T any](ctx context.Context, o *oracleCloud, path string) ([]T, error) {
	var all []T
	for page := ""; ; {
		q := path
		if page != "" {
			q += "&page=" + url.QueryEscape(page)
		}
		var got []T
		h, err := o.call(ctx, http.MethodGet, o.core(q), nil, &got)
		if err != nil {
			return nil, err
		}
		all = append(all, got...)
		if page = h.Get("Opc-Next-Page"); page == "" {
			return all, nil
		}
	}
}

type oracleInstance struct {
	ID    string `json:"id"`
	Name  string `json:"displayName"`
	State string `json:"lifecycleState"`
	Shape string `json:"shape"`
	AD    string `json:"availabilityDomain"`
	Size  struct {
		OCPUs  float64 `json:"ocpus"`
		VCPUs  int     `json:"vcpus"`
		Memory float64 `json:"memoryInGBs"`
	} `json:"shapeConfig"`
	Launch struct {
		Firmware string `json:"firmware"`
		Boot     string `json:"bootVolumeType"`
		Network  string `json:"networkType"`
	} `json:"launchOptions"`
	Platform struct {
		SecureBoot bool `json:"isSecureBootEnabled"`
		TPM        bool `json:"isTrustedPlatformModuleEnabled"`
	} `json:"platformConfig"`
}

type oracleAttachment struct {
	Instance string `json:"instanceId"`
	VNIC     string `json:"vnicId"`
	State    string `json:"lifecycleState"`
	Name     string `json:"displayName"`
}

type oracleVNIC struct {
	MAC    string `json:"macAddress"`
	Subnet string `json:"subnetId"`
}

func (o *oracleCloud) list(ctx context.Context) ([]Machine, error) {
	q := "?limit=500&compartmentId=" + url.QueryEscape(o.c.Project)
	all, err := oraclePages[oracleInstance](ctx, o, "/instances"+q)
	if err != nil {
		return nil, err
	}
	vnics, err := oraclePages[oracleAttachment](ctx, o, "/vnicAttachments"+q)
	if err != nil {
		return nil, err
	}
	volumes, err := oraclePages[oracleAttachment](ctx, o, "/volumeAttachments"+q)
	if err != nil {
		return nil, err
	}
	subnets, err := oraclePages[struct {
		ID   string `json:"id"`
		Name string `json:"displayName"`
	}](ctx, o, "/subnets"+q)
	if err != nil {
		return nil, err
	}
	names := map[string]string{}
	for _, s := range subnets {
		names[s.ID] = s.Name
	}
	cards := map[string][]oracleVNIC{}
	for _, a := range vnics {
		if a.State != "ATTACHED" || a.VNIC == "" {
			continue
		}
		var v oracleVNIC
		if _, err := o.call(ctx, http.MethodGet, o.core("/vnics/"+url.PathEscape(a.VNIC)), nil, &v); err != nil {
			return nil, err
		}
		if n := names[v.Subnet]; n != "" {
			v.Subnet = n
		}
		cards[a.Instance] = append(cards[a.Instance], v)
	}
	return oracleMachines(all, cards, volumes), nil
}

func oracleMachines(all []oracleInstance, cards map[string][]oracleVNIC, volumes []oracleAttachment) []Machine {
	var ms []Machine
	for _, i := range all {
		if i.State == "TERMINATED" || i.State == "TERMINATING" {
			continue
		}
		m := Machine{ID: i.ID, Name: i.Name, Host: i.AD, State: map[string]string{"STOPPED": "off", "RUNNING": "running"}[i.State],
			VCPUs: i.Size.VCPUs, MemoryMiB: uint64(max(1, i.Size.Memory) * 1024), UEFI: i.Launch.Firmware == "UEFI_64", SecureBoot: i.Platform.SecureBoot, TPM: i.Platform.TPM}
		if m.State == "" {
			m.State = "other"
		}
		arch := "x86_64"
		if strings.Contains(i.Shape, ".A1") || strings.Contains(i.Shape, ".A2") || strings.Contains(i.Shape, ".A4") {
			arch = "aarch64"
			m.UEFI = true
		}
		m.Blocked = wrongArch(arch)
		if strings.HasPrefix(i.Shape, "BM.") {
			m.Notes = append(m.Notes, "It is a whole server in the cloud (bare metal); it gets the same number of processors here.")
		}
		if m.VCPUs == 0 { // an OCPU is a core with two threads on x86
			m.VCPUs = max(1, int(i.Size.OCPUs*map[string]float64{"x86_64": 2, "aarch64": 1}[arch]))
		}
		bus := "sata"
		if i.Launch.Boot == "PARAVIRTUALIZED" {
			bus = "scsi"
		}
		m.Disks = []Disk{{Name: "boot volume", ref: i.ID, bus: bus}}
		for _, v := range volumes {
			if v.Instance == i.ID && v.State == "ATTACHED" {
				m.Notes = append(m.Notes, "The block volume "+v.Name+" stays behind: Oracle's images hold only the boot volume. Copy its files over the network afterwards.")
			}
		}
		for _, c := range cards[i.ID] {
			m.NICs = append(m.NICs, NIC{Network: c.Subnet, MAC: macFrom(c.MAC), virtio: i.Launch.Network == "PARAVIRTUALIZED"})
		}
		desktopNotes(&m)
		ms = append(ms, m)
	}
	return ms
}

func (o *oracleCloud) object(ctx context.Context, name string) (map[string]any, string, error) {
	if o.namespace == "" {
		if _, err := o.call(ctx, http.MethodGet, o.store("/n"), nil, &o.namespace); err != nil {
			return nil, "", err
		}
	}
	return map[string]any{"namespaceName": o.namespace, "bucketName": o.c.Bucket, "objectName": name},
		o.store("/n/" + url.PathEscape(o.namespace) + "/b/" + url.PathEscape(o.c.Bucket)), nil
}

func (o *oracleCloud) imageReady(ctx context.Context, id, what string) error {
	return wait(ctx, what, 12*time.Hour, func() (bool, error) {
		var got struct {
			State string `json:"lifecycleState"`
		}
		if _, err := o.call(ctx, http.MethodGet, o.core("/images/"+url.PathEscape(id)), nil, &got); err != nil {
			return false, err
		}
		if got.State == "DISABLED" || got.State == "DELETED" {
			return false, sourcef("%s failed; the work request in Oracle's console says why.", what)
		}
		return got.State == "AVAILABLE", nil
	})
}

func (o *oracleCloud) dropImage(ctx context.Context, id string) {
	tidy(ctx, func(ctx context.Context) {
		_ = wait(ctx, "", time.Minute, func() (bool, error) {
			_, err := o.call(ctx, http.MethodDelete, o.core("/images/"+url.PathEscape(id)), nil, nil)
			return err == nil || statusOf(err) == http.StatusNotFound, nil
		})
	})
}

func (o *oracleCloud) fetch(ctx context.Context, ref, dir string, report func(string)) (virt.ImportSource, error) {
	if o.c.Bucket == "" {
		return virt.ImportSource{}, errNoBucket
	}
	name := cloudName("virtomir-copy") + ".qcow2"
	at, bucket, err := o.object(ctx, name)
	if err != nil {
		return virt.ImportSource{}, err
	}
	var image struct {
		ID string `json:"id"`
	}
	if _, err := o.call(ctx, http.MethodPost, o.core("/images"), map[string]any{"compartmentId": o.c.Project, "displayName": name, "instanceId": ref}, &image); err != nil {
		return virt.ImportSource{}, err
	}
	defer o.dropImage(ctx, image.ID)
	report("Oracle makes an image")
	if err := o.imageReady(ctx, image.ID, "The image"); err != nil {
		return virt.ImportSource{}, err
	}
	at["destinationType"], at["exportFormat"] = "objectStorageTuple", "QCOW2"
	if _, err := o.call(ctx, http.MethodPost, o.core("/images/"+url.PathEscape(image.ID)+"/actions/export"), at, nil); err != nil {
		return virt.ImportSource{}, err
	}
	file := bucket + "/o/" + url.PathEscape(name)
	defer tidy(ctx, func(ctx context.Context) { _, _ = o.call(ctx, http.MethodDelete, file, nil, nil) })
	report("Oracle writes the image to the bucket")
	if err := o.imageReady(ctx, image.ID, "The export of the image"); err != nil {
		return virt.ImportSource{}, err
	}
	res, err := o.send(ctx, http.MethodGet, file, nil, false)
	if err != nil {
		return virt.ImportSource{}, err
	}
	return saveBody(res, dir, "qcow2", report)
}

func (o *oracleCloud) export(ctx context.Context, m Outgoing, _ map[string]*Known, report func(string)) (Made, error) {
	if len(m.Disks) > 1 {
		return Made{}, invalidf("Oracle's images hold one disk, and this machine has %d. Detach the others, or copy it to another cloud.", len(m.Disks))
	}
	if m.Arch != "x86_64" {
		return Made{}, invalidf("Oracle Cloud imports only machines for x86_64.")
	}
	name := cloudName(m.Name)
	at, bucket, err := o.object(ctx, name+".qcow2")
	if err != nil {
		return Made{}, err
	}
	report("Writing a qcow2 file")
	file, done, err := m.Disks[0].Qcow2(ctx, report)
	if err != nil {
		return Made{}, err
	}
	defer done()
	defer tidy(ctx, func(ctx context.Context) {
		_, _ = o.call(ctx, http.MethodDelete, bucket+"/o/"+url.PathEscape(name+".qcow2"), nil, nil)
	})
	if err := o.upload(ctx, bucket, name+".qcow2", file, report); err != nil {
		return Made{}, err
	}
	at["sourceType"], at["sourceImageType"] = "objectStorageTuple", "QCOW2"
	if m.OS == "windows" {
		at["operatingSystem"] = "Windows"
	}
	var image struct {
		ID string `json:"id"`
	}
	if _, err := o.call(ctx, http.MethodPost, o.core("/images"), map[string]any{"compartmentId": o.c.Project, "displayName": name, "launchMode": "PARAVIRTUALIZED", "imageSourceDetails": at, "freeformTags": map[string]string{"made-by": "virtomir", "uefi": strconv.FormatBool(m.UEFI)}}, &image); err != nil {
		return Made{}, err
	}
	report("Oracle imports the image")
	if err := o.imageReady(ctx, image.ID, "The import of the image"); err != nil {
		o.dropImage(ctx, image.ID)
		return Made{}, err
	}
	text := "Image " + name + " (" + image.ID + ")"
	if m.UEFI {
		text += "; it starts with UEFI, so choose the firmware UEFI_64 in the instance's launch options"
	}
	return Made{Text: text, Image: image.ID, Parts: []string{image.ID}}, nil
}

func (o *oracleCloud) upload(ctx context.Context, bucket, name, file string, report func(string)) error {
	f, err := os.Open(file)
	if err != nil {
		return err
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return err
	}
	var up struct {
		ID string `json:"uploadId"`
	}
	if _, err := o.call(ctx, http.MethodPost, bucket+"/u", map[string]string{"object": name}, &up); err != nil {
		return err
	}
	at := bucket + "/u/" + url.PathEscape(name) + "?uploadId=" + url.QueryEscape(up.ID)
	ok := false
	defer func() {
		if !ok {
			tidy(ctx, func(ctx context.Context) { _, _ = o.call(ctx, http.MethodDelete, at, nil, nil) })
		}
	}()
	part := max(64<<20, (st.Size()+9999)/10000) // at most 10,000 parts
	buf := make([]byte, part)
	say := progress("To Oracle", st.Size(), report)
	var parts []map[string]any
	for off, n := int64(0), 1; off < st.Size(); off, n = off+part, n+1 {
		b := buf[:min(part, st.Size()-off)]
		if _, err := f.ReadAt(b, off); err != nil && err != io.EOF {
			return err
		}
		say(off)
		etag := ""
		err := retry(ctx, func() error {
			res, err := o.send(ctx, http.MethodPut, fmt.Sprintf("%s&uploadPartNum=%d", at, n), b, true)
			if err != nil {
				return err
			}
			res.Body.Close()
			etag = res.Header.Get("Etag")
			return nil
		})
		if err != nil {
			return err
		}
		parts = append(parts, map[string]any{"partNum": n, "etag": etag})
	}
	_, err = o.call(ctx, http.MethodPost, at, map[string]any{"partsToCommit": parts}, nil)
	ok = err == nil
	return err
}
