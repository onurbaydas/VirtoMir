package api

// Volumes of this host offered to other computers as NVMe disks (internal/nvmet), and the
// members of the cluster connected to them in the same step.

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"

	"github.com/onurbaydas/virtomir/internal/auth"
	"github.com/onurbaydas/virtomir/internal/nvmet"
	"github.com/onurbaydas/virtomir/internal/storageeff"
	"github.com/onurbaydas/virtomir/internal/storconn"
	"github.com/onurbaydas/virtomir/internal/virt"
)

const nvmePort = 4420

type exportAPI struct {
	s *Server
	k *nvmet.Keeper
	// change: one change of the offers at a time, as each goes to several hosts.
	change sync.Mutex
}

func newExportAPI(s *Server, dir string, target nvmet.Target) (*exportAPI, error) {
	if dir == "" {
		return nil, nil
	}
	a := &exportAPI{s: s}
	if target == nil {
		target = &nvmet.Kernel{Root: nvmet.Root, Prepare: a.prepare}
	}
	k, err := nvmet.Open(filepath.Join(dir, "nvme-exports.json"), target)
	if err != nil {
		return nil, err
	}
	a.k = k
	if b, ok := s.backend.(interface {
		Offered(func() map[string]string)
	}); ok {
		b.Offered(k.Users)
	}
	return a, nil
}

func (a *exportAPI) prepare() error {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	for _, m := range []string{"nvmet", "nvmet-tcp"} {
		if _, err := a.s.effRunner.Run(ctx, "modprobe", m); err != nil {
			return &httpError{http.StatusConflict, "This host's kernel has no NVMe target (module " + m + "). Some systems keep it in a package of its own, such as kernel-modules-extra or linux-modules-extra."}
		}
	}
	return nil
}

func (a *exportAPI) routes(mux *routeMux) {
	mux.HandleFunc("GET /api/v1/storage/nvme/exports", a.listExports)
	mux.HandleFunc("POST /api/v1/storage/nvme/exports", a.createExport)
	mux.HandleFunc("PUT /api/v1/storage/nvme/exports/{id}", a.changeExport)
	mux.HandleFunc("DELETE /api/v1/storage/nvme/exports/{id}", a.deleteExport)
	mux.HandleFunc("GET /api/v1/storage/nvme/exports/{id}/access", a.exportAccess)
	mux.HandleFunc("POST /api/v1/storage/nvme/identity", a.nvmeIdentity)
}

