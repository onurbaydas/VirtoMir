package api

// Public cloud accounts, machines copied to them, and uploads of a machine's folder (#75, #78).
// Admins only: the default of requiredRole for writing, and access.go for the lists.

import (
	"context"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/onurbaydas/virtomir/internal/clouds"
	"github.com/onurbaydas/virtomir/internal/dsbrowse"
	"github.com/onurbaydas/virtomir/internal/hypervisors"
	"github.com/onurbaydas/virtomir/internal/imports"
	"github.com/onurbaydas/virtomir/internal/virt"
)

// MachineReader opens a machine's disks for reading (implemented by *virt.Client).
type MachineReader interface {
	ReadMachine(ctx context.Context, uuid string, f func(virt.MachineContents) error) error
}

func (s *Server) cloudRoutes(mux *routeMux) {
	mux.HandleFunc("GET /api/v1/clouds", s.listClouds)
	mux.HandleFunc("PUT /api/v1/clouds", s.putCloud)
	mux.HandleFunc("DELETE /api/v1/clouds/{name}", s.deleteCloud)
	mux.HandleFunc("POST /api/v1/domains/{uuid}/copy-to-cloud", s.copyToCloud)
	mux.HandleFunc("POST /api/v1/domains/{uuid}/copy-to-hypervisor", s.copyToHypervisor)
	mux.HandleFunc("POST /api/v1/imports/bundles", s.uploadBundle)
}

func (s *Server) cloudStore(w http.ResponseWriter) (*imports.Accounts, bool) {
	if s.clouds == nil {
		s.writeJSON(w, http.StatusNotImplemented, map[string]string{"error": "cloud accounts are not available on this host"})
		return nil, false
	}
	return s.clouds, true
}

func (s *Server) listClouds(w http.ResponseWriter, _ *http.Request) {
	if st, ok := s.cloudStore(w); ok {
		s.writeJSON(w, http.StatusOK, map[string]any{"clouds": st.List()})
	}
}

// putCloud saves an account that works: it reads the instances with it first.
func (s *Server) putCloud(w http.ResponseWriter, r *http.Request) {
	st, ok := s.cloudStore(w)
	if !ok {
		return
	}
	var c imports.Cloud
	if !s.decode(w, r, &c) {
		return
	}
	c, err := st.Complete(c)
	if err != nil {
		s.importsError(w, err)
		return
	}
	if old, ok := st.Get(c.Name); ok && old.Kind != c.Kind {
		s.writeError(w, &virt.InvalidError{Message: "There is already an account with this name in another cloud."})
		return
	}
	if s.hypervisors.CloudTaken(c) {
		s.writeError(w, &virt.InvalidError{Message: "Another account has nearly the same name; choose a different one."})
		return
	}
	p, err := clouds.Open(c)
	if err != nil {
		s.importsError(w, err)
		return
	}
	defer p.Close()
	ctx, cancel := context.WithTimeout(r.Context(), 90*time.Second)
	defer cancel()
	ms, err := p.Machines(ctx)
	if err != nil {
		s.importsError(w, err)
		return
	}
	if err := st.Put(c); err != nil {
		s.writeError(w, err)
		return
	}
	s.hypervisors.CloudsChanged(c.Name, c.Kind)
	s.writeJSON(w, http.StatusOK, map[string]any{"clouds": st.List(), "machines": len(ms), "hypervisor": hypervisors.CloudID(c)})
}

func (s *Server) deleteCloud(w http.ResponseWriter, r *http.Request) {
	st, ok := s.cloudStore(w)
	if !ok {
		return
	}
	old, _ := st.Get(r.PathValue("name"))
	if s.standby != nil && s.standby.svc.Uses(old.Name) {
		s.writeJSON(w, http.StatusConflict, map[string]string{"error": "copies or rules under Cloud standby use this account; delete them first, or what they made stays in the cloud and is billed"})
		return
	}
	found, err := st.Delete(r.PathValue("name"))
	switch {
	case err != nil:
		s.writeError(w, err)
	case !found:
		s.writeJSON(w, http.StatusNotFound, map[string]string{"error": "no such account"})
	default:
		s.hypervisors.CloudsChanged(old.Name, old.Kind)
		s.hypervisors.ForgetCloud(old)
		s.forgetSchedules(hypervisors.CloudID(old))
		w.WriteHeader(http.StatusNoContent)
	}
}

