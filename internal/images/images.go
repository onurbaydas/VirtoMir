// Package images is the catalogue of cloud images: which official images a machine can
// start from, and where the distribution publishes the newest build and its checksum.
// It holds addresses only; the image itself is downloaded into a storage pool when a
// machine first needs it and is checked against the published checksum.
package images

import (
	"bufio"
	"bytes"
	"context"
	_ "embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/onurbaydas/virtomir/internal/signature"
)

// Prefix marks a catalogue image where a path is expected: "catalog:debian-13".
const Prefix = "catalog:"

// Image is one entry of the catalogue.
type Image struct {
	ID      string            `json:"id"`
	Name    string            `json:"name"`
	Sources map[string]Source `json:"sources"` // by Go architecture: amd64, arm64
}

// Source says where the newest build is. Sums and File are names in Dir, or regular
// expressions when they start with ^; the highest version that matches is taken.
type Source struct {
	Dir  string `json:"dir"`
	Sums string `json:"sums"`           // checksum file (SHA-256 or SHA-512)
	File string `json:"file,omitempty"` // "" = the checksum file's name without its last suffix
	// Signature signs the checksum file with the key named Key.
	Signature string `json:"signature,omitempty"`
	Key       string `json:"key,omitempty"`
}

// Build is a resolved image: what to download and what it must hash to.
type Build struct {
	URL    string
	Sum    string // hex, SHA-256 or SHA-512
	Signed bool   // the checksum was proven to come from the distribution
}

// Volume is the name a build is kept under in a storage pool; the checksum in it tells
// builds apart, so a newer build is a new file.
func (b Build) Volume(id string) string { return id + "." + b.Sum[:12] + ".qcow2" }

// IsVolume reports whether name is a kept build of image id.
func IsVolume(id, name string) bool {
	sum, ok := strings.CutPrefix(name, id+".")
	sum, ok2 := strings.CutSuffix(sum, ".qcow2")
	raw, err := hex.DecodeString(sum)
	return ok && ok2 && err == nil && len(raw) == 6
}

//go:embed catalog.json
var builtin []byte

// Catalog is the built-in list, plus the admin's own.
type Catalog struct {
	// Extra is a file or an https:// address of a list in the format of catalog.json. Its
	// entries come first and replace built-in ones with the same ID.
	Extra string
}

