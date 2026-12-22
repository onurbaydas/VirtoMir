package api

// Machine archives (#61): a machine as one file, to download, keep in a pool or import, and
// machines copied straight to another VirtoMir installation. Everything here is for admins:
// an archive holds the contents of the disks.

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/onurbaydas/virtomir/internal/activity"
	"github.com/onurbaydas/virtomir/internal/archive"
	"github.com/onurbaydas/virtomir/internal/auth"
	"github.com/onurbaydas/virtomir/internal/remotes"
	"github.com/onurbaydas/virtomir/internal/virt"
)

// Archiver is the part of the backend that reads and writes machine archives.
type Archiver interface {
	ExportMachine(ctx context.Context, uuid string, w io.Writer, report func(string)) error
	ExportToPool(ctx context.Context, uuid, pool string, report func(string)) (string, error)
	CheckArchive(r io.Reader) (virt.ArchiveCheck, error)
	ImportArchive(ctx context.Context, r io.Reader, o virt.ArchiveImport, report func(string)) (virt.ArchiveResult, error)
	OpenArchive(pool, volume string) (io.ReadCloser, error)
	NetworksOf(uuid string) (name string, networks []string, err error)
}

func (s *Server) archiveRoutes(mux *routeMux) {
	mux.HandleFunc("GET /api/v1/domains/{uuid}/export", s.downloadArchive)
	mux.HandleFunc("POST /api/v1/domains/{uuid}/export", s.exportArchive)
	mux.HandleFunc("GET /api/v1/archives", s.listArchives)
	mux.HandleFunc("POST /api/v1/archives/check", s.checkArchive)
	mux.HandleFunc("POST /api/v1/domains/import-archive", s.importArchive)
	mux.HandleFunc("GET /api/v1/remotes", s.listRemotes)
	mux.HandleFunc("PUT /api/v1/remotes", s.putRemote)
	mux.HandleFunc("DELETE /api/v1/remotes/{name}", s.deleteRemote)
	mux.HandleFunc("GET /api/v1/remotes/{name}/targets", s.remoteTargets)
	mux.HandleFunc("POST /api/v1/domains/{uuid}/copy-to", s.copyToRemote)
}

func (s *Server) archiver(w http.ResponseWriter, r *http.Request) (Archiver, bool) {
	a, ok := s.backend.(Archiver)
	if !ok {
		s.writeJSON(w, http.StatusNotImplemented, map[string]string{"error": "machine archives are not available"})
		return nil, false
	}
	// An admin of one project may not reach the host's pools and other installations.
	if identity(r).Role < auth.Admin {
		s.writeJSON(w, http.StatusForbidden, map[string]string{"error": "machine archives are for administrators"})
		return nil, false
	}
	return a, true
}

// startedWriter knows whether an answer has begun, and names the download when it does.
type startedWriter struct {
	w       http.ResponseWriter
	name    string
	started bool
}

func (s *startedWriter) Write(p []byte) (int, error) {
	if !s.started {
		s.started = true
		h := s.w.Header()
		h.Set("Content-Type", "application/zstd")
		h.Set("Content-Disposition", fmt.Sprintf("attachment; filename=%q", s.name+archive.Ext))
		h.Set("Cache-Control", "no-store")
	}
	return s.w.Write(p)
}

// downloadArchive streams a machine as a file, without a copy on this host.
func (s *Server) downloadArchive(w http.ResponseWriter, r *http.Request) {
	a, ok := s.archiver(w, r)
	if !ok {
		return
	}
	name, _, err := a.NetworksOf(r.PathValue("uuid"))
	if err != nil {
		s.writeError(w, err)
		return
	}
	out := &startedWriter{w: w, name: name}
	err = a.ExportMachine(r.Context(), r.PathValue("uuid"), out, func(string) {})
	id := identity(r)
	e := activity.Entry{User: id.Name, Token: id.Token, Remote: r.RemoteAddr, Method: r.Method, Path: r.URL.Path, Status: http.StatusOK, Detail: "machine " + name + " downloaded"}
	if err != nil {
		e.Status, e.Error, e.Detail = http.StatusInternalServerError, err.Error(), ""
	}
	s.record(e)
	switch {
	case err == nil:
	case !out.started:
		s.writeError(w, err)
	default:
		s.log.Warn("export", "domain", name, "err", err)
		panic(http.ErrAbortHandler) // the browser must not take the rest for a whole file
	}
}

