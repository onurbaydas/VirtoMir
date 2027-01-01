package api

// What the platforms on other hosts have beyond internal/api/hypervisors.go (ADR-0086): adding
// a host with its address and password, hardware changes, clones, moves, screens, backups and
// charts.

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/coder/websocket" // ISC

	"github.com/onurbaydas/virtomir/internal/activity"
	"github.com/onurbaydas/virtomir/internal/alerts"
	"github.com/onurbaydas/virtomir/internal/auth"
	"github.com/onurbaydas/virtomir/internal/baremetal"
	"github.com/onurbaydas/virtomir/internal/cluster"
	"github.com/onurbaydas/virtomir/internal/hostsetup"
	"github.com/onurbaydas/virtomir/internal/hypervisors"
	"github.com/onurbaydas/virtomir/internal/imports"
	"github.com/onurbaydas/virtomir/internal/perm"
	"github.com/onurbaydas/virtomir/internal/project"
	"github.com/onurbaydas/virtomir/internal/reports"
	"github.com/onurbaydas/virtomir/internal/virt"
)

func (s *Server) platformRoutes(mux *routeMux) {
	mux.HandleFunc("POST /api/v1/hypervisors/detect", s.detectPlatform)
	mux.HandleFunc("POST /api/v1/hypervisors/scan", s.scanPlatforms)
	mux.HandleFunc("POST /api/v1/hypervisors/install", s.installOnHost)
	mux.HandleFunc("GET /api/v1/hypervisors/hosts", s.listPlatformHosts)
	mux.HandleFunc("PUT /api/v1/hypervisors/remotes/{hv}", s.updateRemoteHypervisor)
	mux.HandleFunc("GET /api/v1/hypervisors/{hv}/inventory", s.platformInventory)
	mux.HandleFunc("GET /api/v1/hypervisors/{hv}/history", s.platformHistory)
	mux.HandleFunc("GET /api/v1/hypervisors/{hv}/machines/{id}/history", s.platformMachineHistory)
	mux.HandleFunc("PUT /api/v1/hypervisors/{hv}/machines/{id}/hardware", s.changePlatformMachine)
	mux.HandleFunc("PUT /api/v1/hypervisors/{hv}/machines/{id}/project", s.setPlatformProject)
	mux.HandleFunc("POST /api/v1/hypervisors/{hv}/machines/{id}/clone", s.clonePlatformMachine)
	mux.HandleFunc("POST /api/v1/hypervisors/{hv}/machines/{id}/migrate", s.migratePlatformMachine)
	mux.HandleFunc("POST /api/v1/hypervisors/{hv}/machines/{id}/backup", s.backupPlatformMachine)
	mux.HandleFunc("POST /api/v1/hypervisors/{hv}/machines/{id}/import", s.importPlatformMachine)
	mux.HandleFunc("GET /api/v1/hypervisors/{hv}/machines/{id}/screen", s.platformScreen)
	mux.HandleFunc("GET /api/v1/hypervisors/{hv}/machines/{id}/link", s.platformLink)
}

// ---- adding hosts ------------------------------------------------------------------------

func (s *Server) detectPlatform(w http.ResponseWriter, r *http.Request) {
	var b struct {
		Address string `json:"address"`
	}
	if !s.decode(w, r, &b) {
		return
	}
	found, err := s.hypervisors.Detect(r.Context(), b.Address)
	if err != nil {
		s.writeError(w, err)
		return
	}
	s.writeJSON(w, http.StatusOK, map[string]any{"found": found})
}

func (s *Server) scanPlatforms(w http.ResponseWriter, r *http.Request) {
	found, err := s.hypervisors.Scan(r.Context())
	if err != nil {
		s.writeError(w, err)
		return
	}
	s.writeJSON(w, http.StatusOK, map[string]any{"found": found})
}

// newRemote is a host to add. When its certificate or SSH identity is new, the answer is a
// Confirm instead, and the same request comes again with what a person recognised.
type newRemote struct {
	hypervisors.Remote
	SSHFingerprint string `json:"sshFingerprint"`
}

// Confirm is what a person has to compare before anything is sent to a host.
type Confirm struct {
	Fingerprint    string `json:"fingerprint,omitempty"`    // SHA-256 of the certificate
	SSHFingerprint string `json:"sshFingerprint,omitempty"` // as ssh-keygen -l prints it
}

// sshHost is the host[:port] of user@host[:port].
func sshHost(address string) (user, host string) {
	user, host, ok := strings.Cut(strings.TrimSpace(address), "@")
	if !ok {
		return "root", user
	}
	return user, host
}

// proxmoxSSH is where root's password opens SSH too; Proxmox VE hands disks out only there.
func proxmoxSSH(r hypervisors.Remote) string {
	if r.Kind != hypervisors.Proxmox || r.Password == "" || r.Username != "root" && r.Username != "root@pam" {
		return ""
	}
	base, err := imports.HTTPSHost(r.Address, "8006")
	if err != nil {
		return ""
	}
	u, err := url.Parse(base)
	if err != nil {
		return ""
	}
	if strings.Contains(u.Hostname(), ":") {
		return "[" + u.Hostname() + "]"
	}
	return u.Hostname()
}

