package api

import (
	"encoding/json"
	"errors"
	"io/fs"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/onurbaydas/virtomir/internal/atomicfile"
	"github.com/onurbaydas/virtomir/internal/virt"
)

// First-run setup (ADR-0045): right after installing, an admin is walked through what a
// host needs before the first machine — hardware virtualization, a storage pool, a
// network, a backup location and an image to start from. The page reads this host's state
// and fixes it with the usual API calls; finishing it (or skipping) is remembered in
// <state-dir>/setup.json. A host that already has machines counts as set up.
func (s *Server) setupRoutes(mux *routeMux) {
	mux.HandleFunc("GET /api/v1/setup", s.getSetup)
	mux.HandleFunc("POST /api/v1/setup/done", s.setupDone)
}

// SetupCheck is one thing the host needs, or should have.
type SetupCheck struct {
	ID     string `json:"id"`
	OK     bool   `json:"ok"`
	Needed bool   `json:"needed"` // without it, machines cannot work (otherwise: recommended)
	Title  string `json:"title"`
	Detail string `json:"detail"`
}

func (s *Server) setupFile() string { return filepath.Join(s.stateDir, "setup.json") }

func (s *Server) setupIsDone() bool {
	if s.stateDir == "" {
		return true
	}
	if _, err := os.Stat(s.setupFile()); err == nil {
		return true
	}
	if doms, err := s.backend.ListDomains(); err == nil && len(doms) > 0 {
		s.markSetupDone() // an existing host, upgraded: nothing to walk through
		return true
	}
	return false
}

func (s *Server) markSetupDone() {
	b, _ := json.Marshal(map[string]any{"done": true, "at": time.Now().UTC()})
	err := os.MkdirAll(s.stateDir, 0o755)
	if err == nil {
		err = atomicfile.Write(s.setupFile(), b, 0o644)
	}
	if err != nil && s.log != nil {
		s.log.Warn("save setup state", "file", s.setupFile(), "err", err)
	}
}

func (s *Server) setupDone(w http.ResponseWriter, _ *http.Request) {
	if s.stateDir == "" {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	s.markSetupDone()
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) getSetup(w http.ResponseWriter, _ *http.Request) {
	out := struct {
		Done      bool         `json:"done"`
		Arch      string       `json:"arch"`
		BackupDir string       `json:"backupDir,omitempty"`
		Checks    []SetupCheck `json:"checks"`
	}{Done: s.setupIsDone(), Checks: []SetupCheck{}}

	add := func(c SetupCheck) { out.Checks = append(out.Checks, c) }
	h, err := s.backend.HostInfo()
	managerOnly := err != nil && !virt.Installed()
	if managerOnly {
		add(SetupCheck{ID: "libvirt", OK: true, Title: "libvirt", Detail: "Not installed: this host manages other servers and runs no machines itself. Install libvirt and QEMU/KVM to change that."})
	} else if err != nil {
		add(SetupCheck{ID: "libvirt", Needed: true, Title: "libvirt", Detail: "VirtoMir cannot reach libvirt: " + err.Error() + ". Is libvirtd (or virtqemud) running?"})
	} else {
		add(SetupCheck{ID: "libvirt", OK: true, Needed: true, Title: "libvirt", Detail: "libvirt " + h.LibvirtVersion + ", " + h.Hypervisor + " " + h.HypervisorVersion + " on " + h.Hostname})
		out.Arch = h.CPUModel
	}

	cpu, _ := os.ReadFile("/proc/cpuinfo")
	flags := string(cpu)
	_, kvmErr := os.Stat("/dev/kvm")
	switch {
	case managerOnly:
	case kvmErr == nil:
		add(SetupCheck{ID: "kvm", OK: true, Needed: true, Title: "Hardware virtualization", Detail: "/dev/kvm is there: machines run at full speed."})
	case strings.Contains(flags, " vmx") || strings.Contains(flags, " svm"):
		// Not blocking: machines still run, emulated (slowly), and the detail says how to fix it.
		add(SetupCheck{ID: "kvm", Title: "Hardware virtualization", Detail: "The CPU supports it, but /dev/kvm is missing: load the module (modprobe kvm_intel or kvm_amd)."})
	default:
		add(SetupCheck{ID: "kvm", Title: "Hardware virtualization", Detail: "No /dev/kvm: turn on VT-x / AMD-V in the BIOS (on a virtual host: nested virtualization). Without it machines are emulated and very slow."})
	}

	if pools, err := s.backend.ListPools(); err == nil {
		c := SetupCheck{ID: "pool", Needed: true, Title: "Storage for disks and images", Detail: "No active directory or NFS pool yet: create one for disks and ISOs."}
		for _, p := range pools {
			if p.Active && (p.Type == "dir" || p.Type == "netfs" || p.Type == "fs") {
				c.OK, c.Detail = true, "Pool "+p.Name+" ("+p.Path+")."
				break
			}
			if !p.Active && p.Type == "dir" && !strings.HasPrefix(c.Detail, "Pool") {
				c.Detail = "Pool " + p.Name + " (" + p.Path + ") exists but is stopped: start it."
			}
		}
		add(c)
	}
	if nets, err := s.backend.ListNetworks(); err == nil {
		c := SetupCheck{ID: "network", Needed: true, Title: "A network for machines", Detail: "No active network: create a NAT network (machines reach the internet through the host) or a bridge to your LAN."}
		for _, n := range nets {
			if n.Active && n.Mode != "isolated" {
				c.OK, c.Detail = true, "Network "+n.Name+" ("+n.Mode+")."
				break
			}
			// Debian and Ubuntu ship libvirt's "default" NAT network defined but stopped.
			if !n.Active && n.Mode != "isolated" && !strings.HasPrefix(c.Detail, "Network") {
				c.Detail = "Network " + n.Name + " (" + n.Mode + ") exists but is stopped: start it."
			}
		}
		add(c)
	}
	if s.schedules != nil {
		dir := s.schedules.Settings().BackupDir
		out.BackupDir = dir
		advice := ""
		if virt.OnSystemDisk(virt.BackupDir(dir)) {
			advice = " This is the system disk: backups there do not survive that disk failing. Another disk or an NFS mount is safer."
		}
		c := SetupCheck{ID: "backups", Title: "Backup location", Detail: "Backups go to " + dir + "." + advice}
		// Only looks: the folder is created by the first backup, never by opening this page.
		if fi, err := os.Stat(dir); err == nil && fi.IsDir() {
			c.OK = true
		} else if errors.Is(err, fs.ErrNotExist) {
			c.OK = true
			c.Detail = "Backups go to " + dir + " (created with the first backup)." + advice
		} else if err == nil {
			c.Detail = dir + " is not a folder: choose another backup location."
		} else {
			c.Detail = "Backups would go to " + dir + ", which cannot be used: " + err.Error()
		}
		add(c)
	}
	if os.Geteuid() != 0 {
		add(SetupCheck{ID: "root", Title: "Running as root", Detail: "virtomird runs as an ordinary user: backups of disks it cannot read and host network changes are not available."})
	}
	if _, err := exec.LookPath("restic"); err == nil {
		add(SetupCheck{ID: "offsite", OK: true, Title: "Off-site copies", Detail: "restic is installed; set up a repository on the Backups page."})
	} else {
		add(SetupCheck{ID: "offsite", Title: "Off-site copies", Detail: "Optional: install restic to copy backups to S3, B2, SFTP or another disk."})
	}
	s.writeJSON(w, http.StatusOK, out)
}
