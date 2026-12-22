// Package oci pulls application images (Docker Hub, GHCR and every other registry with the
// OCI distribution API) and unpacks them into a folder, so a libvirt container can run them
// without Docker on the host. Every blob is checked against its digest before it is used.
package oci

import (
	"archive/tar"
	"bufio"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/klauspost/compress/zstd"
)

// Reference is an image's place: registry, repository, and a tag or digest.
type Reference struct {
	Registry   string
	Repository string
	Tag        string
	Digest     string
}

var (
	repoRE   = regexp.MustCompile(`^[a-z0-9]+(?:(?:\.|_|__|-+)[a-z0-9]+)*(?:/[a-z0-9]+(?:(?:\.|_|__|-+)[a-z0-9]+)*)*$`)
	tagRE    = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9_.-]{0,127}$`)
	digestRE = regexp.MustCompile(`^sha256:[0-9a-f]{64}$`)
	hostRE   = regexp.MustCompile(`^[A-Za-z0-9.-]+(?::[0-9]{1,5})?$`)
)

// ParseReference reads an image name the way docker does: "nginx" is Docker Hub's
// library/nginx:latest.
func ParseReference(s string) (Reference, error) {
	bad := func() (Reference, error) {
		return Reference{}, fmt.Errorf("%q is not an image name, such as nginx, grafana/grafana:12.0 or ghcr.io/owner/app:1.2", s)
	}
	r := Reference{Registry: "docker.io"}
	rest := strings.TrimPrefix(strings.TrimPrefix(strings.TrimSpace(s), "docker://"), "https://")
	if name, d, ok := strings.Cut(rest, "@"); ok {
		if !digestRE.MatchString(d) {
			return bad()
		}
		rest, r.Digest = name, d
	}
	if first, more, ok := strings.Cut(rest, "/"); ok && (strings.ContainsAny(first, ".:") || first == "localhost") {
		if !hostRE.MatchString(first) {
			return bad()
		}
		r.Registry, rest = first, more
	}
	if i := strings.LastIndexByte(rest, ':'); i >= 0 {
		rest, r.Tag = rest[:i], rest[i+1:]
		if !tagRE.MatchString(r.Tag) {
			return bad()
		}
	}
	if r.Registry == "docker.io" && !strings.Contains(rest, "/") {
		rest = "library/" + rest
	}
	if !repoRE.MatchString(rest) || len(rest) > 255 {
		return bad()
	}
	r.Repository = rest
	if r.Tag == "" && r.Digest == "" {
		r.Tag = "latest"
	}
	return r, nil
}

func (r Reference) String() string {
	s := r.Registry + "/" + r.Repository
	if r.Tag != "" {
		s += ":" + r.Tag
	}
	if r.Digest != "" {
		s += "@" + r.Digest
	}
	return s
}

func (r Reference) host() string {
	if r.Registry == "docker.io" {
		return "registry-1.docker.io"
	}
	return r.Registry
}

func (r Reference) manifestRef() string {
	if r.Digest != "" {
		return r.Digest
	}
	return r.Tag
}

type descriptor struct {
	MediaType string `json:"mediaType"`
	Digest    string `json:"digest"`
	Size      int64  `json:"size"`
	Platform  *struct {
		Architecture string `json:"architecture"`
		OS           string `json:"os"`
		Variant      string `json:"variant"`
	} `json:"platform"`
}

type manifest struct {
	MediaType string       `json:"mediaType"`
	Config    descriptor   `json:"config"`
	Layers    []descriptor `json:"layers"`
	Manifests []descriptor `json:"manifests"`
}

// Config is what an image says about running it.
type Config struct {
	User         string              `json:"User"`
	Env          []string            `json:"Env"`
	Entrypoint   []string            `json:"Entrypoint"`
	Cmd          []string            `json:"Cmd"`
	WorkingDir   string              `json:"WorkingDir"`
	ExposedPorts map[string]struct{} `json:"ExposedPorts"`
	Volumes      map[string]struct{} `json:"Volumes"`
	StopSignal   string              `json:"StopSignal"`
}

// Image is a pulled image: its layers are files in the cache folder.
type Image struct {
	Reference Reference
	Digest    string
	Config    Config
	Layers    []string
	kinds     []string
}

// Client pulls images. Auth, when set, answers a registry's user name and password.
type Client struct {
	HTTP   *http.Client
	Cache  string
	Auth   func(registry string) (user, password string)
	tokens map[string]string
}

const accept = "application/vnd.oci.image.index.v1+json, application/vnd.oci.image.manifest.v1+json, " +
	"application/vnd.docker.distribution.manifest.list.v2+json, application/vnd.docker.distribution.manifest.v2+json"

const (
	maxManifest = 4 << 20
	maxLayer    = 20 << 30
)

func (c *Client) http() *http.Client {
	if c.HTTP != nil {
		return c.HTTP
	}
	return http.DefaultClient
}

// get asks a registry, signing in with a token when it wants one.
func (c *Client) get(ctx context.Context, r Reference, p, acceptType string) (*http.Response, error) {
	scheme := "https"
	if h, _, _ := strings.Cut(r.Registry, ":"); h == "localhost" || h == "127.0.0.1" {
		scheme = "http"
	}
	u := scheme + "://" + r.host() + "/v2/" + r.Repository + "/" + p
	for try := 0; ; try++ {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
		if err != nil {
			return nil, err
		}
		if acceptType != "" {
			req.Header.Set("Accept", acceptType)
		}
		if t := c.tokens[r.Registry+"/"+r.Repository]; t != "" {
			req.Header.Set("Authorization", t)
		}
		resp, err := c.http().Do(req)
		if err != nil {
			return nil, fmt.Errorf("%s does not answer: %w", r.Registry, err)
		}
		if resp.StatusCode == http.StatusOK {
			return resp, nil
		}
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		resp.Body.Close()
		switch {
		case resp.StatusCode == http.StatusUnauthorized && try == 0:
			if err := c.signIn(ctx, r, resp.Header.Get("WWW-Authenticate")); err != nil {
				return nil, err
			}
		case resp.StatusCode == http.StatusUnauthorized, resp.StatusCode == http.StatusForbidden:
			return nil, fmt.Errorf("%s has no public image %s", r.Registry, r.Repository)
		case resp.StatusCode == http.StatusNotFound:
			return nil, fmt.Errorf("%s has no image %s:%s", r.Registry, r.Repository, r.manifestRef())
		case resp.StatusCode == http.StatusTooManyRequests:
			return nil, fmt.Errorf("%s allows no more downloads from this address for now; try again later", r.Registry)
		default:
			return nil, fmt.Errorf("%s: %s %s", r.Registry, resp.Status, bytes.TrimSpace(body))
		}
	}
}

var challengeRE = regexp.MustCompile(`([a-z_]+)="([^"]*)"`)