func (s *Server) addRemoteHypervisor(w http.ResponseWriter, r *http.Request) {
	var body newRemote
	if !s.decode(w, r, &body) {
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 90*time.Second)
	defer cancel()
	ask, err := s.prepareRemote(ctx, &body)
	if err != nil {
		s.importsError(w, err)
		return
	}
	if ask != nil {
		s.writeJSON(w, http.StatusOK, map[string]any{"confirm": ask})
		return
	}
	info, err := s.hypervisors.AddRemote(ctx, body.Remote)
	if err != nil {
		s.writeError(w, err)
		return
	}
	s.writeJSON(w, http.StatusCreated, info)
}

// prepareRemote asks for what has to be confirmed, then puts this host's SSH key where the
// platform is reached over SSH.
func (s *Server) prepareRemote(ctx context.Context, b *newRemote) (*Confirm, error) {
	var ask Confirm
	b.Address = strings.TrimSpace(b.Address)
	user, host := sshHost(b.Address)
	overSSH := hypervisors.OverSSH(b.Kind)
	if overSSH {
		if !strings.Contains(b.Address, "@") {
			b.Address = user + "@" + b.Address
		}
		if err := imports.CheckSSH(b.Address); err != nil {
			return nil, err
		}
	} else if b.Kind != hypervisors.Incus {
		err := s.hypervisors.Check(ctx, b.Remote)
		var cert *imports.UntrustedCert
		if errors.As(err, &cert) {
			ask.Fingerprint = cert.Fingerprint
		} else if err != nil {
			return nil, err
		}
		user, host = "root", proxmoxSSH(b.Remote)
	}
	if host == "" || b.Kind == hypervisors.Incus {
		return ask.orNil(), nil
	}
	fp, known, err := s.hostSetup.HostKey(ctx, host)
	switch {
	case err != nil && overSSH:
		return nil, err
	case errors.Is(err, hostsetup.ErrChanged):
		return nil, err
	case err != nil: // Proxmox VE without SSH: everything but its disks works
		return ask.orNil(), nil
	case !known && b.SSHFingerprint == "":
		ask.SSHFingerprint = fp
	}
	if ask != (Confirm{}) {
		return &ask, nil
	}
	if !known {
		if err := s.hostSetup.Trust(ctx, host, b.SSHFingerprint); err != nil {
			return nil, err
		}
	}
	if b.Password == "" {
		return nil, nil
	}
	if err := s.putKey(ctx, b.Kind, user, host, b.Password); err != nil {
		if !overSSH {
			s.log.Warn("Proxmox VE without SSH: no backups and copies of its machines", "host", host, "err", err)
			return nil, nil
		}
		return nil, err
	}
	if !overSSH {
		b.SSH = user + "@" + host
	}
	return nil, nil
}

func (c Confirm) orNil() *Confirm {
	if c == (Confirm{}) {
		return nil
	}
	return &c
}

// putKey signs in with the password once and leaves this host's key there.
func (s *Server) putKey(ctx context.Context, kind, user, host, password string) error {
	name, _ := os.Hostname()
	key, err := s.hostSetup.PublicKey(ctx, "virtomir@"+name)
	if err != nil {
		return err
	}
	to := hostsetup.SSHTarget{User: user, Host: host}
	if kind == hypervisors.HyperV {
		// Windows reads the keys of administrators from one file, which only they may write.
		to.Command = imports.EncodedPowerShell(`$ErrorActionPreference='Stop'
$k='` + strings.TrimSpace(key) + `'
$admin=([Security.Principal.WindowsPrincipal][Security.Principal.WindowsIdentity]::GetCurrent()).IsInRole([Security.Principal.WindowsBuiltInRole]::Administrator)
if($admin){$f="$env:ProgramData\ssh\administrators_authorized_keys"}else{$f="$env:USERPROFILE\.ssh\authorized_keys";New-Item -ItemType Directory -Force (Split-Path $f)|Out-Null}
if(!(Test-Path $f) -or !(Select-String -Path $f -SimpleMatch $k.Split(' ')[1] -Quiet)){Add-Content -Path $f -Value $k -Encoding ascii}
if($admin){icacls $f /inheritance:r /grant '*S-1-5-32-544:F' '*S-1-5-18:F'|Out-Null}`)
	}
	if err := s.hostSetup.CopyKeyAs(ctx, to, password, key); err != nil {
		return err
	}
	s.log.Info("SSH key added on another host", "host", host, "user", user)
	return nil
}

// updateRemoteHypervisor takes a new password or a certificate that was renewed.
func (s *Server) updateRemoteHypervisor(w http.ResponseWriter, r *http.Request) {
	var b struct {
		Username    string `json:"username"`
		Password    string `json:"password"`
		Fingerprint string `json:"fingerprint"`
	}
	if !s.decode(w, r, &b) {
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), time.Minute)
	defer cancel()
	info, err := s.hypervisors.UpdateRemote(ctx, r.PathValue("hv"), b.Username, b.Password, b.Fingerprint)
	var cert *imports.UntrustedCert
	switch {
	case errors.As(err, &cert):
		s.writeJSON(w, http.StatusOK, map[string]any{"confirm": Confirm{Fingerprint: cert.Fingerprint}})
	case err != nil:
		s.writeError(w, err)
	default:
		s.writeJSON(w, http.StatusOK, info)
	}
}