// exportArchive writes the file into a pool, as a job.
func (s *Server) exportArchive(w http.ResponseWriter, r *http.Request) {
	a, ok := s.archiver(w, r)
	if !ok {
		return
	}
	var b struct {
		Pool string `json:"pool"`
	}
	if !s.decode(w, r, &b) {
		return
	}
	uuid := r.PathValue("uuid")
	name, _, err := a.NetworksOf(uuid)
	if err != nil {
		s.writeError(w, err)
		return
	}
	if b.Pool == "" {
		s.writeError(w, &virt.InvalidError{Message: "Say which storage pool the file goes to."})
		return
	}
	s.writeJSON(w, http.StatusAccepted, s.jobs.Start("export", "Export "+name, func(ctx context.Context, report func(string)) (string, error) {
		return a.ExportToPool(ctx, uuid, b.Pool, report)
	}))
}

// ArchiveTargets is what this host offers a machine that comes in.
type ArchiveTargets struct {
	Host     string        `json:"host"`
	Pools    []ArchivePool `json:"pools"`
	Networks []string      `json:"networks"` // network:<name>, bridge:<name>
	Machines []string      `json:"machines"` // names that are taken
	// Archives are the archives in this host's pools.
	Archives []ArchiveFile `json:"archives"`
}

// ArchivePool is a pool a machine can be imported into.
type ArchivePool struct {
	Name           string `json:"name"`
	AvailableBytes uint64 `json:"availableBytes"`
	Files          bool   `json:"files"` // it can also hold archives
}

// ArchiveFile is an archive in a pool.
type ArchiveFile struct {
	Pool      string `json:"pool"`
	Volume    string `json:"volume"`
	SizeBytes uint64 `json:"sizeBytes"`
}

func (s *Server) listArchives(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.archiver(w, r); !ok {
		return
	}
	pools, err := s.backend.ListPools()
	if err != nil {
		s.writeError(w, err)
		return
	}
	out := ArchiveTargets{Host: s.hostName, Pools: []ArchivePool{}, Networks: []string{}, Machines: []string{}, Archives: []ArchiveFile{}}
	for _, p := range pools {
		if !p.Active || !filePool(p.Type) && p.Type != "logical" && p.Type != "zfs" {
			continue
		}
		out.Pools = append(out.Pools, ArchivePool{p.Name, p.AvailableBytes, filePool(p.Type)})
		if !filePool(p.Type) {
			continue
		}
		vols, _ := s.backend.ListVolumes(p.Name)
		for _, v := range vols {
			if strings.HasSuffix(v.Name, archive.Ext) && !v.Writing {
				out.Archives = append(out.Archives, ArchiveFile{p.Name, v.Name, cmp.Or(v.AllocationBytes, v.CapacityBytes)})
			}
		}
	}
	nets, _ := s.backend.ListNetworks()
	for _, n := range nets {
		if n.Active {
			out.Networks = append(out.Networks, "network:"+n.Name)
		}
	}
	if s.hostinfo != nil {
		ifs := s.hostinfo.Interfaces(func(string) []string { return nil })
		for _, i := range ifs {
			if i.Kind == "bridge" && !strings.HasPrefix(i.Name, "virbr") {
				out.Networks = append(out.Networks, "bridge:"+i.Name)
			}
		}
	}
	doms, _ := s.backend.ListDomains()
	for _, d := range doms {
		out.Machines = append(out.Machines, d.Name)
	}
	s.writeJSON(w, http.StatusOK, out)
}

