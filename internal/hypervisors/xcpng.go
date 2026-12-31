package hypervisors

// XCP-ng, XenServer and Citrix Hypervisor through XAPI: every host of the pool behind its
// master. A machine's ID is its UUID.

import (
	"bufio"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/onurbaydas/virtomir/internal/engines"
	"github.com/onurbaydas/virtomir/internal/imports"
)

type xcpng struct {
	r    Remote
	sess kept[*imports.XAPI]
}

func newXCPng(r Remote) *xcpng {
	x := &xcpng{r: r}
	x.sess = kept[*imports.XAPI]{life: 12 * time.Hour, close: (*imports.XAPI).Close, open: func(ctx context.Context) (*imports.XAPI, error) {
		c, _ := x.ImportFrom()
		return imports.DialXAPI(ctx, c)
	}}
	return x
}

func (x *xcpng) close() { x.sess.drop() }

func (x *xcpng) ImportFrom() (imports.Connection, error) {
	return imports.Connection{Kind: imports.Xen, Address: x.r.Address, Username: x.r.Username, Password: x.r.Password, Fingerprint: x.r.Fingerprint}, nil
}

func (x *xcpng) call(ctx context.Context, method string, into any, params ...any) error {
	s, err := x.sess.get(ctx)
	if err != nil {
		return err
	}
	err = s.Call(ctx, method, into, params...)
	if err != nil && strings.Contains(err.Error(), "SESSION_INVALID") {
		x.sess.drop()
		if s, err = x.sess.get(ctx); err != nil {
			return err
		}
		err = s.Call(ctx, method, into, params...)
	}
	if err != nil && (strings.Contains(err.Error(), "UUID_INVALID") || strings.Contains(err.Error(), "HANDLE_INVALID")) {
		return fmt.Errorf("%w: %w", ErrNotFound, err)
	}
	return classed(err)
}

// task runs an Async call and waits for it; it returns the reference the call gives.
func (x *xcpng) task(ctx context.Context, method string, report func(string), params ...any) (string, error) {
	var ref string
	if err := x.call(ctx, "Async."+method, &ref, params...); err != nil {
		return "", err
	}
	defer after(ctx, func(ctx context.Context) { _ = x.call(ctx, "task.destroy", nil, ref) })
	return x.wait(ctx, ref, report)
}

// transfer runs an HTTP upload or download under a task of its own and waits for the task: XAPI
// says 200 before it moves the first byte, so only the task knows whether all of them arrived.
func (x *xcpng) transfer(ctx context.Context, do func(task string) error) error {
	var ref string
	if err := x.call(ctx, "task.create", &ref, "VirtoMir", "copies a disk"); err != nil {
		return err
	}
	defer after(ctx, func(ctx context.Context) { _ = x.call(ctx, "task.destroy", nil, ref) })
	err := do(ref)
	if err != nil {
		// The task may know why. One that never began stays pending: do not wait for it.
		var t struct {
			Status string   `json:"status"`
			Error  []string `json:"error_info"`
		}
		if x.call(ctx, "task.get_record", &t, ref) == nil && t.Status == "failure" {
			return refusedf("%s", xapiSays(t.Error))
		}
		after(ctx, func(ctx context.Context) { _ = x.call(ctx, "task.cancel", nil, ref) })
		return err
	}
	_, err = x.wait(ctx, ref, nil)
	return err
}

// wait waits for the end of a task and gives its result.
func (x *xcpng) wait(ctx context.Context, ref string, report func(string)) (string, error) {
	result := ""
	err := poll(ctx, pollEvery, func() (bool, error) {
		var t struct {
			Status   string   `json:"status"`
			Progress num      `json:"progress"`
			Result   string   `json:"result"`
			Error    []string `json:"error_info"`
		}
		if err := x.call(ctx, "task.get_record", &t, ref); err != nil {
			return false, err
		}
		switch t.Status {
		case "success":
			result = strings.TrimSuffix(strings.TrimPrefix(t.Result, "<value>"), "</value>")
			return true, nil
		case "failure", "cancelled":
			return true, refusedf("%s", xapiSays(t.Error))
		}
		if report != nil && t.Progress > 0 {
			report(fmt.Sprintf("%d %%", int(t.Progress*100)))
		}
		return false, nil
	})
	if ctx.Err() != nil {
		after(ctx, func(ctx context.Context) { _ = x.call(ctx, "task.cancel", nil, ref) })
	}
	return result, err
}

func xapiSays(e []string) string {
	if len(e) == 0 {
		return "XAPI refused without a reason"
	}
	switch e[0] {
	case "VM_MISSING_PV_DRIVERS", "VM_LACKS_FEATURE", "VM_LACKS_FEATURE_SHUTDOWN":
		return "the guest tools do not run in the machine, so it cannot be asked; force it off instead"
	case "HOST_NOT_ENOUGH_FREE_MEMORY":
		return "the host has not enough free memory"
	case "SR_FULL", "SR_BACKEND_FAILURE_44":
		return "the storage is full"
	case "VM_BAD_POWER_STATE": // the machine, what it would have to be, what it is
		if state := strings.ToLower(e[len(e)-1]); len(e) == 4 && state != "" {
			if state == "halted" {
				state = "switched off"
			}
			return "the machine is " + state
		}
	case "OTHER_OPERATION_IN_PROGRESS", "OPERATION_NOT_ALLOWED":
		return "the host is busy with this machine or does not allow that now; try again in a moment"
	}
	return strings.Join(e, " ")
}

