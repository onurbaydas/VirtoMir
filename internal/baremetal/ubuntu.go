package baremetal

// Ubuntu Server next to Debian: the netboot kernel and initrd load the installer's ISO from
// VirtoMir over HTTP and take their answers (autoinstall) from it as cloud-init data.

import (
	"archive/tar"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"
)

// Systems VirtoMir installs.
const (
	OSDebian = "debian13"
	OSUbuntu = "ubuntu2404"
)

// OSNames are the systems with their names.
var OSNames = map[string]string{OSDebian: "Debian 13", OSUbuntu: "Ubuntu 24.04 LTS"}

// UbuntuMirror is where Ubuntu's releases are.
const UbuntuMirror = "https://releases.ubuntu.com/24.04"

var ubuntuFiles = []string{"linux", "initrd", "server.iso"}

var (
	ubuntuISO = regexp.MustCompile(`^ubuntu-24\.04(\.\d+)?-live-server-amd64\.iso$`)
	ubuntuNet = regexp.MustCompile(`^ubuntu-24\.04(\.\d+)?-netboot-amd64\.tar\.gz$`)
)

func fetch(ctx context.Context, client *http.Client, url string) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	res, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	if res.StatusCode != http.StatusOK {
		res.Body.Close()
		return nil, fmt.Errorf("%s: %s", url, res.Status)
	}
	return res, nil
}

// readSums reads a SHA256SUMS file: name → sum.
func readSums(ctx context.Context, client *http.Client, url string) (map[string]string, error) {
	res, err := fetch(ctx, client, url)
	if err != nil {
		return nil, err
	}
	defer res.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(res.Body, 1<<20))
	if err != nil {
		return nil, err
	}
	sums := map[string]string{}
	for line := range strings.Lines(string(raw)) {
		if f := strings.Fields(line); len(f) == 2 {
			sums[strings.TrimPrefix(strings.TrimPrefix(f[1], "*"), "./")] = f[0]
		}
	}
	return sums, nil
}

// FetchUbuntu downloads Ubuntu's netboot files and server ISO (about 3 GB) into
// dir/ubuntu2404, checked against the release's SHA256SUMS.
func FetchUbuntu(ctx context.Context, client *http.Client, mirror, dir string, report func(string)) error {
	sums, err := readSums(ctx, client, mirror+"/SHA256SUMS")
	if err != nil {
		return err
	}
	iso, boot := "", ""
	for name := range sums {
		// The newest point release is the only one listed; the longest name wins if not.
		if ubuntuISO.MatchString(name) && (len(name) > len(iso) || len(name) == len(iso) && name > iso) {
			iso = name
		}
		if ubuntuNet.MatchString(name) && (len(name) > len(boot) || len(name) == len(boot) && name > boot) {
			boot = name
		}
	}
	if iso == "" || boot == "" {
		return errors.New("the release lists no server ISO or netboot files")
	}
	out := filepath.Join(dir, OSUbuntu)
	if err := os.MkdirAll(out, 0o755); err != nil {
		return err
	}
	get := func(name, to string) error {
		if have, err := fileSum(to); err == nil && have == sums[name] {
			return nil // here already
		}
		res, err := fetch(ctx, client, mirror+"/"+name)
		if err != nil {
			return err
		}
		defer res.Body.Close()
		f, err := os.Create(to + ".part")
		if err != nil {
			return err
		}
		h := sha256.New()
		_, err = io.Copy(io.MultiWriter(f, h), &counted{r: res.Body, total: res.ContentLength, what: name, report: report})
		if cerr := f.Close(); err == nil {
			err = cerr
		}
		if err == nil && hex.EncodeToString(h.Sum(nil)) != sums[name] {
			err = fmt.Errorf("%s does not match its SHA-256 checksum", name)
		}
		if err != nil {
			_ = os.Remove(to + ".part")
			return err
		}
		return os.Rename(to+".part", to)
	}
	pack := filepath.Join(out, "netboot.tar.gz")
	if err := get(boot, pack); err != nil {
		return err
	}
	if err := unpackNetboot(pack, out); err != nil {
		return err
	}
	return get(iso, filepath.Join(out, "server.iso"))
}