// RunNVMe offers and connects again what the kernel forgot at the last restart, and keeps at
// it: the other host may still be starting.
func (s *Server) RunNVMe(ctx context.Context) {
	said := map[string]bool{}
	t := time.NewTicker(time.Minute)
	defer t.Stop()
	for {
		var errs []error
		if s.exports != nil && slices.ContainsFunc(s.exports.k.List(), func(e nvmet.Export) bool { return !s.exports.k.Live(e) }) {
			errs = s.exports.k.Restore()
		}
		if s.storageEff != nil {
			errs = append(errs, storageeff.Reconnect(ctx, s.effRunner, s.storageEff)...)
		}
		now := map[string]bool{}
		for _, err := range errs {
			if now[err.Error()] = true; !said[err.Error()] {
				s.log.Warn("NVMe/TCP", "err", err)
			}
		}
		said = now
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// ExportGuest is a computer that may connect, without its secret.
type ExportGuest struct {
	NQN    string `json:"nqn"`
	Name   string `json:"name,omitempty"`
	Member string `json:"member,omitempty"`
}

// ExportView is an offered disk.
type ExportView struct {
	ID        string        `json:"id"`
	Name      string        `json:"name"`
	NQN       string        `json:"nqn"`
	Pool      string        `json:"pool"`
	Volume    string        `json:"volume"`
	SizeBytes uint64        `json:"sizeBytes"`
	Address   string        `json:"address"`
	Port      int           `json:"port"`
	Live      bool          `json:"live"`
	Guests    []ExportGuest `json:"guests"`
}

func (a *exportAPI) view(e nvmet.Export) ExportView {
	v := ExportView{ID: e.ID, Name: e.Name, NQN: e.NQN(), Pool: e.Pool, Volume: e.Volume, SizeBytes: e.SizeBytes, Address: e.Address, Port: e.Port, Live: a.k.Live(e), Guests: []ExportGuest{}}
	for _, g := range e.Guests {
		v.Guests = append(v.Guests, ExportGuest{NQN: g.NQN, Name: g.Name, Member: g.Member})
	}
	return v
}

// HostAddress is an address of this host a disk can be offered on.
type HostAddress struct {
	Address   string `json:"address"`
	Interface string `json:"interface"`
}

// ownAddresses leaves out what other computers cannot reach; tests replace it.
var ownAddresses = func() []HostAddress {
	out := []HostAddress{}
	ifs, _ := net.Interfaces()
	for _, i := range ifs {
		if i.Flags&net.FlagUp == 0 || i.Flags&net.FlagLoopback != 0 || slices.ContainsFunc([]string{"virbr", "docker", "podman", "veth", "cni", "flannel", "br-"}, func(p string) bool { return strings.HasPrefix(i.Name, p) }) {
			continue
		}
		addrs, _ := i.Addrs()
		for _, x := range addrs {
			if n, ok := x.(*net.IPNet); ok && n.IP.IsGlobalUnicast() {
				out = append(out, HostAddress{n.IP.String(), i.Name})
			}
		}
	}
	return out
}

func (a *exportAPI) listExports(w http.ResponseWriter, _ *http.Request) {
	out := []ExportView{}
	for _, e := range a.k.List() {
		out = append(out, a.view(e))
	}
	a.s.writeJSON(w, http.StatusOK, map[string]any{"exports": out, "addresses": ownAddresses()})
}

// ExportWish is what a user fills in.
type ExportWish struct {
	Name string `json:"name"`
	Pool string `json:"pool"`
	// SizeGiB of a new volume, or the name of one that is there.
	SizeGiB uint64 `json:"sizeGiB,omitempty"`
	Volume  string `json:"volume,omitempty"`
	Address string `json:"address"`
	Port    int    `json:"port,omitempty"`
	// Members by ID; other computers by their NVMe name.
	Members []string      `json:"members"`
	Others  []ExportGuest `json:"others"`
}

// guests asks the members for their names and gives everybody a secret.
func (a *exportAPI) guests(ctx context.Context, id auth.Identity, members []string, others []ExportGuest) ([]nvmet.Guest, error) {
	out := []nvmet.Guest{}
	for _, m := range members {
		if a.s.cluster == nil || m == a.s.cluster.SelfID() {
			return nil, &httpError{http.StatusUnprocessableEntity, "This host has the disk already; choose other hosts."}
		}
		n, ok := a.s.cluster.Member(m)
		if !ok {
			return nil, &httpError{http.StatusUnprocessableEntity, "One of the hosts is no longer in the cluster."}
		}
		var i struct {
			NQN string `json:"nqn"`
		}
		if err := a.s.callHost(ctx, id, m, http.MethodPost, "/api/v1/storage/nvme/identity", struct{}{}, &i); err != nil {
			return nil, &httpError{http.StatusConflict, n.Name + ": " + err.Error()}
		}
		out = append(out, nvmet.Guest{NQN: i.NQN, Name: n.Name, Member: m})
	}
	for _, o := range others {
		out = append(out, nvmet.Guest{NQN: strings.TrimSpace(o.NQN), Name: strings.TrimSpace(o.Name)})
	}
	for i := range out {
		out[i].Secret = a.k.Secret(out[i].NQN)
	}
	return out, nil
}

// connect has the members among the guests connect.
func (a *exportAPI) connect(ctx context.Context, id auth.Identity, e nvmet.Export, guests []nvmet.Guest) []HostResult {
	out := []HostResult{}
	for _, g := range guests {
		if g.Member == "" {
			continue
		}
		res := HostResult{Host: g.Name, OK: true}
		if err := a.s.callHost(ctx, id, g.Member, http.MethodPost, "/api/v1/storage/nvme/connect", storageeff.Target{Portal: e.Address, Port: e.Port, NQN: e.NQN(), Secret: g.Secret}, nil); err != nil {
			res.OK, res.Error = false, err.Error()
		}
		out = append(out, res)
	}
	return out
}

// letGo has the members among the guests disconnect, unless one of them uses the disk.
func (a *exportAPI) letGo(ctx context.Context, id auth.Identity, e nvmet.Export, guests []nvmet.Guest, force bool) error {
	var there []nvmet.Guest
	for _, g := range guests {
		if g.Member == "" {
			continue
		}
		if a.s.cluster != nil {
			if _, ok := a.s.cluster.Member(g.Member); !ok {
				continue // left the cluster
			}
		}
		var have struct {
			Subsystems []storageeff.Subsystem `json:"subsystems"`
		}
		err := a.s.callHost(ctx, id, g.Member, http.MethodGet, "/api/v1/storage/nvme", nil, &have)
		if err != nil {
			if force {
				continue
			}
			return &httpError{http.StatusConflict, fmt.Sprintf("%s cannot be asked whether it uses the disk: %v", g.Name, err)}
		}
		for _, sub := range have.Subsystems {
			if sub.NQN != e.NQN() {
				continue
			}
			there = append(there, g)
			for _, ns := range sub.Namespaces {
				if ns.Used && !force {
					return &httpError{http.StatusConflict, fmt.Sprintf("%s uses the disk (%s there). Delete the pool on it first.", g.Name, ns.Device)}
				}
			}
		}
	}
	for _, g := range there {
		if err := a.s.callHost(ctx, id, g.Member, http.MethodPost, "/api/v1/storage/nvme/disconnect", map[string]string{"nqn": e.NQN()}, nil); err != nil && !force {
			return &httpError{http.StatusConflict, g.Name + ": " + err.Error()}
		}
	}
	return nil
}

func (a *exportAPI) fail(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, nvmet.ErrNotFound):
		err = &httpError{http.StatusNotFound, err.Error()}
	case errors.Is(err, nvmet.ErrInvalid):
		err = &httpError{http.StatusUnprocessableEntity, err.Error()}
	}
	a.s.writeError(w, err)
}