type (
	xcpVM struct {
		UUID      string            `json:"uuid"`
		Name      string            `json:"name_label"`
		Power     string            `json:"power_state"`
		Template  bool              `json:"is_a_template"`
		Default   bool              `json:"is_default_template"`
		Snapshot  bool              `json:"is_a_snapshot"`
		SnapOf    string            `json:"snapshot_of"`
		SnapTime  string            `json:"snapshot_time"`
		Snapshots []string          `json:"snapshots"`
		Control   bool              `json:"is_control_domain"`
		Memory    num               `json:"memory_static_max"`
		VCPUs     num               `json:"VCPUs_max"`
		Host      string            `json:"resident_on"`
		Guest     string            `json:"guest_metrics"`
		Other     map[string]string `json:"other_config"`
		VBDs      []string          `json:"VBDs"`
		VIFs      []string          `json:"VIFs"`
		Consoles  []string          `json:"consoles"`
	}
	xcpHost struct {
		UUID     string            `json:"uuid"`
		Name     string            `json:"name_label"`
		Address  string            `json:"address"`
		Enabled  bool              `json:"enabled"`
		CPU      map[string]string `json:"cpu_info"`
		Metrics  string            `json:"metrics"`
		Software map[string]string `json:"software_version"`
	}
	xcpVBD struct {
		VM     string `json:"VM"`
		VDI    string `json:"VDI"`
		Type   string `json:"type"`
		Device string `json:"userdevice"`
		Mode   string `json:"mode"`
		Empty  bool   `json:"empty"`
	}
	xcpVDI struct {
		Name string `json:"name_label"`
		Size num    `json:"virtual_size"`
		SR   string `json:"SR"`
		Snap bool   `json:"is_a_snapshot"`
	}
	xcpVIF struct {
		VM      string `json:"VM"`
		Network string `json:"network"`
		MAC     string `json:"MAC"`
		Device  string `json:"device"`
	}
	xcpSR struct {
		Name    string   `json:"name_label"`
		Type    string   `json:"type"`
		Content string   `json:"content_type"`
		Shared  bool     `json:"shared"`
		Size    num      `json:"physical_size"`
		Used    num      `json:"physical_utilisation"`
		VDIs    []string `json:"VDIs"`
	}
	xcpNamed struct {
		Name   string `json:"name_label"`
		Bridge string `json:"bridge"`
	}
)

func xcpAll[T any](ctx context.Context, x *xcpng, class string) (map[string]T, error) {
	var all map[string]T
	err := x.call(ctx, class+".get_all_records", &all)
	return all, err
}

func (x *xcpng) Info(ctx context.Context) Info {
	in := platformInfo(x.r)
	hosts, err := xcpAll[xcpHost](ctx, x, "host")
	if err != nil {
		in.Message = err.Error()
		return in
	}
	in.State = "running"
	for _, h := range hosts {
		in.Version, in.Product = h.Software["product_version"], h.Software["product_brand"]
	}
	return in
}

func (x *xcpng) machine(ref string, v xcpVM, hosts map[string]xcpHost, use map[string]*Usage) Machine {
	m := Machine{Hypervisor: x.r.ID(), ID: v.UUID, Name: v.Name, Type: "vm", State: "stopped", VCPUs: int(v.VCPUs), MemoryMiB: int64(v.Memory) >> 20,
		Addresses: []string{}, Node: hosts[v.Host].Name, Autostart: v.Other["auto_poweron"] == "true", Template: v.Template}
	switch v.Power {
	case "Running":
		m.State, m.Usage = "running", use[v.UUID]
	case "Paused", "Suspended":
		m.State = "paused"
	}
	return m
}

func (x *xcpng) Machines(ctx context.Context) ([]Machine, error) {
	vms, err := xcpAll[xcpVM](ctx, x, "VM")
	if err != nil {
		return nil, err
	}
	hosts, err := xcpAll[xcpHost](ctx, x, "host")
	if err != nil {
		return nil, err
	}
	guests, err := xcpAll[struct {
		Networks map[string]string `json:"networks"`
	}](ctx, x, "VM_guest_metrics")
	if err != nil {
		return nil, err
	}
	use, _ := x.usage(ctx)
	out := []Machine{}
	for ref, v := range vms {
		if v.Control || v.Snapshot || v.Template && v.Default {
			continue // the templates it ships are no machines
		}
		m := x.machine(ref, v, hosts, use)
		for _, k := range sortedKeys(guests[v.Guest].Networks) {
			if a := guests[v.Guest].Networks[k]; a != "" && !strings.HasPrefix(a, "fe80:") && !slices.Contains(m.Addresses, a) {
				m.Addresses = append(m.Addresses, a)
			}
		}
		out = append(out, m)
	}
	return out, nil
}

// usage reads the last minute of the master's measurements: machines by UUID, and the host.
func (x *xcpng) usage(ctx context.Context) (vms map[string]*Usage, hosts map[string]*Usage) {
	vms, hosts = map[string]*Usage{}, map[string]*Usage{}
	s, err := x.sess.get(ctx)
	if err != nil {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, 6*time.Second)
	defer cancel()
	req, err := s.Request(ctx, http.MethodGet, "/rrd_updates", url.Values{"start": {strconv.FormatInt(time.Now().Unix()-60, 10)}, "cf": {"AVERAGE"}, "host": {"true"}, "json": {"true"}}, nil)
	if err != nil {
		return
	}
	res, err := s.Do(req)
	if err != nil {
		return
	}
	defer res.Body.Close()
	var got struct {
		Meta struct {
			Legend []string `json:"legend"`
		} `json:"meta"`
		Data []struct {
			Values []num0 `json:"values"`
		} `json:"data"`
	}
	if json.NewDecoder(io.LimitReader(res.Body, 64<<20)).Decode(&got) != nil || len(got.Data) == 0 {
		return
	}
	xcpUsage(got.Meta.Legend, got.Data[0].Values, vms, hosts)
	return vms, hosts
}