// installScript puts VirtoMir on a Debian, Ubuntu, Fedora or RHEL host from its signed
// repository and joins the cluster. The code comes in through stdin, not the process list.
const installScript = `set -eu
[ "$(id -u)" = 0 ] || { echo "VirtoMir is installed as root" >&2; exit 1; }
. /etc/os-release
# The members of a cluster reach each other, so this host listens for others from the start.
listen() {
	[ -e "$1" ] || fresh=$1
	[ -e "$1" ] || printf '# Flags for virtomird (see "virtomird -h"). Restart after changing: systemctl restart virtomird\nVIRTOMIRD_ARGS="-listen 0.0.0.0:8420"\n' > "$1"
	grep -q '^VIRTOMIRD_ARGS=.*-listen 127\.0\.0\.1:8420' "$1" || return 0
	echo "VirtoMir listens for other hosts now"
	sed -i '/^VIRTOMIRD_ARGS=/s/-listen 127\.0\.0\.1:8420/-listen 0.0.0.0:8420/' "$1"
	again=1
}
again=0 fresh=
if ! command -v virtomird >/dev/null 2>&1; then
	case " $ID ${ID_LIKE:-} " in
	*" debian "*|*" ubuntu "*)
		export DEBIAN_FRONTEND=noninteractive
		echo "Installing VirtoMir with apt"
		apt-get -q update >/dev/null
		apt-get -qy install curl ca-certificates >/dev/null
		install -d -m 0755 /etc/apt/keyrings
		curl -fsSL -o /etc/apt/keyrings/virtomir.asc https://onurbaydas.github.io/VirtoMir/virtomir.asc
		echo "deb [signed-by=/etc/apt/keyrings/virtomir.asc] REPO" > /etc/apt/sources.list.d/virtomir.list
		apt-get -q update >/dev/null
		listen /etc/default/virtomird
		apt-get -qy -o Dpkg::Options::=--force-confold install virtomir libvirt-daemon-system qemu-system qemu-utils >/dev/null
		;;
	*" fedora "*|*" rhel "*)
		echo "Installing VirtoMir with dnf"
		curl -fsSL -o /etc/yum.repos.d/virtomir.repo https://onurbaydas.github.io/VirtoMir/virtomir.repo
		listen /etc/sysconfig/virtomird
		dnf -qy install virtomir libvirt-daemon-kvm qemu-kvm qemu-img >/dev/null
		;;
	*)
		echo "VirtoMir installs itself on Debian, Ubuntu, Fedora and RHEL; this is $PRETTY_NAME" >&2
		exit 1
		;;
	esac
fi
# Releases up to 1.5.0 do not know the flag.
if [ -n "$fresh" ] && virtomird -h 2>&1 | grep -q root-login; then
	sed -i 's/0\.0\.0\.0:8420"/0.0.0.0:8420 -root-login=false"/' "$fresh"
	again=1
fi
for f in /etc/default/virtomird /etc/sysconfig/virtomird; do [ ! -f "$f" ] || listen "$f"; done
# The packages of 1.6.0 started libvirt before it was set up, and systemd gave up on it.
if [ "$(systemctl show -p Result --value libvirtd.service 2>/dev/null)" = start-limit-hit ]; then
	echo "Starting libvirt again"
	systemctl reset-failed libvirtd.service libvirtd.socket libvirtd-ro.socket libvirtd-admin.socket >/dev/null 2>&1 || true
	systemctl start libvirtd.service || true
fi
systemctl enable --now virtomird
[ "$again" = 0 ] || systemctl restart virtomird
VIRTOMIRD_ARGS=""
[ ! -f /etc/default/virtomird ] || . /etc/default/virtomird
[ ! -f /etc/sysconfig/virtomird ] || . /etc/sysconfig/virtomird
i=0
until curl -kfsS -o /dev/null https://127.0.0.1:8420/api/v1/version 2>/dev/null; do
	i=$((i+1))
	[ $i -lt 30 ] || { echo "virtomird does not start; see journalctl -u virtomird" >&2; exit 1; }
	sleep 1
done
if { command -v firewall-cmd && firewall-cmd --state && ! firewall-cmd --query-port=8420/tcp; } >/dev/null 2>&1 ||
	{ command -v ufw && ufw status | grep -q "Status: active" && ! ufw status | grep -q '^8420'; } >/dev/null 2>&1; then
	echo "The firewall of this host may keep the others out: let TCP port 8420 through if joining fails"
fi
echo "Joining the cluster"
virtomird $VIRTOMIRD_ARGS join >&2
systemctl restart virtomird
`