func (c *Client) signIn(ctx context.Context, r Reference, challenge string) error {
	user, password := "", ""
	if c.Auth != nil {
		user, password = c.Auth(r.Registry)
	}
	if c.tokens == nil {
		c.tokens = map[string]string{}
	}
	key := r.Registry + "/" + r.Repository
	if strings.HasPrefix(strings.ToLower(challenge), "basic") {
		if user == "" {
			return fmt.Errorf("%s wants a user name and password", r.Registry)
		}
		req := &http.Request{Header: http.Header{}}
		req.SetBasicAuth(user, password)
		c.tokens[key] = req.Header.Get("Authorization")
		return nil
	}
	p := map[string]string{}
	for _, m := range challengeRE.FindAllStringSubmatch(challenge, -1) {
		p[m[1]] = m[2]
	}
	realm, err := url.Parse(p["realm"])
	if err != nil || realm.Host == "" || (realm.Scheme != "https" && realm.Hostname() != "localhost" && realm.Hostname() != "127.0.0.1") {
		return fmt.Errorf("%s asks for a sign-in VirtoMir does not know", r.Registry)
	}
	q := realm.Query()
	if p["service"] != "" {
		q.Set("service", p["service"])
	}
	q.Set("scope", "repository:"+r.Repository+":pull")
	realm.RawQuery = q.Encode()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, realm.String(), nil)
	if err != nil {
		return err
	}
	if user != "" {
		req.SetBasicAuth(user, password)
	}
	resp, err := c.http().Do(req)
	if err != nil {
		return fmt.Errorf("sign in to %s: %w", r.Registry, err)
	}
	defer resp.Body.Close()
	var out struct {
		Token  string `json:"token"`
		Access string `json:"access_token"`
	}
	if resp.StatusCode != http.StatusOK || json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&out) != nil {
		return fmt.Errorf("%s has no public image %s", r.Registry, r.Repository)
	}
	if out.Token == "" {
		out.Token = out.Access
	}
	c.tokens[key] = "Bearer " + out.Token
	return nil
}

