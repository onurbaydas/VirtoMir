package imports

// Google Cloud. It hands out no disk directly: an image is made of it, and Google's own image
// export, run by Cloud Build in the project, writes that to the bucket as qcow2. The other way
// a tar.gz with disk.raw goes to the bucket and becomes an image.

import (
	"archive/tar"
	"compress/gzip"
	"context"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/onurbaydas/virtomir/internal/virt"
)

type googleCloud struct {
	rest
	bucket  string
	project string
	email   string
	key     *rsa.PrivateKey
	token   string
	until   time.Time
}

func parseRSA(text string) (*rsa.PrivateKey, error) {
	b, _ := pem.Decode([]byte(strings.TrimSpace(text)))
	if b == nil {
		return nil, invalidf("The private key is not in PEM format (-----BEGIN PRIVATE KEY-----).")
	}
	if b.Headers["DEK-Info"] != "" || b.Type == "ENCRYPTED PRIVATE KEY" {
		return nil, invalidf("The private key has a passphrase: use one without.")
	}
	if k, err := x509.ParsePKCS1PrivateKey(b.Bytes); err == nil {
		return k, nil
	}
	k, err := x509.ParsePKCS8PrivateKey(b.Bytes)
	r, ok := k.(*rsa.PrivateKey)
	if err != nil || !ok {
		return nil, invalidf("The private key is not an RSA key.")
	}
	return r, nil
}

func newGoogle(c Cloud) (*googleCloud, error) {
	var k struct {
		Type    string `json:"type"`
		Project string `json:"project_id"`
		Email   string `json:"client_email"`
		Key     string `json:"private_key"`
	}
	if err := json.Unmarshal([]byte(c.Secret), &k); err != nil || k.Type != "service_account" || k.Project == "" || k.Email == "" {
		return nil, invalidf("The key is the JSON file of a service account (IAM, Service Accounts, Keys).")
	}
	key, err := parseRSA(k.Key)
	if err != nil {
		return nil, err
	}
	g := &googleCloud{rest: rest{name: "Google Cloud", base: "https://compute.googleapis.com/compute/v1/projects/" + url.PathEscape(k.Project), http: cloudHTTP()}, bucket: c.Bucket, project: k.Project, email: k.Email, key: key}
	g.head = func(h http.Header) { h.Set("Authorization", "Bearer "+g.token) }
	return g, nil
}

func (g *googleCloud) close() { g.http.CloseIdleConnections() }

func (g *googleCloud) signIn(ctx context.Context) error {
	if time.Until(g.until) > 5*time.Minute {
		return nil
	}
	const at = "https://oauth2.googleapis.com/token"
	now := time.Now()
	claims, _ := json.Marshal(map[string]any{"iss": g.email, "scope": "https://www.googleapis.com/auth/cloud-platform", "aud": at, "iat": now.Unix(), "exp": now.Add(time.Hour).Unix()})
	text := base64.RawURLEncoding.EncodeToString([]byte(`{"alg":"RS256","typ":"JWT"}`)) + "." + base64.RawURLEncoding.EncodeToString(claims)
	sum := sha256.Sum256([]byte(text))
	sig, err := rsa.SignPKCS1v15(rand.Reader, g.key, crypto.SHA256, sum[:])
	if err != nil {
		return err
	}
	var got struct {
		Token   string `json:"access_token"`
		Expires int    `json:"expires_in"`
	}
	login := &rest{name: "Google's sign-in", http: g.http}
	if _, err := login.do(ctx, http.MethodPost, at, url.Values{"grant_type": {"urn:ietf:params:oauth:grant-type:jwt-bearer"}, "assertion": {text + "." + base64.RawURLEncoding.EncodeToString(sig)}}, &got); err != nil {
		return err
	}
	g.token, g.until = got.Token, now.Add(time.Duration(got.Expires)*time.Second)
	return nil
}

func (g *googleCloud) call(ctx context.Context, method, path string, body, into any) error {
	if err := g.signIn(ctx); err != nil {
		return err
	}
	return retry(ctx, func() error { _, err := g.do(ctx, method, path, body, into); return err })
}

type googleOp struct {
	Name     string `json:"name"`
	SelfLink string `json:"selfLink"`
	Status   string `json:"status"`
	Error    *struct {
		Errors []struct {
			Message string `json:"message"`
		} `json:"errors"`
	} `json:"error"`
}