func (a *exportAPI) createExport(w http.ResponseWriter, r *http.Request) {
	var b ExportWish
	if !a.s.decode(w, r, &b) {
		return
	}
	a.change.Lock()
	defer a.change.Unlock()
	ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), 5*time.Minute) // may install nvme-cli on a member
	defer cancel()
	e, made, err := a.make(ctx, identity(r), b)
	if err == nil {
		err = a.k.Add(e)
	}
	if err != nil {
		if made {
			if derr := a.s.backend.DeleteVolume(e.Pool, e.Volume); derr != nil {
				a.s.log.Warn("the volume of a disk that could not be offered is left", "pool", e.Pool, "volume", e.Volume, "err", derr)
			}
		}
		a.fail(w, err)
		return
	}
	noteDetail(r, e.Name)
	a.s.writeJSON(w, http.StatusCreated, map[string]any{"export": a.view(e), "results": a.connect(ctx, identity(r), e, e.Guests)})
}

// make fills in an export and makes its volume, if it is to have a new one.
func (a *exportAPI) make(ctx context.Context, id auth.Identity, b ExportWish) (e nvmet.Export, made bool, err error) {
	if b.Port == 0 {
		b.Port = nvmePort
	}
	addr, err := netip.ParseAddr(b.Address)
	if err != nil || !slices.ContainsFunc(ownAddresses(), func(h HostAddress) bool { return h.Address == addr.String() }) {
		return e, false, &httpError{http.StatusUnprocessableEntity, "Choose an address of this host."}
	}
	e = nvmet.Export{ID: uuid.NewString(), Name: b.Name, Pool: b.Pool, Volume: b.Volume, Address: addr.String(), Port: b.Port, Path: "/"}
	if e.Guests, err = a.guests(ctx, id, b.Members, b.Others); err != nil {
		return e, false, err
	}
	if err := e.Check(); err != nil { // before a volume is made
		return e, false, err
	}
	if slices.ContainsFunc(a.k.List(), func(x nvmet.Export) bool { return x.Name == b.Name }) {
		return e, false, &httpError{http.StatusUnprocessableEntity, b.Name + " is offered already."}
	}
	var v virt.Volume
	if b.Volume == "" {
		if v, err = a.s.backend.CreateVolume(b.Pool, virt.VolumeSpec{Name: "nvme-" + b.Name, SizeGiB: b.SizeGiB, Format: "raw"}); err != nil {
			return e, false, err
		}
		made, e.Volume = true, v.Name
	} else {
		vols, err := a.s.backend.ListVolumes(b.Pool)
		if err != nil {
			return e, false, err
		}
		at := slices.IndexFunc(vols, func(x virt.Volume) bool { return x.Name == b.Volume })
		if at < 0 {
			return e, false, &httpError{http.StatusNotFound, "There is no volume " + b.Volume + " in this pool."}
		}
		v = vols[at]
		switch {
		case len(v.UsedBy) > 0:
			return e, false, &httpError{http.StatusConflict, v.Name + " is used by " + strings.Join(v.UsedBy, ", ") + "."}
		case v.Writing:
			return e, false, &httpError{http.StatusConflict, v.Name + " is being written."}
		case v.Format != "raw" && v.Type != "block":
			return e, false, &httpError{http.StatusUnprocessableEntity, "Only raw volumes can be offered; the other computer would see the inside of a " + v.Format + " file."}
		}
	}
	if v.Type != "file" && v.Type != "block" {
		return e, made, &httpError{http.StatusUnprocessableEntity, "Volumes of this pool are not on this host; other computers can use the pool itself."}
	}
	e.Path, e.SizeBytes = v.Path, v.CapacityBytes
	return e, made, nil
}