func digestOf(b []byte) string {
	h := sha256.Sum256(b)
	return "sha256:" + hex.EncodeToString(h[:])
}

func (c *Client) manifest(ctx context.Context, r Reference) (manifest, string, error) {
	var m manifest
	resp, err := c.get(ctx, r, "manifests/"+r.manifestRef(), accept)
	if err != nil {
		return m, "", err
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxManifest))
	if err != nil {
		return m, "", err
	}
	d := digestOf(raw)
	if r.Digest != "" && d != r.Digest {
		return m, "", fmt.Errorf("the manifest of %s does not match its digest", r)
	}
	if err := json.Unmarshal(raw, &m); err != nil {
		return m, "", fmt.Errorf("the manifest of %s: %w", r, err)
	}
	return m, d, nil
}

// Pull downloads the image for a Linux host of arch (a Go architecture name) into the cache
// folder; layers it has already are not downloaded again. report says what goes on.
func (c *Client) Pull(ctx context.Context, r Reference, arch string, report func(string)) (Image, error) {
	img := Image{Reference: r}
	report("Asking " + r.Registry + " for " + r.Repository + "…")
	m, d, err := c.manifest(ctx, r)
	if err != nil {
		return img, err
	}
	if len(m.Manifests) > 0 {
		var archs []string
		found := false
		for _, x := range m.Manifests {
			if x.Platform == nil || x.Platform.OS != "linux" {
				continue
			}
			archs = append(archs, x.Platform.Architecture)
			if x.Platform.Architecture == arch && !found {
				found = true
				one := r
				one.Tag, one.Digest = "", x.Digest
				if m, d, err = c.manifest(ctx, one); err != nil {
					return img, err
				}
			}
		}
		if !found {
			return img, fmt.Errorf("%s has no image for this host (%s), only for %s", r, arch, strings.Join(archs, ", "))
		}
	}
	img.Digest = d
	raw, err := c.small(ctx, r, m.Config)
	if err != nil {
		return img, err
	}
	var cfg struct {
		Architecture string `json:"architecture"`
		OS           string `json:"os"`
		Config       Config `json:"config"`
	}
	if err := json.Unmarshal(raw, &cfg); err != nil {
		return img, fmt.Errorf("%s holds no container image: %w", r, err)
	}
	if cfg.OS != "" && cfg.OS != "linux" || cfg.Architecture != "" && cfg.Architecture != arch {
		return img, fmt.Errorf("%s is for %s/%s, this host is linux/%s", r, cfg.OS, cfg.Architecture, arch)
	}
	img.Config = cfg.Config
	for i, l := range m.Layers {
		report(fmt.Sprintf("Downloading %s: layer %d of %d (%d MiB)…", r.Repository, i+1, len(m.Layers), l.Size>>20))
		p, err := c.layer(ctx, r, l)
		if err != nil {
			return img, err
		}
		img.Layers, img.kinds = append(img.Layers, p), append(img.kinds, l.MediaType)
	}
	return img, nil
}

