package ids

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Suricata runs the program of the distribution with a configuration of our own.
type Suricata struct {
	// Dir is where it reads from: not in VirtoMir's state folder, which is closed to others.
	Dir string
	// URL has the rules; %s is Suricata's version.
	URL string
}

const (
	// User is who it runs as.
	User = "virtomir-ids"
	// DefaultDir and RulesURL are where things are on a real host.
	DefaultDir = "/var/lib/virtomir-ids"
	RulesURL   = "https://rules.emergingthreats.net/open/suricata-%s/emerging.rules.tar.gz"

	maxRules = 200 << 20 // unpacked
)

// left out: what is no attack (policies, games, chat), what its authors took out of use, and
// what they say is only for hunting by hand.
var leftOut = []string{"info", "hunting", "deleted", "retired", "games", "chat", "inappropriate", "policy", "p2p", "dyn_dns", "voip"}

const config = `%%YAML 1.1
---
# Written by VirtoMir; changes are lost.
vars:
  address-groups:
    HOME_NET: "[10.0.0.0/8,172.16.0.0/12,192.168.0.0/16,100.64.0.0/10,fc00::/7,fe80::/10]"
    EXTERNAL_NET: any
    HTTP_SERVERS: $HOME_NET
    SMTP_SERVERS: $HOME_NET
    SQL_SERVERS: $HOME_NET
    DNS_SERVERS: $HOME_NET
    TELNET_SERVERS: $HOME_NET
    AIM_SERVERS: $EXTERNAL_NET
    DC_SERVERS: $HOME_NET
    DNP3_SERVER: $HOME_NET
    DNP3_CLIENT: $HOME_NET
    MODBUS_CLIENT: $HOME_NET
    MODBUS_SERVER: $HOME_NET
    ENIP_CLIENT: $HOME_NET
    ENIP_SERVER: $HOME_NET
  port-groups:
    HTTP_PORTS: "80"
    SHELLCODE_PORTS: "!80"
    ORACLE_PORTS: 1521
    SSH_PORTS: 22
    DNP3_PORTS: 20000
    MODBUS_PORTS: 502
    FILE_DATA_PORTS: "[$HTTP_PORTS,110,143]"
    FTP_PORTS: 21
    GENEVE_PORTS: 6081
    VXLAN_PORTS: 4789
    TEREDO_PORTS: 3544
    SIP_PORTS: "[5060, 5061]"
default-log-dir: %[1]s/run
default-rule-path: %[1]s
rule-files: [virtomir.rules]
classification-file: %[1]s/classification.config
reference-config-file: %[1]s/reference.config
threshold-file: %[1]s/threshold.config
outputs:
  - eve-log:
      enabled: yes
      filetype: unix_stream
      filename: %[1]s/found.sock
      types:
        - alert:
            metadata: no
logging:
  default-log-level: error
  outputs:
    - console:
        enabled: yes
stats:
  enabled: no
unix-command:
  enabled: no
capture:
  disable-offloading: false
af-packet:
`

var (
	bridgeRE  = regexp.MustCompile(`^[A-Za-z0-9_.:-]{1,15}$`)
	versionRE = regexp.MustCompile(`version (\d+\.\d+\.\d+)`)
)

func (x Suricata) config(bridges []string) (string, error) {
	b := &strings.Builder{}
	fmt.Fprintf(b, config, x.Dir)
	for i, n := range bridges {
		if !bridgeRE.MatchString(n) {
			return "", fmt.Errorf("%w: %q is not a bridge", ErrInvalid, n)
		}
		fmt.Fprintf(b, "  - interface: \"%s\"\n    threads: 1\n    cluster-id: %d\n    cluster-type: cluster_flow\n    defrag: yes\n    checksum-checks: no\n", n, 90-i%80)
	}
	return b.String(), nil
}

// Prepare makes the user it runs as.
func Prepare(ctx context.Context) error {
	if _, err := user.Lookup(User); err == nil {
		return nil
	}
	shell := "/usr/sbin/nologin"
	if out, err := exec.CommandContext(ctx, "useradd", "--system", "--no-create-home", "--user-group", "--shell", shell, User).CombinedOutput(); err != nil {
		return fmt.Errorf("make the user %s: %w: %s", User, err, bytes.TrimSpace(out))
	}
	return nil
}

// Rules fetches them and puts together those that count.
func (x Suricata) Rules(ctx context.Context) (int, error) {
	out, err := exec.CommandContext(ctx, "suricata", "-V").Output()
	if err != nil {
		return 0, fmt.Errorf("suricata: %w", err)
	}
	v := versionRE.FindSubmatch(out)
	if v == nil {
		return 0, fmt.Errorf("suricata did not say which version it is")
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Minute)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, fmt.Sprintf(x.URL, v[1]), nil)
	if err != nil {
		return 0, err
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		return 0, err
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return 0, fmt.Errorf("%s answers %s", req.URL.Host, res.Status)
	}
	rules, class, err := readRules(res.Body)
	if err != nil {
		return 0, fmt.Errorf("read the rules: %w", err)
	}
	n := 0
	for l := range bytes.Lines(rules) {
		if bytes.HasPrefix(l, []byte("alert ")) {
			n++
		}
	}
	if n < 1000 {
		return 0, fmt.Errorf("%s sent only %d rules", req.URL.Host, n)
	}
	if err := os.MkdirAll(x.Dir, 0o755); err != nil {
		return 0, err
	}
	for name, b := range map[string][]byte{"virtomir.rules": rules, "classification.config": class, "reference.config": nil, "threshold.config": nil} {
		if name == "reference.config" {
			b = []byte("config reference: url http://\n")
		}
		f := filepath.Join(x.Dir, name)
		if err := os.WriteFile(f+".new", b, 0o644); err != nil {
			return 0, err
		}
		if err := os.Rename(f+".new", f); err != nil {
			return 0, err
		}
	}
	return n, nil
}