// withCloud puts the account or hypervisor a connection names into it.
func (s *Server) withCloud(c *imports.Connection) error {
	if c.Account == "" {
		return nil
	}
	if c.Kind == imports.Incus || c.Kind == imports.KubeVirt {
		h, err := s.hypervisors.Get(c.Account)
		if err != nil {
			return err
		}
		f, ok := h.(imports.Foreign)
		if !ok {
			return &virt.InvalidError{Message: "Machines cannot be copied from this hypervisor."}
		}
		c.Foreign = f
		return nil
	}
	if s.clouds != nil {
		if a, ok := s.clouds.Get(c.Account); ok {
			c.Kind, c.Cloud = a.Kind, &a
			return nil
		}
	}
	return &virt.InvalidError{Message: "There is no cloud account " + c.Account + " on this host."}
}

func (s *Server) copyToCloud(w http.ResponseWriter, r *http.Request) {
	from, ok := s.backend.(MachineReader)
	st, saved := s.cloudStore(w)
	if !saved {
		return
	}
	if !ok {
		s.writeJSON(w, http.StatusNotImplemented, map[string]string{"error": "copying machines to a cloud is not available"})
		return
	}
	var b struct {
		Account string `json:"account"`
	}
	if !s.decode(w, r, &b) {
		return
	}
	c, found := st.Get(b.Account)
	if !found {
		s.writeError(w, &virt.InvalidError{Message: "Choose a cloud account."})
		return
	}
	d, ok := s.machineToCopy(w, r)
	if !ok {
		return
	}
	s.writeJSON(w, http.StatusAccepted, s.jobs.Start("copy", "Copy "+d.Name+" to "+c.Name, func(ctx context.Context, report func(string)) (string, error) {
		result := ""
		err := from.ReadMachine(ctx, d.UUID, func(m virt.MachineContents) (err error) {
			result, err = imports.Export(ctx, c, outgoing(m), report)
			return err
		})
		if err != nil && result != "" {
			return "", errors.Join(err, errors.New("made in the cloud: "+result))
		}
		return result, err
	}))
}

func (s *Server) machineToCopy(w http.ResponseWriter, r *http.Request) (virt.Domain, bool) {
	doms, err := s.backend.ListDomains()
	if err != nil {
		s.writeError(w, err)
		return virt.Domain{}, false
	}
	i := slices.IndexFunc(doms, func(d virt.Domain) bool { return d.UUID == r.PathValue("uuid") })
	if i < 0 {
		s.writeJSON(w, http.StatusNotFound, map[string]string{"error": "no such machine"})
		return virt.Domain{}, false
	}
	return doms[i], true
}

func outgoing(m virt.MachineContents) imports.Outgoing {
	out := imports.Outgoing{Name: m.Name, OS: m.OS, UEFI: m.UEFI, SecureBoot: m.SecureBoot, TPM: m.TPM, Arch: m.Arch, VCPUs: m.VCPUs, MemoryMiB: m.MemoryMiB}
	for _, x := range m.Disks {
		o := imports.OutgoingDisk{Name: x.Target, Size: x.Size, Bus: x.Bus, R: x.R, Qcow2: x.Qcow2}
		for _, e := range x.Data {
			o.Data = append(o.Data, imports.Run(e))
		}
		out.Disks = append(out.Disks, o)
	}
	return out
}