var idRE = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]{0,62}$`)

func parse(raw []byte) ([]Image, error) {
	var l []Image
	if err := json.Unmarshal(raw, &l); err != nil {
		return nil, err
	}
	for _, i := range l {
		if !idRE.MatchString(i.ID) || i.Name == "" || len(i.Sources) == 0 {
			return nil, fmt.Errorf("image %q needs an id (small letters, digits, . _ -), a name and sources", i.ID)
		}
		for arch, s := range i.Sources {
			u, err := url.Parse(s.Dir)
			if err != nil || u.Host == "" || u.Scheme != "https" && u.Scheme != "http" || !strings.HasSuffix(s.Dir, "/") {
				return nil, fmt.Errorf("image %s, %s: dir must be an http(s) address that ends in /", i.ID, arch)
			}
			if s.Sums == "" {
				return nil, fmt.Errorf("image %s, %s: without a checksum file (sums) it would not be checked", i.ID, arch)
			}
			for _, p := range []string{s.Sums, s.File} {
				if _, err := regexp.Compile(p); strings.HasPrefix(p, "^") && err != nil {
					return nil, fmt.Errorf("image %s, %s: %w", i.ID, arch, err)
				}
			}
			if s.Signature != "" && keyring(s.Key) == nil {
				return nil, fmt.Errorf("image %s, %s: unknown key %q", i.ID, arch, s.Key)
			}
		}
	}
	return l, nil
}

func keyring(name string) *signature.Keyring {
	if name == "ubuntu" {
		return signature.UbuntuCloud()
	}
	return nil
}

// List is every image for this host's architecture. When Extra cannot be read, the
// built-in images are returned together with the error.
func (c Catalog) List(ctx context.Context) ([]Image, error) {
	l, err := parse(builtin)
	if err != nil {
		return nil, err
	}
	if c.Extra != "" {
		var raw []byte
		if strings.HasPrefix(c.Extra, "https://") || strings.HasPrefix(c.Extra, "http://") {
			raw, err = get(ctx, c.Extra)
		} else {
			raw, err = os.ReadFile(c.Extra)
		}
		var own []Image
		if err == nil {
			own, err = parse(raw)
		}
		if err != nil {
			err = fmt.Errorf("image catalogue %s: %w", c.Extra, err)
		} else {
			l = slices.DeleteFunc(l, func(i Image) bool {
				return slices.ContainsFunc(own, func(o Image) bool { return o.ID == i.ID })
			})
			l = append(own, l...)
		}
	}
	return slices.DeleteFunc(l, func(i Image) bool { _, ok := i.Sources[runtime.GOARCH]; return !ok }), err
}

// ErrUnknown: the catalogue has no such image for this architecture.
var ErrUnknown = errors.New("the image catalogue has no such image")

// Get finds one image.
func (c Catalog) Get(ctx context.Context, id string) (Image, error) {
	l, err := c.List(ctx)
	for _, i := range l {
		if i.ID == id {
			return i, nil
		}
	}
	if err != nil {
		return Image{}, err
	}
	return Image{}, fmt.Errorf("%w: %s", ErrUnknown, id)
}

// HTTP fetches lists and checksum files; tests replace it.
var HTTP = &http.Client{Timeout: 30 * time.Second}

func get(ctx context.Context, u string) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", "VirtoMir")
	resp, err := HTTP.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("%s answered %s", u, resp.Status)
	}
	const most = 8 << 20
	raw, err := io.ReadAll(io.LimitReader(resp.Body, most+1))
	if err == nil && len(raw) > most {
		err = fmt.Errorf("%s is too big for a list", u)
	}
	return raw, err
}

// Resolve asks the distribution for the newest build of i.
func (i Image) Resolve(ctx context.Context) (Build, error) {
	s, ok := i.Sources[runtime.GOARCH]
	if !ok {
		return Build{}, fmt.Errorf("%w for %s: %s", ErrUnknown, runtime.GOARCH, i.ID)
	}
	sumsName := s.Sums
	if strings.HasPrefix(sumsName, "^") {
		page, err := get(ctx, s.Dir)
		if err != nil {
			return Build{}, err
		}
		if sumsName = newest(links(page), sumsName); sumsName == "" {
			return Build{}, fmt.Errorf("%s has no checksum file for %s any more", s.Dir, i.Name)
		}
	}
	sums, err := get(ctx, s.Dir+sumsName)
	if err != nil {
		return Build{}, err
	}
	b := Build{}
	if s.Signature != "" {
		sig, err := get(ctx, s.Dir+s.Signature)
		if err != nil {
			return Build{}, err
		}
		if err := keyring(s.Key).Verify(bytes.NewReader(sums), bytes.NewReader(sig)); err != nil {
			return Build{}, fmt.Errorf("the checksums of %s are not signed by its publisher, so it was not downloaded: %w", i.Name, err)
		}
		b.Signed = true
	}
	list := parseSums(sums)
	file := s.File
	if file == "" {
		file = sumsName[:strings.LastIndexByte(sumsName, '.')]
	}
	if strings.HasPrefix(file, "^") {
		names := make([]string, 0, len(list))
		for n := range list {
			names = append(names, n)
		}
		file = newest(names, file)
	}
	b.Sum = list[file]
	if b.Sum == "" && len(list) == 1 {
		b.Sum = list[""] // a checksum on its own, for the one file it is named after
	}
	if file == "" || b.Sum == "" {
		return Build{}, fmt.Errorf("%s lists no checksum for %s", s.Dir+sumsName, i.Name)
	}
	b.URL = s.Dir + url.PathEscape(file)
	return b, nil
}

var bsdSum = regexp.MustCompile(`^SHA(?:256|512) ?\(([^)]+)\) = ([0-9a-fA-F]+)$`)

// parseSums reads "hash  name", "hash *name", "SHA256 (name) = hash" and a hash alone;
// other lines (comments, a clear-text signature) are skipped.
func parseSums(raw []byte) map[string]string {
	out := map[string]string{}
	put := func(name, sum string) {
		if b, err := hex.DecodeString(sum); err == nil && (len(b) == 32 || len(b) == 64) {
			out[name] = strings.ToLower(sum)
		}
	}
	sc := bufio.NewScanner(bytes.NewReader(raw))
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if m := bsdSum.FindStringSubmatch(line); m != nil {
			put(m[1], m[2])
			continue
		}
		switch f := strings.Fields(line); len(f) {
		case 1:
			put("", f[0])
		case 2:
			name := strings.TrimPrefix(f[1], "*")
			put(name[strings.LastIndexByte(name, '/')+1:], f[0])
		}
	}
	return out
}

var href = regexp.MustCompile(`href="([^"/?#]+)"`)

// links are the files a web server's directory page lists.
func links(page []byte) []string {
	var out []string
	for _, m := range href.FindAllSubmatch(page, -1) {
		if n, err := url.PathUnescape(string(m[1])); err == nil && !strings.Contains(n, "/") {
			out = append(out, n)
		}
	}
	return out
}

// newest is the name with the highest version among those that match pattern.
func newest(names []string, pattern string) string {
	re, err := regexp.Compile(pattern)
	if err != nil {
		return ""
	}
	best := ""
	for _, n := range names {
		if re.MatchString(n) && (best == "" || versionLess(best, n)) {
			best = n
		}
	}
	return best
}

var chunk = regexp.MustCompile(`[0-9]+|[^0-9]+`)

// versionLess compares numbers inside names as numbers: r9 comes before r10.
func versionLess(a, b string) bool {
	x, y := chunk.FindAllString(a, -1), chunk.FindAllString(b, -1)
	for i := 0; i < len(x) && i < len(y); i++ {
		m, e1 := strconv.ParseUint(x[i], 10, 64)
		n, e2 := strconv.ParseUint(y[i], 10, 64)
		if e1 == nil && e2 == nil {
			if m != n {
				return m < n
			}
		} else if x[i] != y[i] {
			return x[i] < y[i]
		}
	}
	return len(x) < len(y)
}