// archiveSource is an archive that is not in the request itself.
type archiveSource struct {
	Pool   string `json:"pool"`
	Volume string `json:"volume"`
	URL    string `json:"url"`
}

func (a archiveSource) open(ctx context.Context, from Archiver) (io.ReadCloser, error) {
	if a.URL == "" {
		return from.OpenArchive(a.Pool, a.Volume)
	}
	if !downloadURL.MatchString(a.URL) {
		return nil, &virt.InvalidError{Message: "Give an http:// or https:// address."}
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, a.URL, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", "VirtoMir")
	resp, err := downloadClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("download: %w", err)
	}
	if resp.StatusCode != http.StatusOK {
		_ = resp.Body.Close()
		return nil, &virt.InvalidError{Message: "The server answered " + resp.Status + "."}
	}
	return resp.Body, nil
}

func isJSON(r *http.Request) bool {
	return strings.HasPrefix(r.Header.Get("Content-Type"), "application/json")
}

// checkArchive says what an archive holds and what this host lacks for it. The body is the
// start of the file (1 MiB is plenty), or JSON that names it.
func (s *Server) checkArchive(w http.ResponseWriter, r *http.Request) {
	a, ok := s.archiver(w, r)
	if !ok {
		return
	}
	in := io.Reader(r.Body)
	if isJSON(r) {
		var src archiveSource
		if !s.decode(w, r, &src) {
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), time.Minute)
		defer cancel()
		f, err := src.open(ctx, a)
		if err != nil {
			s.writeError(w, err)
			return
		}
		defer f.Close()
		in = f
	}
	c, err := a.CheckArchive(io.LimitReader(in, 4<<20))
	if err != nil {
		s.writeError(w, err)
		return
	}
	s.writeJSON(w, http.StatusOK, c)
}

// importArchive makes a machine from an archive: from the request's body as it arrives, with
// ?options= as JSON, or from JSON that names a file in a pool or an address, as a job
// (its result: the UUID, then in a second line what did not come along).
func (s *Server) importArchive(w http.ResponseWriter, r *http.Request) {
	a, ok := s.archiver(w, r)
	if !ok {
		return
	}
	if isJSON(r) {
		var b struct {
			archiveSource
			Options virt.ArchiveImport `json:"options"`
		}
		if !s.decode(w, r, &b) {
			return
		}
		if b.URL == "" && (b.Pool == "" || b.Volume == "") {
			s.writeError(w, &virt.InvalidError{Message: "Name the archive: a file in a pool, or an address."})
			return
		}
		title := cmp.Or(b.Options.Name, b.Volume, "a machine")
		s.writeJSON(w, http.StatusAccepted, s.jobs.Start("import", "Import "+title, func(ctx context.Context, report func(string)) (string, error) {
			f, err := b.open(ctx, a)
			if err != nil {
				return "", err
			}
			defer f.Close()
			res, err := a.ImportArchive(ctx, f, b.Options, report)
			if err != nil {
				return "", err
			}
			s.recordOwner(r, res.UUID)
			s.live.Refresh()
			return strings.TrimSpace(res.UUID + "\n" + strings.Join(res.Notes, " ")), nil
		}))
		return
	}
	var o virt.ArchiveImport
	dec := json.NewDecoder(strings.NewReader(cmp.Or(r.URL.Query().Get("options"), "{}")))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&o); err != nil {
		s.writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid options: " + err.Error()})
		return
	}
	res, err := a.ImportArchive(r.Context(), r.Body, o, func(string) {})
	if err != nil {
		// The sender is still sending: say why it stops, and read a little on so that the
		// answer reaches it before the connection breaks.
		rc := http.NewResponseController(w)
		_ = rc.EnableFullDuplex()
		w.Header().Set("Connection", "close")
		s.writeError(w, err)
		_ = rc.Flush()
		_ = rc.SetReadDeadline(time.Now().Add(3 * time.Second))
		_, _ = io.CopyN(io.Discard, r.Body, 64<<20)
		return
	}
	s.recordOwner(r, res.UUID)
	s.done(w, http.StatusCreated, res)
}