// num0 is a num that also takes "NaN" and "Infinity", as zero.
type num0 float64

func (n *num0) UnmarshalJSON(b []byte) error {
	v, err := strconv.ParseFloat(strings.Trim(string(b), `"`), 64)
	if err != nil || v != v || v > 1e300 || v < -1e300 {
		v = 0
	}
	*n = num0(v)
	return nil
}

// xcpUsage sorts one row of measurements ("AVERAGE:vm:<uuid>:cpu0") into usages.
func xcpUsage(legend []string, row []num0, vms, hosts map[string]*Usage) {
	cpus := map[*Usage]int{}
	total, free := map[string]float64{}, map[string]float64{}
	for i, l := range legend {
		f := strings.SplitN(l, ":", 4)
		if len(f) != 4 || i >= len(row) {
			continue
		}
		in := map[string]map[string]*Usage{"vm": vms, "host": hosts}[f[1]]
		if in == nil {
			continue
		}
		u := in[f[2]]
		if u == nil {
			u = &Usage{}
			in[f[2]] = u
		}
		v := float64(row[i])
		name := f[3]
		switch {
		case strings.HasPrefix(name, "cpu") && len(name) > 3 && strings.Trim(name[3:], "0123456789") == "":
			u.CPUPercent += v * 100
			cpus[u]++
		case name == "memory" && f[1] == "vm": // bytes
			total[f[2]] = v
		case name == "memory_internal_free": // KiB, from the guest tools
			free[f[2]] = v * 1024
		case name == "memory_total_kib":
			total[f[2]] = v * 1024
		case name == "memory_free_kib":
			free[f[2]] = v * 1024
		case strings.HasPrefix(name, "vbd_") && strings.HasSuffix(name, "_read"):
			u.DiskRead += v
		case strings.HasPrefix(name, "vbd_") && strings.HasSuffix(name, "_write"):
			u.DiskWrite += v
		case strings.HasPrefix(name, "vif_") && strings.HasSuffix(name, "_rx"):
			u.NetIn += v
		case strings.HasPrefix(name, "vif_") && strings.HasSuffix(name, "_tx"):
			u.NetOut += v
		}
	}
	for u, n := range cpus {
		u.CPUPercent /= float64(n)
	}
	for _, in := range []map[string]*Usage{vms, hosts} {
		for id, u := range in {
			u.MemoryUsedMiB = int64(max(0, total[id]-free[id])) >> 20
		}
	}
}

func (x *xcpng) Inventory(ctx context.Context) (Inventory, error) {
	hosts, err := xcpAll[xcpHost](ctx, x, "host")
	if err != nil {
		return Inventory{}, err
	}
	metrics, err := xcpAll[struct {
		Total num  `json:"memory_total"`
		Free  num  `json:"memory_free"`
		Live  bool `json:"live"`
	}](ctx, x, "host_metrics")
	if err != nil {
		return Inventory{}, err
	}
	vms, err := xcpAll[xcpVM](ctx, x, "VM")
	if err != nil {
		return Inventory{}, err
	}
	srs, err := xcpAll[xcpSR](ctx, x, "SR")
	if err != nil {
		return Inventory{}, err
	}
	nets, err := xcpAll[xcpNamed](ctx, x, "network")
	if err != nil {
		return Inventory{}, err
	}
	_, use := x.usage(ctx)
	on := map[string]int{}
	for _, v := range vms {
		if !v.Control && !v.Template && !v.Snapshot && v.Power != "Halted" {
			on[v.Host]++
		}
	}
	var inv Inventory
	for ref, h := range hosts {
		m := metrics[h.Metrics]
		n := Node{Name: h.Name, State: "offline", Version: h.Software["product_version"], MemoryMiB: int64(m.Total) >> 20, Machines: on[ref]}
		n.CPUs, _ = strconv.Atoi(h.CPU["cpu_count"])
		if m.Live {
			n.State = "online"
			if !h.Enabled {
				n.State = "maintenance"
			}
			n.Usage = use[h.UUID]
			if n.Usage == nil {
				n.Usage = &Usage{}
			}
			n.Usage.MemoryUsedMiB = int64(m.Total-m.Free) >> 20
		}
		inv.Nodes = append(inv.Nodes, n)
	}
	for _, s := range srs {
		if s.Size > 0 && s.Type != "udev" && s.Content != "tools" {
			inv.Stores = append(inv.Stores, Datastore{Name: s.Name, Type: s.Type, TotalBytes: uint64(s.Size), UsedBytes: uint64(max(0, s.Used))})
		}
	}
	for _, n := range nets {
		if !strings.HasPrefix(n.Name, "Host internal management") {
			inv.Networks = append(inv.Networks, Net{Name: n.Name, Type: "bridge"})
		}
	}
	slices.SortFunc(inv.Nodes, func(a, b Node) int { return strings.Compare(a.Name, b.Name) })
	slices.SortFunc(inv.Stores, func(a, b Datastore) int { return strings.Compare(a.Name, b.Name) })
	slices.SortFunc(inv.Networks, func(a, b Net) int { return strings.Compare(a.Name, b.Name) })
	return inv, nil
}