// installOnHost puts VirtoMir on a KVM host over SSH and has it join this cluster.
func (s *Server) installOnHost(w http.ResponseWriter, r *http.Request) {
	if s.noCluster(w) || s.onlyLocal(w) {
		return
	}
	var b newRemote
	if !s.decode(w, r, &b) {
		return
	}
	b.Kind = hypervisors.KVM
	ctx, cancel := context.WithTimeout(r.Context(), time.Minute)
	defer cancel()
	ask, err := s.prepareRemote(ctx, &b)
	if err != nil {
		s.importsError(w, err)
		return
	}
	if ask != nil {
		s.writeJSON(w, http.StatusOK, map[string]any{"confirm": ask})
		return
	}
	if user, _ := sshHost(b.Address); user != "root" {
		s.writeError(w, &virt.InvalidError{Message: "VirtoMir installs itself as root: use root@" + strings.TrimPrefix(b.Address, user+"@") + "."})
		return
	}
	here := r.Host
	job := s.jobs.Start("setup", "Install VirtoMir on "+strings.TrimPrefix(b.Address, "root@"), func(ctx context.Context, report func(string)) (string, error) {
		ctx, cancel := context.WithTimeout(ctx, 30*time.Minute)
		defer cancel()
		// Someone who opened the UI at localhost gave no address the other host could use: take
		// the one it sees this SSH connection come from.
		if h, _, err := net.SplitHostPort(here); err == nil && (h == "localhost" || net.ParseIP(h).IsLoopback()) {
			var seen strings.Builder
			if err := hypervisors.RunSSH(ctx, b.Address, "echo \"$SSH_CONNECTION\"", nil, &seen); err != nil {
				return "", err
			}
			if from, _, ok := strings.Cut(strings.TrimSpace(seen.String()), " "); ok && net.ParseIP(from) != nil {
				here = net.JoinHostPort(from, s.listenPort)
			}
		}
		code := cluster.Code{Address: "https://" + here, Fingerprint: s.fingerprint, Secret: s.cluster.Invite()}
		script := "export VIRTOMIR_JOIN_CODE='" + code.String() + "'\n" + strings.Replace(installScript, "REPO", baremetal.DefaultRepo, 1)
		return "", hypervisors.RunSSH(ctx, b.Address, "sh -s", strings.NewReader(script), lineReporter(report))
	})
	s.writeJSON(w, http.StatusAccepted, job)
}

// lineReporter reports each line written to it.
type lineReporter func(string)

func (l lineReporter) Write(p []byte) (int, error) {
	for line := range strings.Lines(string(p)) {
		if line = strings.TrimSpace(line); line != "" {
			l(line + "…")
		}
	}
	return len(p), nil
}

// ---- hosts ---------------------------------------------------------------------------------

// platformHost is an added host as the last look found it.
type platformHost struct {
	hypervisors.Info
	// Seen is when it last answered; Error why it does not now.
	Seen     time.Time               `json:"seen,omitzero"`
	Error    string                  `json:"error,omitempty"`
	Machines int                     `json:"machines"`
	Running  int                     `json:"running"`
	Nodes    []hypervisors.Node      `json:"nodes"`
	Stores   []hypervisors.Datastore `json:"stores"`
}

func (s *Server) listPlatformHosts(w http.ResponseWriter, _ *http.Request) {
	out := []platformHost{}
	for _, x := range s.hypervisors.Seen() {
		h := platformHost{Info: x.Info, Seen: x.At, Error: x.Error, Machines: len(x.Machines), Nodes: x.Nodes, Stores: x.Stores}
		for _, m := range x.Machines {
			if m.State == "running" {
				h.Running++
			}
		}
		if h.Nodes == nil {
			h.Nodes = []hypervisors.Node{}
		}
		if h.Stores == nil {
			h.Stores = []hypervisors.Datastore{}
		}
		out = append(out, h)
	}
	s.writeJSON(w, http.StatusOK, map[string]any{"hosts": out})
}

// platform is hypervisorOf for a driver with T; what says what the others lack.
func platform[T any](s *Server, w http.ResponseWriter, r *http.Request, what string) (T, bool) {
	var none T
	h, ok := s.hypervisorOf(w, r)
	if !ok {
		return none, false
	}
	t, ok := h.(T)
	if !ok {
		s.writeJSON(w, http.StatusUnprocessableEntity, map[string]string{"error": "this platform has no " + what})
		return none, false
	}
	return t, true
}