// changeExport says anew who may connect.
func (a *exportAPI) changeExport(w http.ResponseWriter, r *http.Request) {
	var b struct {
		Members []string      `json:"members"`
		Others  []ExportGuest `json:"others"`
	}
	if !a.s.decode(w, r, &b) {
		return
	}
	a.change.Lock()
	defer a.change.Unlock()
	ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), 5*time.Minute)
	defer cancel()
	e, err := a.k.Get(r.PathValue("id"))
	if err != nil {
		a.fail(w, err)
		return
	}
	noteDetail(r, e.Name)
	old := e.Guests
	in := func(list []nvmet.Guest, g nvmet.Guest) bool {
		return slices.ContainsFunc(list, func(x nvmet.Guest) bool { return x.NQN == g.NQN })
	}
	if e.Guests, err = a.guests(ctx, identity(r), b.Members, b.Others); err == nil {
		err = e.Check()
	}
	if err == nil {
		err = a.letGo(ctx, identity(r), e, slices.DeleteFunc(slices.Clone(old), func(g nvmet.Guest) bool { return in(e.Guests, g) }), false)
	}
	if err == nil {
		err = a.k.Add(e)
	}
	if err != nil {
		a.fail(w, err)
		return
	}
	fresh := slices.DeleteFunc(slices.Clone(e.Guests), func(g nvmet.Guest) bool { return in(old, g) })
	a.s.writeJSON(w, http.StatusOK, map[string]any{"export": a.view(e), "results": a.connect(ctx, identity(r), e, fresh)})
}

// deleteExport stops offering a disk. ?volume=true deletes its volume too; ?force=true goes on
// when a host uses it or cannot be asked.
func (a *exportAPI) deleteExport(w http.ResponseWriter, r *http.Request) {
	a.change.Lock()
	defer a.change.Unlock()
	ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), 2*time.Minute)
	defer cancel()
	q := r.URL.Query()
	e, err := a.k.Get(r.PathValue("id"))
	if err == nil {
		noteDetail(r, e.Name)
		err = a.letGo(ctx, identity(r), e, e.Guests, q.Get("force") == "true")
	}
	if err == nil {
		err = a.k.Remove(e.ID)
	}
	if err == nil && q.Get("volume") == "true" {
		err = a.s.backend.DeleteVolume(e.Pool, e.Volume)
	}
	if err != nil {
		a.fail(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// ExportAccess is what a computer outside the cluster needs to connect.
type ExportAccess struct {
	ExportGuest
	Secret  string `json:"secret"`
	Command string `json:"command"`
}

func (a *exportAPI) exportAccess(w http.ResponseWriter, r *http.Request) {
	e, err := a.k.Get(r.PathValue("id"))
	if err != nil {
		a.fail(w, err)
		return
	}
	out := []ExportAccess{}
	for _, g := range e.Guests {
		if g.Member == "" {
			out = append(out, ExportAccess{ExportGuest{NQN: g.NQN, Name: g.Name}, g.Secret,
				fmt.Sprintf("nvme connect -t tcp -a %s -s %d -n %s --dhchap-secret=%s", e.Address, e.Port, e.NQN(), g.Secret)})
		}
	}
	a.s.writeJSON(w, http.StatusOK, map[string]any{"access": out})
}

// nvmeIdentity gets this host ready to connect and says under which name it does.
func (a *exportAPI) nvmeIdentity(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), 3*time.Minute)
	defer cancel()
	if err := storconn.Ensure(ctx, a.s.effRunner, "nvme"); err != nil {
		a.s.writeError(w, err)
		return
	}
	nqn, _, err := storageeff.Identity()
	if err != nil {
		a.s.writeError(w, err)
		return
	}
	a.s.writeJSON(w, http.StatusOK, map[string]string{"nqn": nqn})
}