// ---- Other installations ---------------------------------------------------------------------

func (s *Server) remoteStore(w http.ResponseWriter, r *http.Request) (*remotes.Store, bool) {
	if s.remotes == nil {
		s.writeJSON(w, http.StatusNotImplemented, map[string]string{"error": "other installations are not available on this host"})
		return nil, false
	}
	return s.remotes, true
}

func (s *Server) remoteError(w http.ResponseWriter, err error) {
	var u *remotes.Untrusted
	switch {
	case errors.Is(err, remotes.ErrInvalid):
		s.writeJSON(w, http.StatusUnprocessableEntity, map[string]string{"error": err.Error()})
	case errors.As(err, &u):
		s.writeJSON(w, http.StatusConflict, map[string]string{"error": err.Error(), "fingerprint": u.Fingerprint})
	default:
		s.writeJSON(w, http.StatusBadGateway, map[string]string{"error": err.Error()})
	}
}

func (s *Server) listRemotes(w http.ResponseWriter, r *http.Request) {
	if st, ok := s.remoteStore(w, r); ok {
		s.writeJSON(w, http.StatusOK, map[string]any{"remotes": st.List()})
	}
}

// targetsOf asks another installation what it has for a machine. It also proves that the
// address, the certificate and the token are right.
func targetsOf(ctx context.Context, rem remotes.Remote) (ArchiveTargets, error) {
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	var t ArchiveTargets
	err := rem.Do(ctx, http.MethodGet, "/api/v1/archives", "", nil, &t)
	if err == nil && t.Host == "" && t.Pools == nil {
		err = fmt.Errorf("%s did not answer like a VirtoMir", rem.Name)
	}
	return t, err
}

// putRemote saves an installation once it has answered. A certificate nobody vouches for is
// answered with its fingerprint, for a person to compare and send back.
func (s *Server) putRemote(w http.ResponseWriter, r *http.Request) {
	st, ok := s.remoteStore(w, r)
	if !ok {
		return
	}
	var rem remotes.Remote
	if !s.decode(w, r, &rem) {
		return
	}
	rem, err := st.Complete(rem)
	if err != nil {
		s.remoteError(w, err)
		return
	}
	t, err := targetsOf(r.Context(), rem)
	if err != nil {
		s.remoteError(w, err)
		return
	}
	if err := st.Put(rem); err != nil {
		s.writeError(w, err)
		return
	}
	s.writeJSON(w, http.StatusOK, map[string]any{"remotes": st.List(), "targets": t})
}

func (s *Server) deleteRemote(w http.ResponseWriter, r *http.Request) {
	st, ok := s.remoteStore(w, r)
	if !ok {
		return
	}
	found, err := st.Delete(r.PathValue("name"))
	switch {
	case err != nil:
		s.writeError(w, err)
	case !found:
		s.writeJSON(w, http.StatusNotFound, map[string]string{"error": "no such installation"})
	default:
		w.WriteHeader(http.StatusNoContent)
	}
}

func (s *Server) remote(w http.ResponseWriter, r *http.Request, name string) (remotes.Remote, bool) {
	st, ok := s.remoteStore(w, r)
	if !ok {
		return remotes.Remote{}, false
	}
	rem, ok := st.Get(name)
	if !ok {
		s.writeJSON(w, http.StatusNotFound, map[string]string{"error": "no such installation"})
	}
	return rem, ok
}

