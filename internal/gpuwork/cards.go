// Package gpuwork lets the GPUs a host keeps for itself do work in containers: a server for
// language models (models.go) and a queue of jobs that wait for a free card (queue.go).
// Nothing is installed on the host: a container is given the card's device nodes and the
// libraries of the driver that is already there.
package gpuwork

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"

	"github.com/onurbaydas/virtomir/internal/engines"
	"github.com/onurbaydas/virtomir/internal/hostinfo"
)

var (
	// ErrInvalid: entered wrongly (422).
	ErrInvalid = errors.New("invalid")
	// ErrNotFound: no such job or model.
	ErrNotFound = errors.New("not found")
	// ErrBusy: refused as things are (409).
	ErrBusy = errors.New("refused")
)

type problem struct {
	kind error
	msg  string
}

func (p problem) Error() string        { return p.msg }
func (p problem) Is(target error) bool { return target == p.kind }

func invalidf(format string, a ...any) error { return problem{ErrInvalid, fmt.Sprintf(format, a...)} }
func busyf(format string, a ...any) error    { return problem{ErrBusy, fmt.Sprintf(format, a...)} }

// Card is a GPU of this host, and what it does now.
type Card struct {
	Address     string  `json:"address"`
	Name        string  `json:"name"`
	Vendor      string  `json:"vendor"`
	MemTotalMiB float64 `json:"memTotalMiB"`
	MemUsedMiB  float64 `json:"memUsedMiB"`
	// Usable: containers can have it. Why says what is in the way.
	Usable bool   `json:"usable"`
	Why    string `json:"why,omitempty"`
	// Machine, Job and Models are who has it.
	Machine string `json:"machine,omitempty"`
	Job     string `json:"job,omitempty"`
	Models  bool   `json:"models,omitempty"`
}

// cardsOf tells what containers can do with the GPUs of this host.
func cardsOf(gpus []hostinfo.GPU) []Card {
	out := []Card{}
	for _, g := range gpus {
		if g.Vendor != "NVIDIA" && g.Vendor != "AMD" && g.Vendor != "Intel" {
			continue // what a server draws its console with
		}
		c := Card{Address: g.Address, Name: g.Name, Vendor: g.Vendor}
		if c.Name == "" {
			c.Name = g.Vendor + " " + strings.TrimPrefix(g.DeviceID, "0x")
		}
		if g.MemTotalMiB != nil {
			c.MemTotalMiB = *g.MemTotalMiB
		}
		if g.MemUsedMiB != nil {
			c.MemUsedMiB = *g.MemUsedMiB
		}
		switch {
		case len(g.UsedBy) > 0:
			c.Machine = g.UsedBy[0]
			c.Why = "a machine has it"
		case g.Driver == "vfio-pci":
			c.Why = "it is set aside for machines"
		case g.Vendor == "Intel":
			c.Why = "graphics of Intel processors are not used for this"
		case g.Vendor == "NVIDIA" && g.Driver != "nvidia":
			c.Why = "it needs the driver of NVIDIA on this host"
		case g.Vendor == "NVIDIA" && g.Telemetry == "":
			c.Why = "the driver does not answer (nvidia-smi)"
		case g.Vendor == "AMD" && g.Driver != "amdgpu":
			c.Why = "it needs the amdgpu driver on this host"
		case g.MIG == "enabled":
			c.Why = "it is split into parts (MIG)"
		default:
			c.Usable = true
		}
		out = append(out, c)
	}
	return out
}

// Access is what a container needs to reach cards.
type Access struct {
	Devices []string
	Mounts  []engines.Mount
	Env     []string
}

// Host finds device nodes and libraries; Root is "/" except in tests.
type Host struct {
	Root string
	Run  engines.Runner
}

func (h Host) path(p string) string { return filepath.Join(h.Root, p) }

func (h Host) exists(p string) bool { _, err := os.Stat(h.path(p)); return err == nil }

var minorRE = regexp.MustCompile(`(?m)^Device Minor:\s*(\d+)`)

// nvidiaLibs are what programs for CUDA load from the driver; the rest is in their image.
var nvidiaLibs = []string{"libcuda.so.1", "libnvidia-ml.so.1", "libnvidia-ptxjitcompiler.so.1", "libnvidia-nvvm.so.4", "libnvidia-gpucomp.so."}