func (x *xcpng) find(ctx context.Context, id string) (string, xcpVM, error) {
	var ref string
	var v xcpVM
	if !guid.MatchString(id) {
		return "", v, fmt.Errorf("%w: no such machine", ErrNotFound)
	}
	if err := x.call(ctx, "VM.get_by_uuid", &ref, id); err != nil {
		return "", v, err
	}
	if err := x.call(ctx, "VM.get_record", &v, ref); err != nil {
		return "", v, err
	}
	if v.Control { // the host itself
		return "", v, fmt.Errorf("%w: no such machine", ErrNotFound)
	}
	return ref, v, nil
}

func (x *xcpng) Machine(ctx context.Context, id string) (Detail, error) {
	ref, v, err := x.find(ctx, id)
	if err != nil {
		return Detail{}, err
	}
	hosts, err := xcpAll[xcpHost](ctx, x, "host")
	if err != nil {
		return Detail{}, err
	}
	use, _ := x.usage(ctx)
	d := Detail{Machine: x.machine(ref, v, hosts, use), Disks: []Disk{}, NICs: []NIC{}, Snapshots: []Snapshot{}, CanSnapshot: !v.Template, Can: can(x)}
	for hr, h := range hosts {
		if h.Enabled && hr != v.Host {
			d.Nodes = append(d.Nodes, h.Name)
		}
	}
	slices.Sort(d.Nodes)
	for _, b := range v.VBDs {
		var vbd xcpVBD
		if err := x.call(ctx, "VBD.get_record", &vbd, b); err != nil || vbd.Empty {
			continue
		}
		var vdi xcpVDI
		_ = x.call(ctx, "VDI.get_record", &vdi, vbd.VDI)
		d.Disks = append(d.Disks, Disk{Name: vbd.Device, Source: vdi.Name, SizeBytes: uint64(max(0, vdi.Size)), ReadOnly: vbd.Type == "CD" || vbd.Mode == "RO"})
	}
	slices.SortFunc(d.Disks, func(a, b Disk) int { return strings.Compare(a.Name, b.Name) })
	for _, f := range v.VIFs {
		var vif xcpVIF
		if x.call(ctx, "VIF.get_record", &vif, f) != nil {
			continue
		}
		var n xcpNamed
		_ = x.call(ctx, "network.get_record", &n, vif.Network)
		d.NICs = append(d.NICs, NIC{Name: vif.Device, Network: n.Name, MAC: imports.MAC(vif.MAC)})
	}
	slices.SortFunc(d.NICs, func(a, b NIC) int { return strings.Compare(a.Name, b.Name) })
	if v.Guest != "" && v.Guest != "OpaqueRef:NULL" {
		var nets map[string]string
		_ = x.call(ctx, "VM_guest_metrics.get_networks", &nets, v.Guest)
		for _, k := range sortedKeys(nets) {
			if !strings.HasPrefix(nets[k], "fe80:") && !slices.Contains(d.Addresses, nets[k]) {
				d.Addresses = append(d.Addresses, nets[k])
			}
		}
	}
	for _, s := range v.Snapshots {
		var sv xcpVM
		if x.call(ctx, "VM.get_record", &sv, s) == nil {
			at, _ := time.Parse("20060102T15:04:05Z", sv.SnapTime)
			d.Snapshots = append(d.Snapshots, Snapshot{Name: sv.Name, Created: at})
		}
	}
	var raw map[string]any
	if x.call(ctx, "VM.get_record", &raw, ref) == nil {
		delete(raw, "last_booted_record")
		text, _ := json.MarshalIndent(raw, "", "  ")
		d.Definition = string(text)
	}
	d.Actions = actionsFor(d.State, true)
	if d.State != "running" && d.State != "paused" {
		d.Can = without(d.Can, CanScreen)
	}
	if v.Template {
		d.Actions, d.Can = []string{}, []string{CanClone, CanDelete}
	}
	return d, nil
}

func (x *xcpng) Options(ctx context.Context) (Options, error) {
	o := Options{Types: []Choice{{Value: "vm", Label: "Virtual machine"}}, Autostart: true}
	vms, err := xcpAll[xcpVM](ctx, x, "VM")
	if err != nil {
		return o, err
	}
	srs, err := xcpAll[xcpSR](ctx, x, "SR")
	if err != nil {
		return o, err
	}
	nets, err := xcpAll[xcpNamed](ctx, x, "network")
	if err != nil {
		return o, err
	}
	for _, v := range vms {
		if v.Template && !v.Default && !v.Snapshot {
			o.Images = append(o.Images, Choice{Value: "template:" + v.UUID, Label: "Template " + v.Name})
		}
	}
	for ref, s := range srs {
		switch {
		case s.Content == "iso" && s.Type != "udev" && !strings.Contains(s.Name, "Tools"):
			for _, d := range s.VDIs {
				var vdi xcpVDI
				if x.call(ctx, "VDI.get_record", &vdi, d) == nil && len(o.Images) < 300 {
					o.Images = append(o.Images, Choice{Value: d, Label: vdi.Name})
				}
			}
		case s.Size > 0 && s.Content != "iso" && s.Type != "udev":
			o.Storages = append(o.Storages, Choice{Value: ref, Label: s.Name})
		}
	}
	o.Images = append(o.Images, Choice{Value: "none", Label: "Nothing: it starts over the network"})
	for ref, n := range nets {
		if !strings.HasPrefix(n.Name, "Host internal management") {
			o.Networks = append(o.Networks, Choice{Value: ref, Label: n.Name})
		}
	}
	byLabel := func(a, b Choice) int { return strings.Compare(a.Label, b.Label) }
	slices.SortFunc(o.Storages, byLabel)
	slices.SortFunc(o.Networks, byLabel)
	if len(o.Storages) == 0 {
		o.Missing = "the pool has no storage for disks"
	}
	return o, nil
}