func (g *googleCloud) operate(ctx context.Context, what, method, path string, body any) error {
	var op googleOp
	if err := g.call(ctx, method, path, body, &op); err != nil {
		return err
	}
	return wait(ctx, what, 6*time.Hour, func() (bool, error) {
		if op.Status != "DONE" {
			if err := g.call(ctx, http.MethodGet, "/global/operations/"+url.PathEscape(op.Name), nil, &op); err != nil {
				return false, err
			}
		}
		if op.Error != nil && len(op.Error.Errors) > 0 {
			return false, sourcef("%s failed: %s", what, op.Error.Errors[0].Message)
		}
		return op.Status == "DONE", nil
	})
}

type googleDisk struct {
	Boot   bool   `json:"boot"`
	Device string `json:"deviceName"`
	Source string `json:"source"`
	Type   string `json:"type"`
	GiB    number `json:"diskSizeGb"`
	Arch   string `json:"architecture"`
	OS     []struct {
		Type string `json:"type"`
	} `json:"guestOsFeatures"`
	Licenses []string `json:"licenses"`
}

type googleInstance struct {
	ID       string       `json:"id"`
	Name     string       `json:"name"`
	Status   string       `json:"status"`
	Type     string       `json:"machineType"`
	Zone     string       `json:"zone"`
	Platform string       `json:"cpuPlatform"`
	Disks    []googleDisk `json:"disks"`
	NICs     []struct {
		Network    string `json:"network"`
		Subnetwork string `json:"subnetwork"`
	} `json:"networkInterfaces"`
	Shielded struct {
		SecureBoot bool `json:"enableSecureBoot"`
		TPM        bool `json:"enableVtpm"`
	} `json:"shieldedInstanceConfig"`
}

type googleType struct {
	CPUs int    `json:"guestCpus"`
	MiB  uint64 `json:"memoryMb"`
	Arch string `json:"architecture"`
}

func (g *googleCloud) list(ctx context.Context) ([]Machine, error) {
	var all []googleInstance
	for next := ""; ; {
		var got struct {
			Items map[string]struct {
				Instances []googleInstance `json:"instances"`
			} `json:"items"`
			Next string `json:"nextPageToken"`
		}
		if err := g.call(ctx, http.MethodGet, "/aggregated/instances?returnPartialSuccess=true&maxResults=500&pageToken="+url.QueryEscape(next), nil, &got); err != nil {
			return nil, err
		}
		for _, z := range got.Items {
			all = append(all, z.Instances...)
		}
		if next = got.Next; next == "" {
			break
		}
	}
	types := map[string]googleType{}
	for _, i := range all {
		if _, ok := types[i.Type]; ok {
			continue
		}
		var t googleType
		if err := g.call(ctx, http.MethodGet, "/zones/"+url.PathEscape(base(i.Zone))+"/machineTypes/"+url.PathEscape(base(i.Type)), nil, &t); err != nil {
			return nil, err
		}
		types[i.Type] = t
	}
	return googleMachines(all, types), nil
}

func googleMachines(all []googleInstance, types map[string]googleType) []Machine {
	var ms []Machine
	for _, i := range all {
		t := types[i.Type]
		m := Machine{ID: i.ID, Name: i.Name, Host: base(i.Zone), State: map[string]string{"TERMINATED": "off", "RUNNING": "running"}[i.Status], OS: "linux",
			VCPUs: max(1, t.CPUs), MemoryMiB: max(1024, t.MiB), SecureBoot: i.Shielded.SecureBoot, TPM: i.Shielded.TPM}
		if m.State == "" {
			m.State = "other"
		}
		if i.Status == "SUSPENDED" {
			m.Blocked = "It is suspended: resume it and stop it first."
		}
		m.Blocked = strings.TrimSpace(m.Blocked + " " + wrongArch(map[string]string{"ARM64": "aarch64"}[t.Arch]))
		disks := slices.Clone(i.Disks)
		slices.SortStableFunc(disks, func(a, b googleDisk) int {
			switch {
			case a.Boot && !b.Boot:
				return -1
			case b.Boot && !a.Boot:
				return 1
			}
			return 0
		})
		for _, d := range disks {
			if d.Type == "SCRATCH" {
				m.Notes = append(m.Notes, "The local SSD "+d.Device+" stays behind: Google empties it whenever the machine stops.")
				continue
			}
			for _, o := range d.OS {
				m.UEFI = m.UEFI || d.Boot && o.Type == "UEFI_COMPATIBLE"
				if d.Boot && o.Type == "WINDOWS" {
					m.OS = "windows"
				}
			}
			m.Disks = append(m.Disks, Disk{Name: d.Device, CapacityBytes: uint64(max(0, d.GiB)) << 30, ref: d.Source, bus: "scsi"})
		}
		for _, n := range i.NICs {
			name := base(n.Subnetwork)
			if name == "" {
				name = base(n.Network)
			}
			m.NICs = append(m.NICs, NIC{Network: name, virtio: true})
		}
		m.SecureBoot = m.SecureBoot && m.UEFI
		m.TPM = m.TPM && m.UEFI
		desktopNotes(&m)
		ms = append(ms, m)
	}
	return ms
}