// remoteTargets is what another installation offers; with ?machine= also what the machine
// needs and the other side lacks.
func (s *Server) remoteTargets(w http.ResponseWriter, r *http.Request) {
	a, ok := s.archiver(w, r)
	if !ok {
		return
	}
	rem, ok := s.remote(w, r, r.PathValue("name"))
	if !ok {
		return
	}
	t, err := targetsOf(r.Context(), rem)
	if err != nil {
		s.remoteError(w, err)
		return
	}
	out := map[string]any{"targets": t}
	if m := r.URL.Query().Get("machine"); m != "" {
		name, nets, err := a.NetworksOf(m)
		if err != nil {
			s.writeError(w, err)
			return
		}
		missing := []string{}
		for _, n := range nets {
			if !slices.Contains(t.Networks, n) {
				missing = append(missing, n)
			}
		}
		out["networks"], out["missing"], out["nameTaken"] = nets, missing, slices.Contains(t.Machines, name)
	}
	s.writeJSON(w, http.StatusOK, out)
}

// copyToRemote streams a machine to another installation, as a job: neither side writes a
// file in between. The machine here is only read.
func (s *Server) copyToRemote(w http.ResponseWriter, r *http.Request) {
	a, ok := s.archiver(w, r)
	if !ok {
		return
	}
	var b struct {
		Remote  string             `json:"remote"`
		Options virt.ArchiveImport `json:"options"`
	}
	if !s.decode(w, r, &b) {
		return
	}
	rem, ok := s.remote(w, r, b.Remote)
	if !ok {
		return
	}
	uuid := r.PathValue("uuid")
	name, nets, err := a.NetworksOf(uuid)
	if err != nil {
		s.writeError(w, err)
		return
	}
	if b.Options.Name == "" {
		b.Options.Name = name
	}
	// What the other side would refuse is said now, not after the first gigabytes.
	t, err := targetsOf(r.Context(), rem)
	if err != nil {
		s.remoteError(w, err)
		return
	}
	switch {
	case slices.Contains(t.Machines, b.Options.Name):
		err = &virt.OperationError{Message: rem.Name + " already has a machine named " + b.Options.Name + ". Give the copy another name."}
	case !slices.ContainsFunc(t.Pools, func(p ArchivePool) bool { return p.Name == b.Options.Pool }):
		err = &virt.InvalidError{Message: "Pick a storage pool of " + rem.Name + "."}
	}
	for _, n := range nets {
		to, chosen := b.Options.Networks[n]
		if !chosen {
			to = n
		}
		if err == nil && to != "none" && !slices.Contains(t.Networks, to) {
			err = &virt.InvalidError{Message: rem.Name + " does not have " + to + ". Say which network or bridge to use there instead (or none)."}
		}
	}
	if err != nil {
		s.writeError(w, err)
		return
	}
	opts, err := json.Marshal(b.Options)
	if err != nil {
		s.writeError(w, err)
		return
	}
	s.writeJSON(w, http.StatusAccepted, s.jobs.Start("copy", "Copy "+name+" to "+rem.Name, func(ctx context.Context, report func(string)) (string, error) {
		pr, pw := io.Pipe()
		exported := make(chan error, 1)
		go func() {
			err := a.ExportMachine(ctx, uuid, pw, report)
			_ = pw.CloseWithError(err) // nil: the end of the file
			exported <- err
		}()
		var res virt.ArchiveResult
		err := rem.Do(ctx, http.MethodPost, "/api/v1/domains/import-archive?options="+url.QueryEscape(string(opts)), "application/zstd", pr, &res)
		stopped := errors.New("the other side stopped reading")
		_ = pr.CloseWithError(stopped)
		if exportErr := <-exported; exportErr != nil && !errors.Is(exportErr, stopped) && !errors.Is(exportErr, io.ErrClosedPipe) {
			return "", exportErr // what went wrong here is why the other side got half a file
		}
		if err != nil {
			return "", err
		}
		msg := res.Name + " is on " + rem.Name + "."
		if len(res.Notes) > 0 {
			msg += " " + strings.Join(res.Notes, " ")
		}
		return msg, nil
	}))
}