// blank makes a machine without disks or networks from the template that has none.
func (x *xcpng) blank(ctx context.Context, name string, cpus int, memoryMiB int64, uefi bool) (string, error) {
	var tpl []string
	if err := x.call(ctx, "VM.get_by_name_label", &tpl, "Other install media"); err != nil {
		return "", err
	}
	if len(tpl) == 0 {
		return "", refusedf("the pool has lost its template \"Other install media\"")
	}
	ref, err := x.task(ctx, "VM.clone", nil, tpl[0], name)
	if err != nil {
		return "", err
	}
	fw := "bios"
	if uefi {
		fw = "uefi"
	}
	for _, c := range []struct {
		method string
		args   []any
	}{
		{"VM.set_is_a_template", []any{ref, false}},
		{"VM.set_name_description", []any{ref, "Made by VirtoMir"}},
		{"VM.set_HVM_boot_params", []any{ref, map[string]string{"order": "cdn", "firmware": fw}}},
	} {
		if err := x.call(ctx, c.method, nil, c.args...); err != nil {
			_ = x.call(ctx, "VM.destroy", nil, ref)
			return "", err
		}
	}
	if err := x.size(ctx, ref, cpus, memoryMiB); err != nil {
		_ = x.call(ctx, "VM.destroy", nil, ref)
		return "", err
	}
	return ref, nil
}

func (x *xcpng) size(ctx context.Context, ref string, cpus int, memoryMiB int64) error {
	if cpus > 0 {
		// The start value may never be above the maximum, so the order depends on the way.
		var now num
		if err := x.call(ctx, "VM.get_VCPUs_max", &now, ref); err != nil {
			return err
		}
		order := []string{"VM.set_VCPUs_max", "VM.set_VCPUs_at_startup"}
		if cpus < int(now) {
			slices.Reverse(order)
		}
		for _, m := range order {
			if err := x.call(ctx, m, nil, ref, strconv.Itoa(cpus)); err != nil {
				return err
			}
		}
	}
	if memoryMiB > 0 {
		b := strconv.FormatInt(memoryMiB<<20, 10)
		return x.call(ctx, "VM.set_memory_limits", nil, ref, b, b, b, b)
	}
	return nil
}

func (x *xcpng) addDisk(ctx context.Context, vm, sr, name, device string, bytes int64) (vdi string, err error) {
	err = x.call(ctx, "VDI.create", &vdi, map[string]any{"name_label": name, "name_description": "Made by VirtoMir", "SR": sr, "virtual_size": strconv.FormatInt(bytes, 10),
		"type": "user", "sharable": false, "read_only": false, "other_config": map[string]string{}})
	if err != nil {
		return "", err
	}
	if err := x.vbd(ctx, vm, vdi, device, "Disk"); err != nil {
		_ = x.call(ctx, "VDI.destroy", nil, vdi)
		return "", err
	}
	return vdi, nil
}

func (x *xcpng) vbd(ctx context.Context, vm, vdi, device, typ string) error {
	mode := map[string]string{"Disk": "RW", "CD": "RO"}[typ]
	return x.call(ctx, "VBD.create", nil, map[string]any{"VM": vm, "VDI": vdi, "userdevice": device, "bootable": typ == "Disk" && device == "0", "mode": mode, "type": typ, "empty": false,
		"other_config": map[string]string{}, "qos_algorithm_type": "", "qos_algorithm_params": map[string]string{}})
}

func (x *xcpng) vif(ctx context.Context, vm, network, device, mac string) error {
	return x.call(ctx, "VIF.create", nil, map[string]any{"VM": vm, "network": network, "device": device, "MAC": mac, "MTU": "1500",
		"other_config": map[string]string{}, "qos_algorithm_type": "", "qos_algorithm_params": map[string]string{}})
}

func (x *xcpng) uuid(ctx context.Context, ref string) (id string, err error) {
	return id, x.call(ctx, "VM.get_uuid", &id, ref)
}

func (x *xcpng) Create(ctx context.Context, s Spec, report func(string)) (id string, err error) {
	o, err := x.Options(ctx)
	if err != nil {
		return "", err
	}
	if err := s.check(o, 0, 0); err != nil {
		return "", err
	}
	if s.SSHKey != "" {
		return "", invalidf("XCP-ng cannot put an SSH key into a machine")
	}
	var ref string
	if tpl, ok := strings.CutPrefix(s.Image, "template:"); ok {
		from, _, err := x.find(ctx, tpl)
		if err != nil {
			return "", err
		}
		report("Copying the template…")
		if ref, err = x.task(ctx, "VM.copy", report, from, s.Name, s.Storage); err != nil {
			return "", err
		}
		if err := x.call(ctx, "VM.provision", nil, ref); err != nil {
			return "", err
		}
		if err := x.size(ctx, ref, s.VCPUs, s.MemoryMiB); err != nil {
			return "", err
		}
	} else {
		if s.DiskGiB == 0 {
			s.DiskGiB = 32
		}
		report("Creating the machine…")
		if ref, err = x.blank(ctx, s.Name, s.VCPUs, s.MemoryMiB, true); err != nil {
			return "", err
		}
		defer func() {
			if err != nil {
				after(ctx, func(ctx context.Context) { _ = x.destroy(ctx, ref) })
			}
		}()
		if _, err = x.addDisk(ctx, ref, s.Storage, s.Name, "0", s.DiskGiB<<30); err != nil {
			return "", err
		}
		if s.Image != "none" {
			if err = x.vbd(ctx, ref, s.Image, "3", "CD"); err != nil {
				return "", err
			}
		}
		if err = x.vif(ctx, ref, s.Network, "0", ""); err != nil {
			return "", err
		}
	}
	if s.Autostart {
		if err = x.call(ctx, "VM.add_to_other_config", nil, ref, "auto_poweron", "true"); err != nil {
			return "", err
		}
	}
	if id, err = x.uuid(ctx, ref); err != nil {
		return "", err
	}
	if s.Start {
		report("Starting it…")
		if _, serr := x.task(ctx, "VM.start", nil, ref, false, false); serr != nil {
			return id, nil //nolint:nilerr // it is there; its page says that it is off
		}
	}
	return id, nil
}