func (g *googleCloud) object(name string) string {
	return "https://storage.googleapis.com/storage/v1/b/" + url.PathEscape(g.bucket) + "/o/" + url.PathEscape(name)
}

func (g *googleCloud) dropObject(ctx context.Context, name string) {
	tidy(ctx, func(ctx context.Context) { _ = g.call(ctx, http.MethodDelete, g.object(name), nil, nil) })
}

func (g *googleCloud) fetch(ctx context.Context, ref, dir string, report func(string)) (virt.ImportSource, error) {
	if g.bucket == "" {
		return virt.ImportSource{}, errNoBucket
	}
	name := cloudName("virtomir-copy")
	report("Google makes an image")
	if err := g.operate(ctx, "The image", http.MethodPost, "/global/images", map[string]any{"name": name, "sourceDisk": ref, "description": "Made by VirtoMir to copy a machine; it is deleted afterwards."}); err != nil {
		return virt.ImportSource{}, err
	}
	defer tidy(ctx, func(ctx context.Context) {
		_ = g.call(ctx, http.MethodDelete, "/global/images/"+name, nil, nil)
	})
	object := name + ".qcow2"
	builds := "https://cloudbuild.googleapis.com/v1/projects/" + url.PathEscape(g.project) + "/builds"
	var started struct {
		Metadata struct {
			Build struct {
				ID string `json:"id"`
			} `json:"build"`
		} `json:"metadata"`
	}
	err := g.call(ctx, http.MethodPost, builds, map[string]any{"timeout": "21600s", "tags": []string{"gce-daisy", "gce-daisy-image-export"}, "steps": []map[string]any{{
		"name": "gcr.io/compute-image-tools/gce_vm_image_export:release", "env": []string{"BUILD_ID=$BUILD_ID"},
		"args": []string{"-timeout=21000s", "-source_image=" + name, "-client_id=api", "-format=qcow2", "-destination_uri=gs://" + g.bucket + "/" + object}}}}, &started)
	if err != nil {
		return virt.ImportSource{}, err
	}
	defer g.dropObject(ctx, object)
	build := builds + "/" + url.PathEscape(started.Metadata.Build.ID)
	report("Google writes the image to the bucket")
	var state struct {
		Status string `json:"status"`
		Detail string `json:"statusDetail"`
		Log    string `json:"logUrl"`
	}
	err = wait(ctx, "Google's image export", 6*time.Hour, func() (bool, error) {
		if err := g.call(ctx, http.MethodGet, build, nil, &state); err != nil {
			return false, err
		}
		switch state.Status {
		case "SUCCESS":
			return true, nil
		case "FAILURE", "INTERNAL_ERROR", "TIMEOUT", "CANCELLED", "EXPIRED":
			return false, sourcef("Google's image export failed (%s). Its log: %s", strings.TrimSpace(state.Status+" "+state.Detail), state.Log)
		}
		return false, nil
	})
	if err != nil {
		if ctx.Err() != nil {
			tidy(ctx, func(ctx context.Context) { _ = g.call(ctx, http.MethodPost, build+":cancel", map[string]any{}, nil) })
		}
		return virt.ImportSource{}, err
	}
	if err := g.signIn(ctx); err != nil {
		return virt.ImportSource{}, err
	}
	res, err := g.send(ctx, http.MethodGet, g.object(object)+"?alt=media", nil, http.Header{"Accept": {"*/*"}})
	if err != nil {
		return virt.ImportSource{}, err
	}
	return saveBody(res, dir, "qcow2", report)
}