// readRules takes the rules that count, and the classes they name, out of the archive.
func readRules(r io.Reader) (rules, class []byte, err error) {
	z, err := gzip.NewReader(r)
	if err != nil {
		return nil, nil, err
	}
	var b bytes.Buffer
	for t := tar.NewReader(io.LimitReader(z, maxRules)); ; {
		h, err := t.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, nil, err
		}
		name := filepath.Base(h.Name)
		if name == "classification.config" {
			if class, err = io.ReadAll(t); err != nil {
				return nil, nil, err
			}
		}
		kind, ok := strings.CutSuffix(name, ".rules")
		if !ok || h.Typeflag != tar.TypeReg || slices.Contains(leftOut, strings.TrimPrefix(kind, "emerging-")) {
			continue
		}
		if _, err := io.Copy(&b, t); err != nil {
			return nil, nil, err
		}
		b.WriteByte('\n')
	}
	if class == nil {
		return nil, nil, errors.New("the archive has no classification.config")
	}
	return b.Bytes(), class, nil
}

// Listen runs Suricata. It has one right, to read packets: it cannot change the network, and
// nothing of the host but what everybody may read.
func (x Suricata) Listen(ctx context.Context, bridges []string, up func(), found func(Finding)) error {
	u, err := user.Lookup(User)
	if err != nil {
		return err
	}
	uid, _ := strconv.Atoi(u.Uid)
	gid, _ := strconv.Atoi(u.Gid)
	text, err := x.config(bridges)
	if err != nil {
		return err
	}
	run := filepath.Join(x.Dir, "run")
	if err := os.MkdirAll(run, 0o750); err != nil {
		return err
	}
	if err := os.Chown(run, uid, gid); err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(x.Dir, "suricata.yaml"), []byte(text), 0o644); err != nil {
		return err
	}
	sock := filepath.Join(x.Dir, "found.sock")
	// The socket's own folder belongs to root, so that the program cannot put another one there.
	if err := os.Remove(sock); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	l, err := net.ListenUnix("unix", &net.UnixAddr{Name: sock, Net: "unix"})
	if err != nil {
		return err
	}
	defer l.Close()
	if err := errors.Join(os.Chown(sock, uid, gid), os.Chmod(sock, 0o600)); err != nil {
		return err
	}
	var wg sync.WaitGroup
	defer wg.Wait()
	defer l.Close()
	wg.Go(func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			stop := context.AfterFunc(ctx, func() { c.Close() })
			_ = readEvents(c, found)
			stop()
			c.Close()
		}
	})
	const caps = "-all,+net_raw"
	cmd := exec.CommandContext(ctx, "setpriv", "--reuid", u.Uid, "--regid", u.Gid, "--clear-groups", "--inh-caps="+caps, "--ambient-caps="+caps, "--bounding-set="+caps, "--no-new-privs",
		"suricata", "-c", filepath.Join(x.Dir, "suricata.yaml"), "--af-packet")
	cmd.Cancel = func() error { return cmd.Process.Signal(os.Interrupt) }
	cmd.WaitDelay = 20 * time.Second
	said := &lastBytes{}
	cmd.Stdout, cmd.Stderr = said, said
	if err := cmd.Start(); err != nil {
		return err
	}
	// It has read its rules when it opens the bridges.
	ready := make(chan struct{})
	wg.Go(func() {
		t := time.NewTicker(time.Second)
		defer t.Stop()
		for {
			select {
			case <-ready:
				return
			case <-t.C:
				if listening(u.Uid) {
					up()
					return
				}
			}
		}
	})
	err = cmd.Wait()
	close(ready)
	l.Close()
	if err != nil && ctx.Err() == nil {
		return fmt.Errorf("suricata: %w: %s", err, said.String())
	}
	return nil
}

// listening: the user it runs as has a packet socket open.
func listening(uid string) bool {
	b, err := os.ReadFile("/proc/net/packet")
	if err != nil {
		return false
	}
	return slices.ContainsFunc(strings.Split(string(b), "\n"), func(l string) bool {
		f := strings.Fields(l)
		return len(f) >= 9 && f[7] == uid
	})
}

// lastBytes keeps the end of what a program says.
type lastBytes struct {
	mu sync.Mutex
	b  []byte
}

func (l *lastBytes) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.b = append(l.b, p...); len(l.b) > 1000 {
		l.b = slices.Clone(l.b[len(l.b)-1000:])
	}
	return len(p), nil
}

func (l *lastBytes) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return strings.TrimSpace(strings.ToValidUTF8(string(l.b), ""))
}

// ofContainers are bridges that Docker, Podman and Kubernetes make for themselves.
var ofContainers = regexp.MustCompile(`^(docker\d+|br-[0-9a-f]{12}|podman\d+|cni.*|flannel.*|lxcbr\d+|kube-.*)$`)

// LinuxBridges are this host's bridges, except those of containers.
func LinuxBridges() []string {
	dirs, _ := filepath.Glob("/sys/class/net/*/bridge")
	out := []string{}
	for _, d := range dirs {
		if n := filepath.Base(filepath.Dir(d)); bridgeRE.MatchString(n) && !ofContainers.MatchString(n) {
			out = append(out, n)
		}
	}
	slices.Sort(out)
	return out
}