func (x *xcpng) Action(ctx context.Context, id, action string) error {
	ref, v, err := x.find(ctx, id)
	if err != nil {
		return err
	}
	args := []any{ref}
	method := map[string]string{"start": "VM.start", "shutdown": "VM.clean_shutdown", "reboot": "VM.clean_reboot", "poweroff": "VM.hard_shutdown", "pause": "VM.suspend", "resume": "VM.resume"}[action]
	switch {
	case method == "":
		return invalidf("no such action")
	case action == "resume" && v.Power == "Paused":
		method = "VM.unpause"
	case action == "start", action == "resume":
		args = append(args, false, false)
	}
	_, err = x.task(ctx, method, nil, args...)
	return err
}

// destroy removes a machine with the disks only it has.
func (x *xcpng) destroy(ctx context.Context, ref string) error {
	var v xcpVM
	if err := x.call(ctx, "VM.get_record", &v, ref); err != nil {
		return err
	}
	var disks []string
	for _, b := range v.VBDs {
		var vbd xcpVBD
		if x.call(ctx, "VBD.get_record", &vbd, b) != nil || vbd.Type != "Disk" || vbd.Empty {
			continue
		}
		var users []string
		if x.call(ctx, "VDI.get_VBDs", &users, vbd.VDI) == nil && len(users) == 1 {
			disks = append(disks, vbd.VDI)
		}
	}
	if err := x.call(ctx, "VM.destroy", nil, ref); err != nil {
		return err
	}
	for _, d := range disks {
		if _, err := x.task(ctx, "VDI.destroy", nil, d); err != nil {
			return fmt.Errorf("the machine is gone, but one of its disks is not: %w", err)
		}
	}
	return nil
}

func (x *xcpng) Delete(ctx context.Context, id string) error {
	ref, v, err := x.find(ctx, id)
	if err != nil {
		return err
	}
	if v.Power != "Halted" {
		return refusedf("%s is not switched off; stop it first", v.Name)
	}
	for _, s := range v.Snapshots {
		if err := x.destroy(ctx, s); err != nil {
			return err
		}
	}
	return x.destroy(ctx, ref)
}

func (x *xcpng) Snapshot(ctx context.Context, id, do, name string) error {
	ref, v, err := x.find(ctx, id)
	if err != nil {
		return err
	}
	var at []string
	for _, s := range v.Snapshots {
		var n string
		if x.call(ctx, "VM.get_name_label", &n, s) == nil && n == name {
			at = append(at, s)
		}
	}
	if do == "take" {
		if err := snapName(name); err != nil {
			return err
		}
		if len(at) > 0 {
			return refusedf("there is already a snapshot %s", name)
		}
		_, err := x.task(ctx, "VM.snapshot", nil, ref, name)
		return err
	}
	if len(at) != 1 {
		return fmt.Errorf("%w: there is no single snapshot called %s", ErrNotFound, name)
	}
	if do == "restore" {
		_, err := x.task(ctx, "VM.revert", nil, at[0])
		return err
	}
	return x.destroy(ctx, at[0])
}

func (x *xcpng) Change(ctx context.Context, id string, c Change) error {
	d, err := x.Machine(ctx, id)
	if err != nil {
		return err
	}
	if err := c.check(d); err != nil {
		return err
	}
	ref, v, err := x.find(ctx, id)
	if err != nil {
		return err
	}
	if (c.VCPUs > 0 || c.MemoryMiB > 0 || c.GrowDisk != "") && v.Power != "Halted" {
		return refusedf("shut the machine down first: XCP-ng changes its CPUs, memory and disk sizes only while it is off")
	}
	if err := x.size(ctx, ref, c.VCPUs, c.MemoryMiB); err != nil {
		return err
	}
	if c.GrowDisk != "" {
		for _, b := range v.VBDs {
			var vbd xcpVBD
			if err := x.call(ctx, "VBD.get_record", &vbd, b); err != nil {
				return err
			}
			if vbd.Device == c.GrowDisk && vbd.Type == "Disk" {
				if _, err := x.task(ctx, "VDI.resize", nil, vbd.VDI, strconv.FormatInt(c.GrowToGiB<<30, 10)); err != nil {
					return err
				}
			}
		}
	}
	if c.AddDiskGiB > 0 {
		sr, err := x.named(ctx, "SR", c.Storage)
		if err != nil {
			return err
		}
		var free []string
		if err := x.call(ctx, "VM.get_allowed_VBD_devices", &free, ref); err != nil {
			return err
		}
		if len(free) == 0 {
			return refusedf("the machine takes no more disks")
		}
		if _, err := x.addDisk(ctx, ref, sr, d.Name+" "+free[0], free[0], c.AddDiskGiB<<30); err != nil {
			return err
		}
	}
	if c.NIC != "" {
		net, err := x.named(ctx, "network", c.Network)
		if err != nil {
			return err
		}
		for _, f := range v.VIFs {
			var vif xcpVIF
			if err := x.call(ctx, "VIF.get_record", &vif, f); err != nil {
				return err
			}
			if vif.Device == c.NIC {
				return x.call(ctx, "VIF.move", nil, f, net)
			}
		}
	}
	return nil
}