// copyToHypervisor makes a copy of the machine in Incus or KubeVirt, switched off.
func (s *Server) copyToHypervisor(w http.ResponseWriter, r *http.Request) {
	from, ok := s.backend.(MachineReader)
	if !ok {
		s.writeJSON(w, http.StatusNotImplemented, map[string]string{"error": "copying machines to another hypervisor is not available"})
		return
	}
	var b struct {
		Hypervisor string `json:"hypervisor"`
		hypervisors.Place
	}
	if !s.decode(w, r, &b) {
		return
	}
	h, err := s.hypervisors.Get(b.Hypervisor)
	if err != nil {
		s.writeError(w, err)
		return
	}
	to, ok := h.(hypervisors.Receiver)
	if !ok {
		s.writeError(w, &virt.InvalidError{Message: "Machines can be copied to Incus and KubeVirt."})
		return
	}
	d, ok := s.machineToCopy(w, r)
	if !ok {
		return
	}
	s.writeJSON(w, http.StatusAccepted, s.jobs.Start("copy", "Copy "+d.Name+" to "+h.Info(r.Context()).Name, func(ctx context.Context, report func(string)) (string, error) {
		id := ""
		err := from.ReadMachine(ctx, d.UUID, func(m virt.MachineContents) (err error) {
			id, err = to.Receive(ctx, outgoing(m), b.Place, report)
			return err
		})
		return id, err
	}))
}

// ---- Folders of machines, uploaded as a zip or tar ----------------------------------------

const bundlePrefix = ".virtomir-upload-"

// bundleAge is how long an upload waits for its import.
const bundleAge = 24 * time.Hour

// uploadBundle unpacks the body into the pool; ?pool= names it. The answer's path is the
// address for the inventory. What is not imported within a day is deleted.
func (s *Server) uploadBundle(w http.ResponseWriter, r *http.Request) {
	root, err := s.fileRoot(r.URL.Query().Get("pool"))
	if err != nil {
		s.writeError(w, err)
		return
	}
	s.sweepBundles(time.Now().Add(-bundleAge))
	if err := dsbrowse.Room(root, r.ContentLength); err != nil {
		s.writeError(w, err)
		return
	}
	dir, err := os.MkdirTemp(root, bundlePrefix)
	if err != nil {
		s.writeError(w, err)
		return
	}
	if err := imports.Unpack(r.Body, dir, func() error { return dsbrowse.Room(root, 0) }); err != nil {
		_ = os.RemoveAll(dir)
		if errors.Is(err, imports.ErrInvalid) {
			s.importsError(w, err)
			return
		}
		s.writeError(w, err)
		return
	}
	time.AfterFunc(bundleAge+time.Minute, func() { s.sweepBundles(time.Now().Add(-bundleAge)) })
	s.writeJSON(w, http.StatusCreated, map[string]string{"path": dir})
}

// sweepBundles deletes uploads from before then. One whose import runs is newer: the import
// marks it.
func (s *Server) sweepBundles(then time.Time) {
	pools, err := s.backend.ListPools()
	if err != nil {
		return
	}
	for _, p := range pools {
		if !p.Active || !filePool(p.Type) || !filepath.IsAbs(p.Path) {
			continue
		}
		es, _ := os.ReadDir(p.Path)
		for _, e := range es {
			if !e.IsDir() || !strings.HasPrefix(e.Name(), bundlePrefix) {
				continue
			}
			if st, err := e.Info(); err == nil && st.ModTime().Before(then) {
				if err := os.RemoveAll(filepath.Join(p.Path, e.Name())); err != nil {
					s.log.Warn("delete an upload", "err", err)
				}
			}
		}
	}
}

// useBundle keeps an upload from being swept while its machine is copied. done(true) deletes
// it when that was its only machine.
func (s *Server) useBundle(ctx context.Context, c imports.Connection) (done func(ok bool)) {
	dir := s.bundleDir(c.Address)
	if dir == "" {
		return func(bool) {}
	}
	now := time.Now()
	_ = os.Chtimes(dir, now, now)
	ms, err := imports.List(ctx, c)
	return func(ok bool) {
		if ok && err == nil && len(ms) == 1 {
			_ = os.RemoveAll(dir)
		}
	}
}

// bundleDir is the folder of an upload in one of this host's pools; "" for any other folder.
func (s *Server) bundleDir(address string) string {
	parent, name := filepath.Split(filepath.Clean(address))
	if !strings.HasPrefix(name, bundlePrefix) || !filepath.IsLocal(name) {
		return ""
	}
	pools, err := s.backend.ListPools()
	if err != nil {
		return ""
	}
	for _, p := range pools {
		if p.Path != "" && filepath.Clean(parent) == filepath.Clean(p.Path) {
			return filepath.Join(p.Path, name)
		}
	}
	return ""
}