func fileSum(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

type counted struct {
	r           io.Reader
	done, total int64
	what        string
	last        time.Time
	report      func(string)
}

func (c *counted) Read(p []byte) (int, error) {
	n, err := c.r.Read(p)
	c.done += int64(n)
	if c.total > 0 && time.Since(c.last) > time.Second {
		c.last = time.Now()
		c.report(fmt.Sprintf("%s: %d %%", c.what, c.done*100/c.total))
	}
	return n, err
}

// unpackNetboot takes the kernel and the initrd out of the netboot archive.
func unpackNetboot(archive, out string) error {
	f, err := os.Open(archive)
	if err != nil {
		return err
	}
	defer f.Close()
	z, err := gzip.NewReader(f)
	if err != nil {
		return err
	}
	found := 0
	for t := tar.NewReader(z); ; {
		h, err := t.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return err
		}
		name := strings.TrimPrefix(h.Name, "./")
		if h.Typeflag != tar.TypeReg || (name != "amd64/linux" && name != "amd64/initrd") {
			continue
		}
		to := filepath.Join(out, strings.TrimPrefix(name, "amd64/"))
		w, err := os.Create(to + ".part")
		if err != nil {
			return err
		}
		_, err = io.Copy(w, io.LimitReader(t, 512<<20))
		if cerr := w.Close(); err == nil {
			err = cerr
		}
		if err != nil {
			return err
		}
		if err := os.Rename(to+".part", to); err != nil {
			return err
		}
		found++
	}
	if found != 2 {
		return errors.New("the netboot archive holds no kernel and initrd for amd64")
	}
	return nil
}

func ubuntuIPXE(h Host, b string) string {
	return fmt.Sprintf(`#!ipxe
echo VirtoMir installs Ubuntu 24.04 and VirtoMir on %[1]s
kernel %[2]s/boot/files/ubuntu2404/linux initrd=initrd ip=dhcp url=%[2]s/boot/files/ubuntu2404/server.iso autoinstall ds=nocloud-net;s=%[2]s/boot/%[3]s/ ---
initrd %[2]s/boot/files/ubuntu2404/initrd
boot
`, h.Name, b, h.Token)
}

// Autoinstall answers every question of Ubuntu's installer. The disk is erased. JSON is YAML,
// and its quoting leaves nothing to chance.
func Autoinstall(h Host, s Settings) string {
	password := h.PasswordHash
	if password == "" {
		password = "!"
	}
	disk := map[string]any{"size": "largest"}
	if h.Disk != "" {
		disk = map[string]any{"path": h.Disk}
	}
	nic := map[string]any{"match": map[string]string{"macaddress": h.MAC}, "dhcp4": true}
	if st := h.Static; st != nil {
		nic["dhcp4"], nic["addresses"] = false, []string{st.Address}
		if st.Gateway != "" {
			nic["routes"] = []map[string]string{{"to": "default", "via": st.Gateway}}
		}
		if len(st.DNS) > 0 {
			nic["nameservers"] = map[string]any{"addresses": st.DNS}
		}
	}
	keys := h.SSHKeys
	if keys == nil {
		keys = []string{}
	}
	raw, _ := json.MarshalIndent(map[string]any{"autoinstall": map[string]any{
		"version": 1, "locale": "en_US.UTF-8", "keyboard": map[string]string{"layout": "us"}, "timezone": "Etc/UTC",
		"identity": map[string]string{"hostname": h.Name, "username": "virtomir", "realname": "VirtoMir admin", "password": password},
		"ssh":      map[string]any{"install-server": true, "allow-pw": h.PasswordHash != "", "authorized-keys": keys},
		"storage":  map[string]any{"layout": map[string]any{"name": "direct", "match": disk}},
		"network":  map[string]any{"version": 2, "ethernets": map[string]any{"boot": nic}},
		"packages": []string{"curl", "ca-certificates"},
		"shutdown": "reboot",
		"late-commands": []string{fmt.Sprintf(
			"curtin in-target --target=/target -- sh -c 'curl -fsS %s/boot/%s/late.sh -o /root/virtomir-late.sh && sh /root/virtomir-late.sh > /var/log/virtomir-install.log 2>&1'", s.Base(), h.Token)},
	}}, "", "  ")
	return "#cloud-config\n# Written by VirtoMir for " + h.Name + ". Installs Ubuntu 24.04 and VirtoMir; erases the disk.\n" + string(raw) + "\n"
}