func (c *Client) small(ctx context.Context, r Reference, d descriptor) ([]byte, error) {
	if !digestRE.MatchString(d.Digest) {
		return nil, fmt.Errorf("%s: unknown digest %q", r, d.Digest)
	}
	resp, err := c.get(ctx, r, "blobs/"+d.Digest, "")
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxManifest))
	if err != nil {
		return nil, err
	}
	if digestOf(raw) != d.Digest {
		return nil, fmt.Errorf("%s: a download does not match its digest", r)
	}
	return raw, nil
}

func (c *Client) layer(ctx context.Context, r Reference, d descriptor) (string, error) {
	if !digestRE.MatchString(d.Digest) || d.Size < 0 || d.Size > maxLayer {
		return "", fmt.Errorf("%s: a layer VirtoMir does not take (%s, %d bytes)", r, d.Digest, d.Size)
	}
	if err := os.MkdirAll(c.Cache, 0o700); err != nil {
		return "", err
	}
	p := filepath.Join(c.Cache, "layer-"+strings.TrimPrefix(d.Digest, "sha256:"))
	if _, err := os.Stat(p); err == nil {
		now := time.Now()
		_ = os.Chtimes(p, now, now) // used: kept by Prune
		return p, nil
	}
	resp, err := c.get(ctx, r, "blobs/"+d.Digest, "")
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	tmp, err := os.CreateTemp(c.Cache, ".download-*")
	if err != nil {
		return "", err
	}
	defer os.Remove(tmp.Name())
	h := sha256.New()
	n, err := io.Copy(io.MultiWriter(tmp, h), io.LimitReader(resp.Body, d.Size+1))
	if err = errors.Join(err, tmp.Close()); err != nil {
		return "", fmt.Errorf("download %s: %w", r, err)
	}
	if n != d.Size || "sha256:"+hex.EncodeToString(h.Sum(nil)) != d.Digest {
		return "", fmt.Errorf("a layer of %s arrived damaged; try again", r)
	}
	return p, os.Rename(tmp.Name(), p)
}

// Prune removes cached layers nobody used for longer than age.
func (c *Client) Prune(age time.Duration) {
	entries, _ := os.ReadDir(c.Cache)
	for _, e := range entries {
		if i, err := e.Info(); err == nil && strings.HasPrefix(e.Name(), "layer-") && time.Since(i.ModTime()) > age {
			_ = os.Remove(filepath.Join(c.Cache, e.Name()))
		}
	}
}

// Unpack writes the image's files into folder, in order and with whiteouts, owned by the
// image's users moved up by shift (a user namespace). Nothing is ever written outside folder.
func (img Image) Unpack(ctx context.Context, folder string, shift int) error {
	root, err := os.OpenRoot(folder)
	if err != nil {
		return err
	}
	defer root.Close()
	for i, p := range img.Layers {
		if err := unpackLayer(ctx, root, p, img.kinds[i], shift); err != nil {
			return fmt.Errorf("unpack layer %d: %w", i+1, err)
		}
	}
	return nil
}

func unpackLayer(ctx context.Context, root *os.Root, file, kind string, shift int) error {
	f, err := os.Open(file)
	if err != nil {
		return err
	}
	defer f.Close()
	br := bufio.NewReaderSize(f, 1<<20)
	var r io.Reader = br
	magic, _ := br.Peek(4)
	switch {
	case bytes.HasPrefix(magic, []byte{0x1f, 0x8b}):
		gz, err := gzip.NewReader(br)
		if err != nil {
			return err
		}
		defer gz.Close()
		r = gz
	case bytes.Equal(magic, []byte{0x28, 0xb5, 0x2f, 0xfd}):
		z, err := zstd.NewReader(br)
		if err != nil {
			return err
		}
		defer z.Close()
		r = z
	case strings.HasSuffix(kind, "gzip"), strings.HasSuffix(kind, "zstd"):
		return errors.New("the layer is not compressed as it says")
	}
	return untar(ctx, root, tar.NewReader(r), shift)
}