// named finds an object by the name the inventory shows, or by its reference.
func (x *xcpng) named(ctx context.Context, class, name string) (string, error) {
	if strings.HasPrefix(name, "OpaqueRef:") {
		return name, nil
	}
	var refs []string
	if err := x.call(ctx, class+".get_by_name_label", &refs, name); err != nil {
		return "", err
	}
	if len(refs) != 1 {
		return "", invalidf("there is no single %s called %q", class, name)
	}
	return refs[0], nil
}

func (x *xcpng) Clone(ctx context.Context, id, name string, report func(string)) (string, error) {
	if err := newName(name); err != nil {
		return "", err
	}
	ref, v, err := x.find(ctx, id)
	if err != nil {
		return "", err
	}
	if v.Power != "Halted" { // a running one is copied through a snapshot
		if ref, err = x.task(ctx, "VM.snapshot", nil, ref, name+"-copy"); err != nil {
			return "", err
		}
		snap := ref
		defer after(ctx, func(ctx context.Context) { _ = x.destroy(ctx, snap) })
	}
	report("XCP-ng copies the machine…")
	made, err := x.task(ctx, "VM.copy", report, ref, name, "OpaqueRef:NULL")
	if err != nil {
		return "", err
	}
	if !v.Template {
		if err := x.call(ctx, "VM.set_is_a_template", nil, made, false); err != nil {
			return "", err
		}
	}
	return x.uuid(ctx, made)
}

func (x *xcpng) Migrate(ctx context.Context, id, node string, report func(string)) error {
	ref, v, err := x.find(ctx, id)
	if err != nil {
		return err
	}
	if v.Power != "Running" {
		return refusedf("only a running machine is on a host; a stopped one starts wherever there is room")
	}
	hosts, err := xcpAll[xcpHost](ctx, x, "host")
	if err != nil {
		return err
	}
	for hr, h := range hosts {
		if h.Name == node {
			_, err := x.task(ctx, "VM.pool_migrate", report, ref, hr, map[string]string{"live": "true"})
			return err
		}
	}
	return invalidf("the pool has no host %q", node)
}

// Screen asks the host the machine runs on for its VNC stream with an HTTP CONNECT.
func (x *xcpng) Screen(ctx context.Context, id string) (Screen, error) {
	_, v, err := x.find(ctx, id)
	if err != nil {
		return Screen{}, err
	}
	at := ""
	for _, c := range v.Consoles {
		var con struct {
			Protocol string `json:"protocol"`
			Location string `json:"location"`
		}
		if x.call(ctx, "console.get_record", &con, c) == nil && con.Protocol == "rfb" {
			at = con.Location
		}
	}
	u, err := url.Parse(at)
	if at == "" || err != nil || u.Scheme != "https" {
		return Screen{}, refusedf("the machine has to run for its screen")
	}
	s, err := x.sess.get(ctx)
	if err != nil {
		return Screen{}, err
	}
	host := u.Host
	if u.Port() == "" {
		host = net.JoinHostPort(u.Hostname(), "443")
	}
	// The master was checked when it was added. Its other hosts have certificates of their own,
	// so the one shown is compared with what the pool says this host has.
	conf := &tls.Config{MinVersion: tls.VersionTLS12, InsecureSkipVerify: true, VerifyConnection: func(cs tls.ConnectionState) error { //nolint:gosec // see above
		return x.vouched(ctx, v.Host, imports.Fingerprint(cs.PeerCertificates[0]))
	}}
	c, err := (&tls.Dialer{Config: conf, NetDialer: &net.Dialer{Timeout: 8 * time.Second}}).DialContext(ctx, "tcp", host)
	if err != nil {
		return Screen{}, refusedf("the host of the machine does not answer: %v", err)
	}
	q := u.Query()
	q.Set("session_id", s.Session())
	if _, err := fmt.Fprintf(c, "CONNECT %s?%s HTTP/1.0\r\nHost: %s\r\n\r\n", u.EscapedPath(), q.Encode(), u.Host); err != nil {
		c.Close()
		return Screen{}, err
	}
	r := bufio.NewReader(c)
	line, err := r.ReadString('\n')
	if err != nil || !strings.Contains(line, " 200 ") {
		c.Close()
		return Screen{}, refusedf("the host does not open the screen: %s", strings.TrimSpace(line))
	}
	for {
		l, err := r.ReadString('\n')
		if err != nil {
			c.Close()
			return Screen{}, err
		}
		if strings.TrimSpace(l) == "" {
			return Screen{Conn: &readConn{Conn: c, r: r}}, nil
		}
	}
}