// Access is what a container needs for cards, which must be usable.
func (h Host) Access(ctx context.Context, cards []Card) (Access, error) {
	var a Access
	var nvidia, amd bool
	for _, c := range cards {
		switch c.Vendor {
		case "NVIDIA":
			raw, err := os.ReadFile(h.path("proc/driver/nvidia/gpus/" + strings.ToLower(c.Address) + "/information"))
			if err != nil {
				return a, fmt.Errorf("ask the NVIDIA driver about %s: %w", c.Address, err)
			}
			m := minorRE.FindSubmatch(raw)
			if m == nil {
				return a, fmt.Errorf("the NVIDIA driver does not say which device node %s has", c.Address)
			}
			a.Devices = append(a.Devices, "/dev/nvidia"+string(m[1]))
			nvidia = true
		case "AMD":
			nodes, _ := filepath.Glob(h.path("sys/bus/pci/devices/" + c.Address + "/drm/renderD*"))
			if len(nodes) == 0 {
				return a, fmt.Errorf("the amdgpu driver made no device node for %s", c.Address)
			}
			a.Devices = append(a.Devices, "/dev/dri/"+filepath.Base(nodes[0]))
			amd = true
		default:
			return a, invalidf("%s cannot be used by containers", c.Name)
		}
	}
	if amd {
		if !h.exists("dev/kfd") {
			return a, busyf("this host has no /dev/kfd: its amdgpu driver is built without computing")
		}
		a.Devices = append(a.Devices, "/dev/kfd")
	}
	if nvidia {
		if !h.exists("dev/nvidia-uvm") { // made when the first program computes
			if _, err := h.Run.Run(ctx, "nvidia-modprobe", "-u", "-c=0"); err != nil {
				return a, fmt.Errorf("load the part of the NVIDIA driver that computes: %w", err)
			}
		}
		for _, d := range []string{"/dev/nvidiactl", "/dev/nvidia-uvm", "/dev/nvidia-uvm-tools"} {
			if h.exists(d) {
				a.Devices = append(a.Devices, d)
			}
		}
		out, err := h.Run.Run(ctx, "ldconfig", "-p")
		if err != nil {
			return a, fmt.Errorf("look for the libraries of the NVIDIA driver: %w", err)
		}
		libs := libraries(out)
		if _, ok := libs["libcuda.so.1"]; !ok {
			return a, busyf("the NVIDIA driver of this host has no CUDA library (libcuda.so.1); distributions ship it as an own package")
		}
		for name, file := range libs {
			real, err := filepath.EvalSymlinks(h.path(file))
			if err != nil {
				return a, err
			}
			// Images of Debian and its kind look in the first folder, those of Fedora and its
			// kind in the second.
			for _, dir := range []string{"/usr/lib/" + triplet(), "/usr/lib64"} {
				a.Mounts = append(a.Mounts, engines.Mount{Type: "bind", Source: real, Target: dir + "/" + name, ReadOnly: true})
			}
		}
		if smi := "/usr/bin/nvidia-smi"; h.exists(smi) {
			a.Mounts = append(a.Mounts, engines.Mount{Type: "bind", Source: smi, Target: smi, ReadOnly: true})
		}
		slices.SortFunc(a.Mounts, func(x, y engines.Mount) int { return strings.Compare(x.Target, y.Target) })
	}
	slices.Sort(a.Devices)
	return a, nil
}

func triplet() string {
	if runtime.GOARCH == "arm64" {
		return "aarch64-linux-gnu"
	}
	return "x86_64-linux-gnu"
}

// libraries reads the 64-bit ones of nvidiaLibs out of "ldconfig -p".
func libraries(out []byte) map[string]string {
	found := map[string]string{}
	sc := bufio.NewScanner(bytes.NewReader(out))
	for sc.Scan() {
		name, rest, ok := strings.Cut(strings.TrimSpace(sc.Text()), " ")
		kind, file, ok2 := strings.Cut(rest, " => ")
		if !ok || !ok2 || !strings.Contains(kind, "64") || found[name] != "" {
			continue
		}
		for _, want := range nvidiaLibs {
			if name == want || strings.HasSuffix(want, ".") && strings.HasPrefix(name, want) {
				found[name] = file
			}
		}
	}
	return found
}

// missing says whether err is about something that is not there.
func missing(err error) bool {
	return errors.Is(err, engines.ErrNotFound) || errors.Is(err, fs.ErrNotExist)
}