func (g *googleCloud) export(ctx context.Context, m Outgoing, _ map[string]*Known, report func(string)) (Made, error) {
	name := cloudName(m.Name)
	var made []string
	for i, d := range m.Disks {
		image := name
		if i > 0 {
			image = fmt.Sprintf("%s-%d", name, i)
		}
		object := image + ".tar.gz"
		err := g.upload(ctx, object, d, progress(fmt.Sprintf("Disk %d of %d to Google", i+1, len(m.Disks)), d.Size, report))
		if err == nil {
			body := map[string]any{"name": image, "description": "From VirtoMir", "rawDisk": map[string]string{"source": "https://storage.googleapis.com/" + g.bucket + "/" + object}}
			if i == 0 {
				body["architecture"] = map[bool]string{true: "ARM64", false: "X86_64"}[m.Arch == "aarch64"]
				features := []map[string]string{{"type": "VIRTIO_SCSI_MULTIQUEUE"}}
				if m.UEFI {
					features = append(features, map[string]string{"type": "UEFI_COMPATIBLE"})
				}
				if m.OS == "windows" {
					features = append(features, map[string]string{"type": "WINDOWS"})
				}
				body["guestOsFeatures"] = features
			}
			report("Google makes the image")
			err = g.operate(ctx, "The image", http.MethodPost, "/global/images", body)
		}
		g.dropObject(ctx, object)
		if err != nil {
			tidy(ctx, func(ctx context.Context) {
				for _, x := range made {
					_ = g.call(ctx, http.MethodDelete, "/global/images/"+x, nil, nil)
				}
			})
			return Made{}, err
		}
		made = append(made, image)
	}
	return Made{Text: "Image " + strings.Join(made, ", ") + " in the project " + g.project, Image: g.project + "/" + made[0], Parts: made}, nil
}

// upload sends disk.raw in a tar.gz, as Google wants it, without a file on this host.
func (g *googleCloud) upload(ctx context.Context, object string, d OutgoingDisk, done func(int64)) error {
	if err := g.signIn(ctx); err != nil {
		return err
	}
	start, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	res, err := g.send(start, http.MethodPost, "https://storage.googleapis.com/upload/storage/v1/b/"+url.PathEscape(g.bucket)+"/o?uploadType=resumable&name="+url.QueryEscape(object), map[string]string{"contentType": "application/gzip"}, nil)
	if err != nil {
		return err
	}
	res.Body.Close()
	session := res.Header.Get("Location")
	if !strings.HasPrefix(session, "https://storage.googleapis.com/") {
		return sourcef("Google gives no address for the upload.")
	}
	size := gib(d.Size) << 30 // whole GiB, or Google refuses it
	pr, pw := io.Pipe()
	defer pr.Close()
	go func() {
		z, _ := gzip.NewWriterLevel(pw, gzip.BestSpeed)
		t := tar.NewWriter(z)
		err := t.WriteHeader(&tar.Header{Name: "disk.raw", Size: size, Mode: 0o600, Typeflag: tar.TypeReg, Format: tar.FormatGNU})
		if err == nil {
			_, err = io.Copy(t, &counting{r: d.reader(size), done: done})
		}
		if err == nil {
			err = t.Close()
		}
		if err == nil {
			err = z.Close()
		}
		pw.CloseWithError(err)
	}()
	buf := make([]byte, 32<<20)
	at := int64(0)
	for last := false; !last; {
		n, err := io.ReadFull(pr, buf)
		if err != nil && !errors.Is(err, io.EOF) && !errors.Is(err, io.ErrUnexpectedEOF) {
			return err
		}
		last = err != nil
		span := fmt.Sprintf("bytes %d-%d/*", at, at+int64(n)-1)
		if last {
			span = fmt.Sprintf("bytes %d-%d/%d", at, at+int64(n)-1, at+int64(n))
			if n == 0 {
				span = fmt.Sprintf("bytes */%d", at)
			}
		}
		err = retry(ctx, func() error {
			req, err := http.NewRequestWithContext(ctx, http.MethodPut, session, strings.NewReader(string(buf[:n])))
			if err != nil {
				return err
			}
			req.Header.Set("Content-Range", span)
			res, err := g.http.Do(req)
			if err != nil {
				return cleanHTTP(err, "Google's storage")
			}
			defer res.Body.Close()
			raw, _ := io.ReadAll(io.LimitReader(res.Body, 64<<10))
			if last && (res.StatusCode == http.StatusOK || res.StatusCode == http.StatusCreated) {
				return nil
			}
			if !last && res.StatusCode == http.StatusPermanentRedirect {
				if got := res.Header.Get("Range"); got != fmt.Sprintf("bytes=0-%d", at+int64(n)-1) {
					return sourcef("Google kept only a part of the upload (%s).", got)
				}
				return nil
			}
			return &answerError{res.StatusCode, "Google's storage answered " + res.Status + ": " + plain(raw)}
		})
		if err != nil {
			return err
		}
		at += int64(n)
	}
	return nil
}

type counting struct {
	r    io.Reader
	n    int64
	done func(int64)
}

func (c *counting) Read(p []byte) (int, error) {
	n, err := c.r.Read(p)
	c.n += int64(n)
	c.done(c.n)
	return n, err
}