func untar(ctx context.Context, root *os.Root, tr *tar.Reader, shift int) error {
	type dirTime struct {
		name string
		at   time.Time
	}
	var dirs []dirTime
	written := map[string]bool{} // by this layer: an opaque whiteout spares them
	for {
		h, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return err
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		name := strings.TrimPrefix(path.Clean("/"+h.Name), "/")
		if name == "" {
			continue
		}
		dir, base := path.Split(name)
		dir = strings.TrimSuffix(dir, "/")
		if base == ".wh..wh..opq" {
			if err := clearDir(root, dir, written); err != nil {
				return err
			}
			continue
		}
		if victim, ok := strings.CutPrefix(base, ".wh."); ok {
			if victim == "" || victim == "." || victim == ".." {
				continue
			}
			if err := root.RemoveAll(path.Join(dir, victim)); err != nil {
				return err
			}
			continue
		}
		if dir != "" {
			if err := root.MkdirAll(dir, 0o755); err != nil {
				return fmt.Errorf("%s: %w", dir, err)
			}
		}
		for p := name; p != "." && p != ""; p = path.Dir(p) {
			written[p] = true
		}
		mode := fs.FileMode(h.Mode & 0o777)
		special := h.FileInfo().Mode() & (fs.ModeSetuid | fs.ModeSetgid | fs.ModeSticky)
		old, statErr := root.Lstat(name)
		if statErr == nil && (h.Typeflag != tar.TypeDir || !old.IsDir()) {
			if err := root.RemoveAll(name); err != nil {
				return err
			}
		}
		switch h.Typeflag {
		case tar.TypeDir:
			if statErr != nil || !old.IsDir() {
				if err := root.Mkdir(name, 0o755); err != nil {
					return err
				}
			}
			dirs = append(dirs, dirTime{name, h.ModTime})
		case tar.TypeReg:
			f, err := root.OpenFile(name, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
			if err != nil {
				return err
			}
			_, err = io.Copy(f, tr)
			if err == nil {
				err = f.Chown(shifted(h.Uid, shift), shifted(h.Gid, shift))
			}
			if err == nil {
				if v := h.PAXRecords["SCHILY.xattr.security.capability"]; v != "" {
					err = setCapability(f, []byte(v), shift)
				}
			}
			if err = errors.Join(err, f.Close()); err != nil {
				return fmt.Errorf("%s: %w", name, err)
			}
		case tar.TypeSymlink:
			if err := root.Symlink(h.Linkname, name); err != nil {
				return err
			}
			if err := root.Lchown(name, shifted(h.Uid, shift), shifted(h.Gid, shift)); err != nil {
				return err
			}
			continue
		case tar.TypeLink:
			target := strings.TrimPrefix(path.Clean("/"+h.Linkname), "/")
			if err := root.Link(target, name); err != nil {
				return fmt.Errorf("%s: %w", name, err)
			}
			continue
		default: // devices, FIFOs and sockets: the container gets its own /dev
			continue
		}
		if err := root.Lchown(name, shifted(h.Uid, shift), shifted(h.Gid, shift)); err != nil {
			return err
		}
		if err := root.Chmod(name, mode|special); err != nil { // after chown, which clears setuid
			return err
		}
		if h.Typeflag == tar.TypeReg {
			_ = root.Chtimes(name, h.ModTime, h.ModTime)
		}
	}
	for i := len(dirs) - 1; i >= 0; i-- {
		_ = root.Chtimes(dirs[i].name, dirs[i].at, dirs[i].at)
	}
	return nil
}

// clearDir empties dir of what earlier layers put there.
func clearDir(root *os.Root, dir string, keep map[string]bool) error {
	if dir == "" {
		dir = "."
	}
	d, err := root.Open(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	names, err := d.Readdirnames(-1)
	d.Close()
	if err != nil {
		return err
	}
	for _, n := range names {
		if p := path.Join(dir, n); !keep[p] {
			if err := root.RemoveAll(p); err != nil {
				return err
			}
		}
	}
	return nil
}

func shifted(id, shift int) int {
	if shift == 0 {
		return id
	}
	if id < 0 || id > 65534 {
		id = 65534 // outside the container's range: nobody
	}
	return id + shift
}