// vouched says whether print is the fingerprint of a certificate of that host of the pool;
// another host's does not do. The one recognised when the pool was added is the master's.
func (x *xcpng) vouched(ctx context.Context, host, print string) error {
	bare := func(s string) string { return strings.ToLower(strings.ReplaceAll(s, ":", "")) }
	if bare(print) == bare(x.r.Fingerprint) {
		pools, err := xcpAll[struct {
			Master string `json:"master"`
		}](ctx, x, "pool")
		if err != nil {
			return err
		}
		for _, p := range pools {
			if p.Master == host {
				return nil
			}
		}
	}
	certs, err := xcpAll[struct {
		Host        string `json:"host"`
		Fingerprint string `json:"fingerprint"`
		SHA256      string `json:"fingerprint_sha256"`
	}](ctx, x, "Certificate")
	if err != nil {
		return err
	}
	for _, c := range certs {
		if c.Host == host && (bare(c.Fingerprint) == bare(print) || bare(c.SHA256) == bare(print)) {
			return nil
		}
	}
	return errors.New("the pool does not know the certificate of this host")
}

// readConn is a connection whose first bytes are already in r.
type readConn struct {
	net.Conn
	r io.Reader
}

func (c *readConn) Read(b []byte) (int, error) { return c.r.Read(b) }

func (*xcpng) Console(context.Context, string) (engines.Terminal, error) {
	return nil, refusedf("the machine has a screen, not a serial console")
}

// Save downloads the machine as .xva; a running one through a snapshot.
func (x *xcpng) Save(ctx context.Context, id, dir string, report func(string)) (string, error) {
	ref, v, err := x.find(ctx, id)
	if err != nil {
		return "", err
	}
	if v.Power != "Halted" {
		report("XCP-ng takes a snapshot")
		if ref, err = x.task(ctx, "VM.snapshot", nil, ref, "virtomir-backup"); err != nil {
			return "", err
		}
		snap := ref
		defer after(ctx, func(ctx context.Context) { _ = x.destroy(ctx, snap) })
		if err := x.call(ctx, "VM.set_is_a_template", nil, ref, false); err != nil {
			return "", err
		}
		if err := x.call(ctx, "VM.set_name_label", nil, ref, v.Name); err != nil {
			return "", err
		}
	}
	s, err := x.sess.get(ctx)
	if err != nil {
		return "", err
	}
	f, err := os.OpenFile(filepath.Join(dir, "machine.xva"), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return "", err
	}
	err = x.transfer(ctx, func(task string) error {
		req, err := s.Request(ctx, http.MethodGet, "/export", url.Values{"ref": {ref}, "use_compression": {"false"}, "task_id": {task}}, nil)
		if err != nil {
			return err
		}
		res, err := s.Do(req)
		if err != nil {
			return classed(err)
		}
		defer res.Body.Close()
		_, err = io.Copy(&counted{w: f, what: "Received", report: report}, res.Body)
		return err
	})
	return imports.XVA, errors.Join(err, f.Close())
}

// upload writes size bytes of from into a disk.
func (x *xcpng) upload(ctx context.Context, s *imports.XAPI, vdi string, from io.Reader, size int64) error {
	return x.transfer(ctx, func(task string) error {
		sent := &upstream{r: from}
		sent.left.Store(size)
		req, err := s.Request(ctx, http.MethodPut, "/import_raw_vdi", url.Values{"vdi": {vdi}, "format": {"raw"}, "task_id": {task}}, sent)
		if err != nil {
			return err
		}
		req.ContentLength = size
		res, err := s.Do(req)
		if err != nil {
			return classed(err)
		}
		// Closing the answer would stop the upload that still runs, so first hear it out.
		_, err = io.Copy(io.Discard, res.Body)
		if err == nil && sent.left.Load() > 0 {
			err = refusedf("the host stopped taking the disk before its end")
		}
		return errors.Join(err, res.Body.Close())
	})
}

// upstream knows how much of r was not read yet.
type upstream struct {
	r    io.Reader
	left atomic.Int64
}

func (u *upstream) Read(p []byte) (int, error) {
	n, err := u.r.Read(p)
	u.left.Add(-int64(n))
	return n, err
}

// Receive makes the machine and streams its disks into it.
func (x *xcpng) Receive(ctx context.Context, m imports.Outgoing, to Place, report func(string)) (id string, err error) {
	o, err := x.Options(ctx)
	if err != nil {
		return "", err
	}
	if err := to.check(o, m); err != nil {
		return "", err
	}
	s, err := x.sess.get(ctx)
	if err != nil {
		return "", err
	}
	report("Creating " + to.Name + "…")
	ref, err := x.blank(ctx, to.Name, m.VCPUs, int64(m.MemoryMiB), m.UEFI)
	if err != nil {
		return "", err
	}
	defer func() {
		if err != nil {
			after(ctx, func(ctx context.Context) { _ = x.destroy(ctx, ref) })
		}
	}()
	for i, d := range m.Disks {
		dev := strconv.Itoa(i + boolInt(i >= 3)) // 3 is the CD drive's
		size := (d.Size + 1<<20 - 1) >> 20 << 20
		vdi, err := x.addDisk(ctx, ref, to.Storage, fmt.Sprintf("%s %d", to.Name, i), dev, size)
		if err != nil {
			return "", err
		}
		body := io.MultiReader(&told{r: d.Reader(), total: d.Size, what: fmt.Sprintf("Disk %d of %d", i+1, len(m.Disks)), report: report}, io.LimitReader(zeros{}, size-d.Size))
		if err := x.upload(ctx, s, vdi, body, size); err != nil {
			return "", err
		}
	}
	if err := x.vif(ctx, ref, to.Network, "0", ""); err != nil {
		return "", err
	}
	return x.uuid(ctx, ref)
}

type zeros struct{}

func (zeros) Read(b []byte) (int, error) { clear(b); return len(b), nil }