func (s *Server) platformInventory(w http.ResponseWriter, r *http.Request) {
	h, ok := platform[hypervisors.Inventorier](s, w, r, "inventory")
	if !ok {
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
	defer cancel()
	inv, err := h.Inventory(ctx)
	if err != nil {
		s.writeError(w, err)
		return
	}
	if inv.Nodes == nil {
		inv.Nodes = []hypervisors.Node{}
	}
	if inv.Stores == nil {
		inv.Stores = []hypervisors.Datastore{}
	}
	if inv.Networks == nil {
		inv.Networks = []hypervisors.Net{}
	}
	s.writeJSON(w, http.StatusOK, inv)
}

// platformHistory: ?range=1h … 720h, and ?node= for a node of the host.
func (s *Server) platformHistory(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.hypervisorOf(w, r); !ok {
		return
	}
	span := time.Hour
	if q := r.URL.Query().Get("range"); q != "" {
		d, err := time.ParseDuration(q)
		if err != nil || d < 10*time.Minute || d > 30*24*time.Hour {
			s.writeError(w, &virt.InvalidError{Message: "The range is between 10m and 720h."})
			return
		}
		span = d
	}
	out, err := s.hypervisors.History(r.PathValue("hv"), r.PathValue("id"), r.URL.Query().Get("node"), span)
	if err != nil {
		s.writeError(w, err)
		return
	}
	s.writeJSON(w, http.StatusOK, out)
}

// ---- machines --------------------------------------------------------------------------------

func (s *Server) platformMachineHistory(w http.ResponseWriter, r *http.Request) {
	s.platformHistory(w, r)
}

func machineKey(r *http.Request) string {
	return hypervisors.Key(r.PathValue("hv"), r.PathValue("id"))
}

// keyOfPath is the machine a path is about: a UUID of this host, or a key of another hypervisor.
func keyOfPath(path string) (key string, rest []string, ok bool) {
	parts := strings.Split(strings.TrimPrefix(path, "/api/v1/"), "/")
	switch {
	case len(parts) >= 2 && parts[0] == "domains" && parts[1] != "":
		return parts[1], parts[2:], true
	case len(parts) >= 4 && parts[0] == "hypervisors" && parts[2] == "machines" && parts[1] != "" && parts[3] != "":
		return hypervisors.Key(parts[1], parts[3]), parts[4:], true
	}
	return "", nil, false
}

func (s *Server) changePlatformMachine(w http.ResponseWriter, r *http.Request) {
	h, ok := platform[hypervisors.Changer](s, w, r, "hardware that can be changed from here")
	if !ok {
		return
	}
	var c hypervisors.Change
	if !s.decode(w, r, &c) {
		return
	}
	id := r.PathValue("id")
	ctx, cancel := context.WithTimeout(r.Context(), 2*time.Minute)
	defer cancel()
	if identity(r).Role < auth.Admin {
		if c.NIC != "" || c.AddDiskGiB != 0 || c.Size != "" { // a size is money
			s.writeJSON(w, http.StatusForbidden, map[string]string{"error": "new disks and other networks are for administrators"})
			return
		}
		hv, _ := s.hypervisorOf(w, r)
		d, err := hv.Machine(ctx, id)
		if err != nil {
			s.writeError(w, err)
			return
		}
		grow := project.Usage{VCPUs: max(0, c.VCPUs-d.VCPUs), MemoryMiB: max(0, c.MemoryMiB-d.MemoryMiB)}
		for _, x := range d.Disks {
			if x.Name == c.GrowDisk {
				grow.DiskGiB = max(0, c.GrowToGiB-int64(x.SizeBytes>>30))
			}
		}
		tag := s.hypervisors.Tag(machineKey(r))
		if tag.Owner == identity(r).Name && !s.checkQuota(w, r, 0, grow.VCPUs, uint64(grow.MemoryMiB), uint64(grow.DiskGiB)) {
			return
		}
		if s.projects != nil && tag.Project != "" {
			if p, ok := s.projects.Get(tag.Project); ok {
				if err := p.Limits.Exceeded(s.projectUsage(tag.Project), grow); err != nil {
					s.writeJSON(w, http.StatusConflict, map[string]string{"error": err.Error()})
					return
				}
			}
		}
	}
	if hv, ok := h.(hypervisors.Hypervisor); ok && hypervisors.IsSlow(hv) {
		s.slowChange(w, r, func(ctx context.Context) error { return h.Change(ctx, id, c) })
		return
	}
	if err := h.Change(ctx, id, c); err != nil {
		s.writeError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) setPlatformProject(w http.ResponseWriter, r *http.Request) {
	if s.projects == nil {
		s.writeJSON(w, http.StatusConflict, map[string]string{"error": "projects are not available on this host"})
		return
	}
	var b struct {
		Project string `json:"project"`
	}
	h, ok := s.hypervisorOf(w, r)
	if !ok || !s.decode(w, r, &b) {
		return
	}
	key, id := machineKey(r), identity(r)
	old := s.hypervisors.Tag(key).Project
	if id.Role < auth.Admin && !(s.memberAtLeast(old, id, "operator") && s.memberAtLeast(b.Project, id, "operator")) {
		s.writeJSON(w, http.StatusForbidden, map[string]string{"error": "you need to be an operator in both the source and the target project"})
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
	defer cancel()
	d, err := h.Machine(ctx, r.PathValue("id"))
	if err != nil {
		s.writeError(w, err)
		return
	}
	if b.Project != "" && b.Project != old {
		p, ok := s.projects.Get(b.Project)
		if !ok {
			s.writeJSON(w, http.StatusNotFound, map[string]string{"error": "no project " + b.Project})
			return
		}
		if err := p.Limits.Exceeded(s.projectUsage(b.Project), project.Usage{Machines: 1, VCPUs: d.VCPUs, MemoryMiB: d.MemoryMiB}); err != nil {
			s.writeJSON(w, http.StatusConflict, map[string]string{"error": err.Error()})
			return
		}
	}
	if err := s.hypervisors.SetTag(key, func(t *hypervisors.Tag) { t.Project = b.Project }); err != nil {
		s.writeError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) clonePlatformMachine(w http.ResponseWriter, r *http.Request) {
	h, ok := platform[hypervisors.Cloner](s, w, r, "clones")
	if !ok {
		return
	}
	var b struct {
		Name string `json:"name"`
	}
	if !s.decode(w, r, &b) {
		return
	}
	id, hv, who := r.PathValue("id"), r.PathValue("hv"), identity(r).Name
	s.writeJSON(w, http.StatusAccepted, s.jobs.Start("clone", "Clone as "+b.Name, func(ctx context.Context, report func(string)) (string, error) {
		made, err := h.Clone(ctx, id, b.Name, report)
		if err == nil {
			s.tagOwner(hypervisors.Key(hv, made), who)
		}
		return made, err
	}))
}

func (s *Server) tagOwner(key, who string) {
	if err := s.hypervisors.SetTag(key, func(t *hypervisors.Tag) { t.Owner = who }); err != nil {
		s.log.Warn("record owner", "machine", key, "err", err)
	}
}

func (s *Server) migratePlatformMachine(w http.ResponseWriter, r *http.Request) {
	h, ok := platform[hypervisors.Migrator](s, w, r, "other nodes to move to")
	if !ok {
		return
	}
	var b struct {
		Node string `json:"node"`
	}
	if !s.decode(w, r, &b) {
		return
	}
	id := r.PathValue("id")
	s.writeJSON(w, http.StatusAccepted, s.jobs.Start("migrate", "Move to "+b.Node, func(ctx context.Context, report func(string)) (string, error) {
		return b.Node, h.Migrate(ctx, id, b.Node, report)
	}))
}

// importPlatformMachine brings a copy of the machine to this host, with the sign-in that is
// already there. The machine over there stays as it is.
func (s *Server) importPlatformMachine(w http.ResponseWriter, r *http.Request) {
	to, ok := s.backend.(imports.Target)
	if !ok {
		s.writeJSON(w, http.StatusNotImplemented, map[string]string{"error": "importing machines is not available"})
		return
	}
	h, ok := s.hypervisorOf(w, r)
	if !ok {
		return
	}
	var b struct {
		Name    string `json:"name"`
		Pool    string `json:"pool"`
		OS      string `json:"os"`      // empty: what the platform says, else Linux
		Network string `json:"network"` // network:<name>, bridge:<name> or none; empty: the first there is
	}
	if !s.decode(w, r, &b) {
		return
	}
	d, err := h.Machine(r.Context(), r.PathValue("id"))
	if err != nil {
		s.writeError(w, err)
		return
	}
	from, connects := h.(hypervisors.Source)
	foreign, copies := h.(imports.Foreign)
	saver, saves := h.(hypervisors.Saver)
	req := imports.Request{Name: b.Name, Pool: b.Pool, OS: b.OS, Machine: d.ID}
	root := ""
	source, named := h.(hypervisors.MachineSource)
	switch {
	case named:
		if req.Connection, req.Machine, err = source.ImportMachine(r.Context(), d.ID); err != nil {
			s.writeError(w, err)
			return
		}
	case connects && !(saves && d.State == "running" && slices.Contains(d.Can, hypervisors.CanBackup)): // a running one through its own snapshot
		if req.Connection, err = from.ImportFrom(); err != nil {
			s.writeError(w, err)
			return
		}
	case copies:
		req.Connection = imports.Connection{Kind: map[bool]string{true: imports.KubeVirt, false: imports.Incus}[strings.HasPrefix(d.Hypervisor, hypervisors.KubeVirt)], Foreign: foreign}
	case saves: // through its own export, next to where the disks go
		if root, err = s.fileRoot(b.Pool); err != nil {
			s.writeError(w, err)
			return
		}
	default:
		s.writeError(w, &virt.InvalidError{Message: "Machines of this platform cannot be copied here."})
		return
	}
	check := req
	if check.OS == "" {
		check.OS = "linux"
	}
	if err := check.Check(); err != nil {
		s.importsError(w, err)
		return
	}
	s.writeJSON(w, http.StatusAccepted, s.jobs.Start("import", "Import "+b.Name, func(ctx context.Context, report func(string)) (string, error) {
		report("Waiting for the copies before it…")
		select {
		case s.importSlots <- struct{}{}:
			defer func() { <-s.importSlots }()
		case <-ctx.Done():
			return "", ctx.Err()
		}
		if root != "" {
			dir, err := os.MkdirTemp(root, bundlePrefix)
			if err != nil {
				return "", err
			}
			defer os.RemoveAll(dir)
			kind, err := saver.Save(ctx, d.ID, dir, report)
			if err != nil {
				return "", err
			}
			req.Connection, req.Machine = imports.Connection{Kind: kind, Address: dir}, ""
		}
		return s.importOne(ctx, r, to, req, d.Name, b.Network, report)
	}))
}

// importOne imports req.Machine, or the one called name, with every adapter on network.
func (s *Server) importOne(ctx context.Context, r *http.Request, to imports.Target, req imports.Request, name, network string, report func(string)) (string, error) {
	report("Reading the machine…")
	ms, err := imports.List(ctx, req.Connection)
	if err != nil {
		return "", err
	}
	i := slices.IndexFunc(ms, func(m imports.Machine) bool { return req.Machine != "" && strings.EqualFold(m.ID, req.Machine) })
	if i < 0 {
		i = slices.IndexFunc(ms, func(m imports.Machine) bool { return m.Name == name })
	}
	if i < 0 && len(ms) == 1 && req.Machine == "" {
		i = 0
	}
	if i < 0 {
		return "", fmt.Errorf("%w: the machine is not there any more", hypervisors.ErrNotFound)
	}
	m := ms[i]
	req.Machine = m.ID
	if req.OS == "" {
		if req.OS = m.OS; req.OS == "" {
			req.OS = "other"
		}
	}
	if network == "" {
		network = s.usualNetwork()
	}
	req.Networks = map[string]string{}
	for _, n := range m.NICs {
		req.Networks[n.Network] = network
	}
	uuid, err := imports.Import(ctx, to, req, report)
	if err == nil {
		s.recordOwner(r, uuid)
		s.live.Refresh()
	}
	return uuid, err
}

// usualNetwork is where a new machine goes when nobody says: the default network, else the
// first that is on.
func (s *Server) usualNetwork() string {
	nets, err := s.backend.ListNetworks()
	if err != nil {
		return "none"
	}
	out := "none"
	for _, n := range nets {
		if n.Active && (n.Name == "default" || out == "none") {
			out = "network:" + n.Name
		}
	}
	return out
}

func (s *Server) backupPlatformMachine(w http.ResponseWriter, r *http.Request) {
	if _, ok := platform[hypervisors.Saver](s, w, r, "backups from here"); !ok {
		return
	}
	if s.schedules == nil {
		s.writeJSON(w, http.StatusNotImplemented, map[string]string{"error": "backups are not available"})
		return
	}
	dir, key := virt.BackupDir(s.schedules.Settings().BackupDir), machineKey(r)
	s.writeJSON(w, http.StatusAccepted, s.jobs.Start("backup", "Backup", func(ctx context.Context, report func(string)) (string, error) {
		b, err := s.hypervisors.Backup(ctx, s.log, dir, key, false, report)
		return b.ID, err
	}))
}

// foreignBackups finds and restores backups of machines on other platforms.
type foreignBackups interface {
	ForeignBackup(ctx context.Context, dir virt.BackupDir, id string, force bool, report func(string)) (virt.Backup, string, bool, error)
}

// restoreForeign makes a machine of this host out of such a backup; ok is false for others.
func (s *Server) restoreForeign(ctx context.Context, r *http.Request, dir virt.BackupDir, id, name, pool string, force bool, report func(string)) (uuid string, ok bool, err error) {
	from, has := s.backend.(foreignBackups)
	to, can := s.backend.(imports.Target)
	if !has || !can {
		return "", false, nil
	}
	b, folder, ok, err := from.ForeignBackup(ctx, dir, id, force, report)
	if !ok || err != nil {
		return "", ok, err
	}
	uuid, err = s.importOne(ctx, r, to, imports.Request{Connection: imports.Connection{Kind: b.Foreign.Format, Address: folder}, Name: name, Pool: pool}, b.Domain, "", report)
	return uuid, true, err
}

// ---- screens ---------------------------------------------------------------------------------

func (s *Server) platformLink(w http.ResponseWriter, r *http.Request) {
	h, ok := platform[hypervisors.Linker](s, w, r, "console of its own")
	if !ok {
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
	defer cancel()
	link, err := h.ConsoleLink(ctx, r.PathValue("id"))
	if err != nil {
		s.writeError(w, err)
		return
	}
	s.writeJSON(w, http.StatusOK, map[string]string{"url": link})
}

// platformScreen bridges a WebSocket (noVNC, subprotocol "binary") to the machine's screen. The
// VNC password stays here.
func (s *Server) platformScreen(w http.ResponseWriter, r *http.Request) {
	h, ok := platform[hypervisors.Grapher](s, w, r, "screen to show here")
	if !ok {
		return
	}
	ctx, cancel := context.WithCancel(r.Context())
	defer cancel()
	screen, err := h.Screen(ctx, r.PathValue("id"))
	if err != nil {
		s.writeError(w, err)
		return
	}
	defer screen.Conn.Close()
	ws, err := websocket.Accept(w, r, &websocket.AcceptOptions{Subprotocols: []string{"binary"}})
	if err != nil {
		return // Accept has answered
	}
	ws.SetReadLimit(consoleReadLimit)
	id := identity(r)
	s.record(activity.Entry{User: id.Name, Token: id.Token, Remote: r.RemoteAddr, Method: "GET", Path: r.URL.Path, Status: http.StatusSwitchingProtocols})
	go s.watchSession(ctx, cancel, r)
	conn := websocket.NetConn(ctx, ws, websocket.MessageBinary)
	defer conn.Close()
	if err := hypervisors.JoinScreen(screen, conn); err != nil {
		msg := err.Error()
		_ = ws.Close(websocket.StatusTryAgainLater, msg[:min(len(msg), 120)])
		return
	}
	pipeBoth(ctx, screen.Conn, conn)
}

func pipeBoth(ctx context.Context, a, b net.Conn) {
	errc := make(chan error, 2)
	go func() { _, err := io.Copy(a, b); errc <- err }()
	go func() { _, err := io.Copy(b, a); errc <- err }()
	select {
	case <-errc:
	case <-ctx.Done():
	}
}

// ---- lists, reports and alerts -----------------------------------------------------------------

// visibleMachines are the ones the caller may see.
func (s *Server) visibleMachines(id auth.Identity, ms []hypervisors.Machine) []hypervisors.Machine {
	if seesAll(id) {
		return ms
	}
	view, out := s.view(id), []hypervisors.Machine{}
	for _, m := range ms {
		d, ok := view(virt.Domain{UUID: hypervisors.Key(m.Hypervisor, m.ID), Name: m.Name, State: "running", VCPUs: 1, Project: m.Project})
		if !ok {
			continue
		}
		if d.VCPUs == 0 { // its name and state only
			m = hypervisors.Machine{Hypervisor: m.Hypervisor, ID: m.ID, Name: m.Name, Type: m.Type, State: m.State, Addresses: []string{}}
		}
		out = append(out, m)
	}
	return out
}

// platformAccess adds what the caller may do with machines of other hypervisors.
func (s *Server) platformAccess(id auth.Identity, out *MyAccess) {
	for _, m := range s.hypervisors.Tagged() {
		key := hypervisors.Key(m.Hypervisor, m.ID)
		rel := perm.On(out.Rules, perm.Object{Kind: perm.Machine, ID: key}, m.Project)
		if id.Scope == nil && m.Project != "" {
			rel = append(rel, roleRelations(s.effectiveRole(id, "/api/v1/hypervisors/"+m.Hypervisor+"/machines/"+m.ID))...)
		}
		if len(rel) > 0 {
			slices.Sort(rel)
			out.Machines[key] = slices.Compact(rel)
		}
	}
}

// platformFacts are the added hosts for the reports, one per node when the platform tells.
func (s *Server) platformFacts() []reports.HostFacts {
	var out []reports.HostFacts
	for _, x := range s.hypervisors.Seen() {
		if x.At.IsZero() {
			continue
		}
		f := reports.HostFacts{Name: x.Info.Name, Machines: []reports.Machine{}, Pools: []reports.Pool{}}
		for _, n := range x.Nodes {
			f.CPUs += n.CPUs
			f.MemoryKiB += uint64(max(0, n.MemoryMiB)) << 10
		}
		for _, m := range x.Machines {
			tag := s.hypervisors.Tag(hypervisors.Key(m.Hypervisor, m.ID))
			f.Machines = append(f.Machines, reports.Machine{UUID: hypervisors.UUID(hypervisors.Key(m.Hypervisor, m.ID)), Name: m.Name, State: m.State, Owner: tag.Owner,
				VCPUs: m.VCPUs, MemoryMiB: uint64(max(0, m.MemoryMiB)), Addresses: m.Addresses, Autostart: m.Autostart, Template: m.Template})
		}
		for _, d := range x.Stores {
			f.Pools = append(f.Pools, reports.Pool{Name: d.Name, Type: d.Type, Active: true, CapacityBytes: d.TotalBytes, AllocationBytes: d.UsedBytes, AvailableBytes: d.TotalBytes - min(d.TotalBytes, d.UsedBytes)})
		}
		out = append(out, f)
	}
	return out
}

// PlatformsForAlerts adds the hosts of other platforms to what the alert rules look at.
func PlatformsForAlerts(m *hypervisors.Manager, o *alerts.Observation) {
	for _, x := range m.Seen() {
		if x.Error != "" {
			if o.HostsDown == nil {
				o.HostsDown = map[string]string{}
			}
			o.HostsDown[x.Info.Name] = x.Error
			continue // what it had before says nothing about now
		}
		for _, n := range x.Nodes {
			if n.Usage != nil && n.MemoryMiB > 0 {
				name := x.Info.Name
				if len(x.Nodes) > 1 || n.Name != "" && n.Name != name {
					name += "/" + n.Name
				}
				o.Hosts = append(o.Hosts, alerts.Host{Name: name, CPU: n.Usage.CPUPercent, Mem: float64(n.Usage.MemoryUsedMiB) / float64(n.MemoryMiB) * 100})
			}
		}
		for _, v := range x.Machines {
			if v.Template {
				continue
			}
			a := alerts.Machine{UUID: hypervisors.Key(v.Hypervisor, v.ID), Name: v.Name + " (" + x.Info.Name + ")", State: v.State, Autostart: v.Autostart}
			switch v.State {
			case "failed":
				a.State = "crashed"
			case "starting", "unknown":
				a.Autostart = false
			}
			if v.Usage != nil {
				a.CPU = v.Usage.CPUPercent
			}
			o.Machines = append(o.Machines, a)
		}
		for _, d := range x.Stores {
			if d.TotalBytes == 0 {
				continue
			}
			free := d.TotalBytes - min(d.TotalBytes, d.UsedBytes)
			o.OtherPools = append(o.OtherPools, alerts.Pool{Name: x.Info.Name + "/" + strings.Trim(d.Node+"/"+d.Name, "/"), Active: true, FreePct: float64(free) / float64(d.TotalBytes) * 100, FreeBytes: free, TotalBytes: d.TotalBytes})
		}
	}
}
