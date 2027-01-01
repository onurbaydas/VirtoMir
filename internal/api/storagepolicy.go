package api

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/onurbaydas/virtomir/internal/atomicfile"
	"github.com/onurbaydas/virtomir/internal/cluster"
	"github.com/onurbaydas/virtomir/internal/diskkeys"
	"github.com/onurbaydas/virtomir/internal/sharedstore"
	"github.com/onurbaydas/virtomir/internal/storagepolicy"
	"github.com/onurbaydas/virtomir/internal/virt"
)

// Storage rules (what machines' disks must be like, moves between tiers, temporary limits for
// a disk that slows others down) and encrypted disks with their keys. Rules are for everybody
// to read and admins to change; everything about keys is for admins.

// diskCrypter is the backend side of encrypted disks.
type diskCrypter interface {
	CryptDisk(ctx context.Context, uuid, target, pool, keyID string, report func(string)) (virt.OldDisk, error)
	RestoreDiskImage(uuid, target string, old virt.OldDisk) error
	RemoveOldImage(file string) error
	RekeyDisk(ctx context.Context, uuid, target string, old, next []byte) (touched bool, err error)
	LoadDiskKey(ctx context.Context, id string) error
	DropIdleDiskKeys(keep map[string]bool) error
	BackupKeys(dir virt.BackupDir, id string) ([]string, error)
}

// oldImage is what a disk was before it was encrypted or decrypted. It can be deleted once the
// machine has run from the new image.
type oldImage struct {
	virt.OldDisk
	Machine string    `json:"machine"`
	Target  string    `json:"target"`
	Made    time.Time `json:"made"`
	Started bool      `json:"started"`
}

// StorageRules keeps the rules, the disk keys and what belongs to them.
type StorageRules struct {
	Policy *storagepolicy.Service
	Keys   *diskkeys.Store

	s    *Server
	log  *slog.Logger
	path string
	mu   sync.Mutex
	olds []oldImage
}

// OpenStorageRules reads what is kept in stateDir. It also makes the key store the one virt
// asks for the keys of encrypted disks.
func OpenStorageRules(stateDir string, host storagepolicy.Host, hist storagepolicy.History, log *slog.Logger) (*StorageRules, error) {
	p, err := storagepolicy.Open(filepath.Join(stateDir, "storagerules"), host, hist, log)
	if p == nil {
		return nil, err
	}
	k, kerr := diskkeys.Open(filepath.Join(stateDir, "diskkeys.sealed"))
	a := &StorageRules{Policy: p, Keys: k, log: log, path: filepath.Join(stateDir, "disk-old-images.json")}
	virt.DiskKeys = k
	raw, rerr := os.ReadFile(a.path)
	if rerr == nil {
		if rerr = json.Unmarshal(raw, &a.olds); rerr != nil {
			rerr = atomicfile.Quarantine(a.path, rerr)
		}
	} else if errors.Is(rerr, os.ErrNotExist) {
		rerr = nil
	}
	return a, errors.Join(err, kerr, rerr)
}

func (a *StorageRules) changeOlds(fn func([]oldImage) []oldImage) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	next := fn(slices.Clone(a.olds))
	raw, err := json.MarshalIndent(next, "", "  ")
	if err == nil {
		err = atomicfile.Write(a.path, raw, 0o600)
	}
	if err == nil {
		a.olds = next
	}
	return err
}

func (a *StorageRules) old(machine, target string) (oldImage, bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	i := slices.IndexFunc(a.olds, func(o oldImage) bool { return strings.EqualFold(o.Machine, machine) && o.Target == target })
	if i < 0 {
		return oldImage{}, false
	}
	return a.olds[i], true
}

func isOld(machine, target string) func(oldImage) bool {
	return func(o oldImage) bool { return strings.EqualFold(o.Machine, machine) && o.Target == target }
}

// attach connects it to the server; called once by NewServer.
func (a *StorageRules) attach(s *Server) {
	a.s = s
	if s.storageEff != nil {
		a.Policy.Tiers = s.storageEff.Tiers
	}
	if m, ok := s.backend.(DiskMover); ok {
		a.Policy.StartMove = func(mv storagepolicy.Move, done func(error)) {
			s.jobs.Start("disk-move", "Move "+mv.Name+" "+mv.Target+" to "+mv.To, func(ctx context.Context, report func(string)) (string, error) {
				err := m.MoveDisk(ctx, mv.Machine, mv.Target, mv.To, report)
				done(err)
				s.live.Refresh()
				return mv.To, err
			})
		}
	}
}

// Run watches until ctx ends.
func (a *StorageRules) Run(ctx context.Context) {
	go a.Policy.Run(ctx)
	a.startMissed(ctx)
	t := time.NewTicker(time.Minute)
	defer t.Stop()
	for n := 1; ; n++ {
		a.tidy(ctx)
		if n%360 == 0 {
			if err := a.Keys.Renew(ctx); err != nil {
				a.log.Warn("keep the sign-in of a key service alive", "err", err)
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// tidy takes the keys of machines that are off out of libvirt, keeps the names of the keys
// current and notes which machines ran from their new image.
func (a *StorageRules) tidy(ctx context.Context) {
	c, ok := a.s.backend.(diskCrypter)
	if !ok {
		return
	}
	a.syncKeys(ctx)
	if len(a.Keys.List()) == 0 {
		return
	}
	places, err := a.Policy.Places(true)
	if err != nil {
		return
	}
	keep := map[string]bool{}
	var started []oldImage
	for _, p := range places {
		if p.KeyID != "" {
			_ = a.Keys.Rename(p.KeyID, p.Machine, p.Name, p.Target)
		}
		if !p.Running {
			continue
		}
		keep[p.KeyID] = true
		if o, ok := a.old(p.Machine, p.Target); ok && !o.Started && p.Path == o.New {
			started = append(started, o)
		}
	}
	if len(started) > 0 {
		_ = a.changeOlds(func(l []oldImage) []oldImage {
			for i := range l {
				l[i].Started = l[i].Started || slices.ContainsFunc(started, func(o oldImage) bool { return o.New == l[i].New })
			}
			return l
		})
	}
	if err := c.DropIdleDiskKeys(keep); err != nil {
		a.log.Debug("unused disk keys", "err", err)
	}
}

// startMissed starts encrypted machines that should start with the host: libvirt tried before
// their keys were here.
func (a *StorageRules) startMissed(ctx context.Context) {
	raw, _ := os.ReadFile("/proc/uptime")
	up, _, _ := strings.Cut(string(raw), " ")
	if sec, err := strconv.ParseFloat(up, 64); err != nil || sec > 900 || len(a.Keys.List()) == 0 {
		return
	}
	todo := map[string]bool{}
	first := true
	for try := 0; try < 20 && (first || len(todo) > 0); try++ {
		places, err := a.Policy.Places(true)
		doms, derr := a.s.backend.ListDomains()
		if err == nil && derr == nil {
			auto := map[string]virt.Domain{}
			for _, d := range doms {
				auto[strings.ToLower(d.UUID)] = d
			}
			for _, p := range places {
				d := auto[strings.ToLower(p.Machine)]
				if _, ours := a.Keys.Info(p.KeyID); !ours || p.KeyID == "" {
					continue
				}
				if first && d.Autostart && d.State == virt.StateShutoff {
					todo[p.Machine] = true
				}
			}
			first = false
			for id := range todo {
				if err := a.s.backend.DomainAction(id, virt.ActionStart); err != nil {
					a.log.Warn("start an encrypted machine with the host", "machine", id, "err", err)
					continue
				}
				delete(todo, id)
			}
		}
		if first || len(todo) > 0 {
			select {
			case <-ctx.Done():
				return
			case <-time.After(30 * time.Second):
			}
		}
	}
}

// syncKeys takes over newer keys from the other members; only a digest travels when nothing
// changed.
func (a *StorageRules) syncKeys(ctx context.Context) {
	s := a.s
	if s.cluster == nil || !s.cluster.Clustered() {
		return
	}
	members, _ := s.cluster.Members()
	for _, n := range members {
		if n.ID == s.cluster.SelfID() {
			continue
		}
		c, cancel := context.WithTimeout(ctx, 5*time.Second)
		var b keysAnswer
		err := s.peer(n).Call(c, http.MethodGet, "/api/v1/cluster/peer/disk-keys?have="+a.Keys.Digest(), nil, &b)
		cancel()
		if err != nil || b.Same {
			continue
		}
		if _, err := a.Keys.Merge(b.Bundle); err != nil {
			s.log.Warn("disk keys of a member", "member", n.Name, "err", err)
		}
	}
}

// keysAnswer is what members tell each other about keys.
type keysAnswer struct {
	Same bool `json:"same,omitempty"`
	diskkeys.Bundle
}

// sendKeys gives the host a machine moves to the keys of its disks, before its definition or its
// memory goes there. With load, they go into that host's libvirt at once.
func (a *StorageRules) sendKeys(ctx context.Context, p *cluster.Peer, uuid string, load bool) error {
	if a == nil {
		return nil
	}
	places, err := a.Policy.Places(true)
	if err != nil {
		return err
	}
	ids := []string{}
	for _, d := range places {
		if _, ours := a.Keys.Info(d.KeyID); ours && strings.EqualFold(d.Machine, uuid) {
			ids = append(ids, d.KeyID)
		}
	}
	if len(ids) == 0 {
		return nil
	}
	body := keysMessage{Bundle: a.Keys.Bundle(), Need: ids, Load: load}
	if err := a.s.peer(p.Node).Call(ctx, http.MethodPost, "/api/v1/cluster/peer/disk-keys", body, nil); err != nil {
		return fmt.Errorf("its disks are encrypted, and %s could not take the keys: %w", p.Node.Name, err)
	}
	return nil
}

// encrypted says whether a machine of this host has a disk VirtoMir encrypted.
func (a *StorageRules) encrypted(uuid string) bool {
	if a == nil {
		return false
	}
	places, err := a.Policy.Places(true)
	return err != nil && len(a.Keys.List()) > 0 || slices.ContainsFunc(places, func(d virt.DiskPlace) bool {
		return d.KeyID != "" && strings.EqualFold(d.Machine, uuid)
	})
}

type keysMessage struct {
	diskkeys.Bundle
	Need []string `json:"need"`
	Load bool     `json:"load"`
}

func (a *StorageRules) peerKeys(w http.ResponseWriter, r *http.Request) {
	if a.s.notPeer(w, r) {
		return
	}
	if r.URL.Query().Get("have") == a.Keys.Digest() {
		a.s.writeJSON(w, http.StatusOK, keysAnswer{Same: true})
		return
	}
	a.s.writeJSON(w, http.StatusOK, keysAnswer{Bundle: a.Keys.Bundle()})
}

func (a *StorageRules) takePeerKeys(w http.ResponseWriter, r *http.Request) {
	var b keysMessage
	if a.s.notPeer(w, r) || !a.s.decode(w, r, &b) {
		return
	}
	if _, err := a.Keys.Merge(b.Bundle); err != nil {
		a.fail(w, err)
		return
	}
	for _, id := range b.Need {
		// Reading it proves that this host reaches the key service too.
		if _, err := a.Keys.DiskKey(r.Context(), id); err != nil {
			a.fail(w, err)
			return
		}
		if c, ok := a.s.backend.(diskCrypter); ok && b.Load {
			if err := c.LoadDiskKey(r.Context(), id); err != nil {
				a.fail(w, err)
				return
			}
		}
	}
	w.WriteHeader(http.StatusNoContent)
}

// routes: the lowest role each needs is in requiredRole (access.go).
func (a *StorageRules) routes(mux *routeMux) {
	mux.HandleFunc("GET /api/v1/storage/rules", a.getStorageRules)                       // viewer
	mux.HandleFunc("POST /api/v1/storage/rules", a.saveStorageRule)                      // admin, as all below
	mux.HandleFunc("PUT /api/v1/storage/rules/{id}", a.saveStorageRule)                  //
	mux.HandleFunc("DELETE /api/v1/storage/rules/{id}", a.deleteStorageRule)             //
	mux.HandleFunc("PUT /api/v1/storage/rules-assigned", a.assignStorageRule)            //
	mux.HandleFunc("PUT /api/v1/storage/rules-settings", a.setStorageAutomation)         //
	mux.HandleFunc("POST /api/v1/storage/rules-fix", a.fixStorageRule)                   //
	mux.HandleFunc("POST /api/v1/storage/rules-move", a.moveByLoad)                      //
	mux.HandleFunc("DELETE /api/v1/storage/rules-limits/{uuid}/{target}", a.releaseDisk) //

	mux.HandleFunc("GET /api/v1/disk-keys", a.listDiskKeys)
	mux.HandleFunc("GET /api/v1/disk-keys/backups", a.backupKeys)
	mux.HandleFunc("POST /api/v1/disk-keys/export", a.exportDiskKeys)
	mux.HandleFunc("POST /api/v1/disk-keys/import", a.importDiskKeys)
	mux.HandleFunc("POST /api/v1/disk-keys/services", a.saveKeyService)
	mux.HandleFunc("PUT /api/v1/disk-keys/services/{id}", a.saveKeyService)
	mux.HandleFunc("DELETE /api/v1/disk-keys/services/{id}", a.deleteKeyService)
	mux.HandleFunc("POST /api/v1/disk-keys/services/{id}/test", a.testKeyService)
	mux.HandleFunc("POST /api/v1/disk-keys/services/{id}/rewrap", a.rewrapKeyService)
	mux.HandleFunc("PUT /api/v1/disk-keys/keys/{id}", a.changeDiskKey)
	mux.HandleFunc("POST /api/v1/disk-keys/keys/{id}/renew", a.renewDiskKey)
	mux.HandleFunc("POST /api/v1/disk-keys/keys/{id}/drop-old", a.dropOldDiskKeys)
	mux.HandleFunc("POST /api/v1/disk-keys/keys/{id}/destroy", a.destroyDiskKey)
	mux.HandleFunc("GET /api/v1/cluster/peer/disk-keys", a.peerKeys)
	mux.HandleFunc("POST /api/v1/cluster/peer/disk-keys", a.takePeerKeys)

	mux.HandleFunc("GET /api/v1/domains/{uuid}/encryption", a.machineEncryption) // viewer
	mux.HandleFunc("POST /api/v1/domains/{uuid}/encryption", a.cryptMachineDisk)
	mux.HandleFunc("POST /api/v1/domains/{uuid}/encryption/{target}/undo", a.undoCrypt)
	mux.HandleFunc("DELETE /api/v1/domains/{uuid}/encryption/{target}/old", a.deleteOldImage)
}

// fail answers an error of the key store with a status that fits it.
func (a *StorageRules) fail(w http.ResponseWriter, err error) {
	var away *diskkeys.AwayError
	var no *diskkeys.Refusal
	switch {
	case errors.As(err, &away):
		err = &httpError{http.StatusServiceUnavailable, err.Error()}
	case errors.As(err, &no):
		err = &httpError{http.StatusConflict, err.Error()}
	}
	a.s.writeError(w, err)
}

func (a *StorageRules) crypter(w http.ResponseWriter) (diskCrypter, bool) {
	c, ok := a.s.backend.(diskCrypter)
	if !ok {
		a.s.writeJSON(w, http.StatusNotImplemented, map[string]string{"error": "encrypted disks are not available on this host"})
	}
	return c, ok
}

// StorageRulesView is everything the Storage rules page shows.
type StorageRulesView struct {
	Rules       []storagepolicy.Rule       `json:"rules"`
	Assignments []storagepolicy.Assignment `json:"assignments"`
	Settings    storagepolicy.Settings     `json:"settings"`
	Pools       []storagepolicy.PoolFacts  `json:"pools"`
	Disks       []virt.DiskPlace           `json:"disks"`
	Verdicts    []storagepolicy.Verdict    `json:"verdicts"`
	Moves       []storagepolicy.Move       `json:"moves"`
	Limits      []storagepolicy.Cap        `json:"limits"`
	Events      []storagepolicy.Event      `json:"events"`
}

func (a *StorageRules) getStorageRules(w http.ResponseWriter, _ *http.Request) {
	p := a.Policy
	v := StorageRulesView{Rules: p.Rules.List(), Assignments: p.As.List(), Settings: p.Settings(), Limits: p.Caps(), Events: p.Events()}
	var err error
	if v.Verdicts, err = p.Verdicts(); err == nil {
		if v.Disks, err = p.Places(false); err == nil {
			if v.Pools, err = p.Pools(); err == nil {
				v.Moves, err = p.Moves(time.Now())
			}
		}
	}
	if err != nil {
		a.fail(w, err)
		return
	}
	a.s.writeJSON(w, http.StatusOK, v)
}

func (a *StorageRules) saveStorageRule(w http.ResponseWriter, r *http.Request) {
	var b storagepolicy.Rule
	if !a.s.decode(w, r, &b) {
		return
	}
	err := b.Check()
	if id := r.PathValue("id"); err == nil && id != "" {
		b.ID = id
		if err = a.Policy.Rules.Update(b); errors.Is(err, sharedstore.ErrNotFound) && r.URL.Query().Get("local") != "" {
			err = a.Policy.Rules.Create(b) // a new rule, copied here by the member it was made on
		}
	} else if err == nil {
		b.ID = newRuleID()
		err = a.Policy.Rules.Create(b)
	}
	if err != nil {
		a.fail(w, err)
		return
	}
	a.s.replicateToMembers(r, http.MethodPut, "/api/v1/storage/rules/"+b.ID, b)
	a.s.writeJSON(w, http.StatusOK, b)
}

func newRuleID() string { return "r" + strconv.FormatInt(time.Now().UnixNano(), 36) }

func (a *StorageRules) deleteStorageRule(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	for _, x := range a.Policy.As.List() {
		if x.Rule == id {
			if err := a.Policy.As.Delete(x.Key()); err != nil {
				a.fail(w, err)
				return
			}
		}
	}
	if err := a.Policy.Rules.Delete(id); err != nil {
		a.fail(w, err)
		return
	}
	a.s.replicateToMembers(r, http.MethodDelete, "/api/v1/storage/rules/"+id, nil)
	w.WriteHeader(http.StatusNoContent)
}

func (a *StorageRules) assignStorageRule(w http.ResponseWriter, r *http.Request) {
	var b storagepolicy.Assignment
	if !a.s.decode(w, r, &b) {
		return
	}
	local := r.URL.Query().Get("local") != ""
	if !local { // on another member the machine is not known
		places, err := a.Policy.Places(true)
		if err != nil {
			a.fail(w, err)
			return
		}
		if !slices.ContainsFunc(places, func(d virt.DiskPlace) bool {
			return strings.EqualFold(d.Machine, b.Machine) && (b.Target == "" || d.Target == b.Target)
		}) {
			a.fail(w, fmt.Errorf("%w: this host has no such disk", virt.ErrNotFound))
			return
		}
	}
	b.Machine = strings.ToLower(b.Machine)
	var err error
	_, have := a.Policy.As.Get(b.Key())
	_, known := a.Policy.Rules.Get(b.Rule)
	switch {
	case b.Rule == "" && !have:
	case b.Rule == "":
		err = a.Policy.As.Delete(b.Key())
	case !known:
		err = fmt.Errorf("%w: no storage rule %s", sharedstore.ErrNotFound, b.Rule)
	case have:
		err = a.Policy.As.Update(b)
	default:
		err = a.Policy.As.Create(b)
	}
	if err != nil {
		a.fail(w, err)
		return
	}
	a.s.replicateToMembers(r, http.MethodPut, "/api/v1/storage/rules-assigned", b)
	w.WriteHeader(http.StatusNoContent)
}

func (a *StorageRules) setStorageAutomation(w http.ResponseWriter, r *http.Request) {
	var b storagepolicy.Settings
	if !a.s.decode(w, r, &b) {
		return
	}
	if err := a.Policy.SetSettings(b); err != nil {
		a.fail(w, err)
		return
	}
	a.s.writeJSON(w, http.StatusOK, a.Policy.Settings())
}

// fixStorageRule makes the correction the daemon itself worked out; the caller only names it.
func (a *StorageRules) fixStorageRule(w http.ResponseWriter, r *http.Request) {
	var b struct {
		Machine string `json:"machine"`
		Target  string `json:"target"`
		Kind    string `json:"kind"`
	}
	if !a.s.decode(w, r, &b) {
		return
	}
	all, err := a.Policy.Verdicts()
	if err != nil {
		a.fail(w, err)
		return
	}
	for _, v := range all {
		if !strings.EqualFold(v.Machine, b.Machine) || v.Target != b.Target {
			continue
		}
		for _, x := range v.Violations {
			if x.Kind != b.Kind || x.Fix == nil {
				continue
			}
			switch x.Fix.Action {
			case "move":
				if m, ok := a.s.backend.(DiskMover); ok {
					a.Policy.MarkMoved(v.Machine, v.Target)
					a.s.startDiskMove(w, r, m, v.Machine, v.Target, x.Fix.Pool)
					return
				}
			case "limit":
				if err := a.s.backend.SetDiskQoS(v.Machine, v.Target, *x.Fix.Limit); err != nil {
					a.fail(w, err)
					return
				}
				a.s.done(w, http.StatusNoContent, nil)
				return
			case "encrypt":
				a.fail(w, &httpError{http.StatusUnprocessableEntity, "encrypt it from the machine's page, where the key service is chosen"})
				return
			}
		}
	}
	a.fail(w, &httpError{http.StatusConflict, "there is nothing to correct there any more"})
}

func (a *StorageRules) moveByLoad(w http.ResponseWriter, r *http.Request) {
	var b struct {
		Machine string `json:"machine"`
		Target  string `json:"target"`
	}
	if !a.s.decode(w, r, &b) {
		return
	}
	moves, err := a.Policy.Moves(time.Now())
	if err != nil {
		a.fail(w, err)
		return
	}
	i := slices.IndexFunc(moves, func(m storagepolicy.Move) bool {
		return storagepolicy.DiskID(m.Machine, m.Target) == storagepolicy.DiskID(b.Machine, b.Target)
	})
	m, ok := a.s.backend.(DiskMover)
	if i < 0 || !ok {
		a.fail(w, &httpError{http.StatusConflict, "this move is no longer proposed"})
		return
	}
	a.Policy.MarkMoved(b.Machine, b.Target)
	a.s.startDiskMove(w, r, m, moves[i].Machine, moves[i].Target, moves[i].To)
}

func (a *StorageRules) releaseDisk(w http.ResponseWriter, r *http.Request) {
	if err := a.Policy.Release(r.PathValue("uuid"), r.PathValue("target")); err != nil {
		a.fail(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (a *StorageRules) listDiskKeys(w http.ResponseWriter, _ *http.Request) {
	a.s.writeJSON(w, http.StatusOK, map[string]any{"keys": a.Keys.List(), "services": a.Keys.Services()})
}

// BackupKeyState says whether an encrypted machine's backup can still be read.
type BackupKeyState struct {
	ID      string    `json:"id"`
	Domain  string    `json:"domain"`
	Created time.Time `json:"created"`
	// Missing: a key it needs is destroyed or unknown here. Unsaved: a key it needs was never
	// written into a recovery file, so it is lost with this host.
	Missing bool `json:"missing"`
	Unsaved bool `json:"unsaved"`
}

func (a *StorageRules) backupKeys(w http.ResponseWriter, _ *http.Request) {
	b, dir, ok := a.s.backups(w)
	if !ok {
		return
	}
	c, ok := a.crypter(w)
	if !ok {
		return
	}
	list, err := b.ListBackups(dir, "")
	if err != nil {
		a.fail(w, err)
		return
	}
	out := []BackupKeyState{}
	for _, x := range list {
		ids, err := c.BackupKeys(dir, x.ID)
		if err != nil || len(ids) == 0 {
			continue
		}
		st := BackupKeyState{ID: x.ID, Domain: x.Domain, Created: x.Created}
		for _, id := range ids {
			k, known := a.Keys.Info(id)
			st.Missing = st.Missing || !known || k.State == diskkeys.Destroyed
			st.Unsaved = st.Unsaved || known && k.Exported.IsZero()
		}
		out = append(out, st)
	}
	a.s.writeJSON(w, http.StatusOK, map[string]any{"backups": out})
}

func (a *StorageRules) exportDiskKeys(w http.ResponseWriter, r *http.Request) {
	var b struct {
		Password string   `json:"password"`
		IDs      []string `json:"ids"`
	}
	if !a.s.decode(w, r, &b) {
		return
	}
	f, err := a.Keys.Export(r.Context(), b.Password, b.IDs)
	if err != nil {
		a.fail(w, err)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	a.s.writeJSON(w, http.StatusOK, f)
}

func (a *StorageRules) importDiskKeys(w http.ResponseWriter, r *http.Request) {
	var b struct {
		File     diskkeys.Recovery `json:"file"`
		Password string            `json:"password"`
		Service  string            `json:"service"`
	}
	if !a.s.decode(w, r, &b) {
		return
	}
	n, err := a.Keys.Import(r.Context(), b.File, b.Password, cmp.Or(b.Service, diskkeys.BuiltinID))
	if err != nil {
		a.fail(w, err)
		return
	}
	a.s.writeJSON(w, http.StatusOK, map[string]int{"imported": n})
}

func (a *StorageRules) saveKeyService(w http.ResponseWriter, r *http.Request) {
	var b diskkeys.Service
	if !a.s.decode(w, r, &b) {
		return
	}
	b.ID = r.PathValue("id")
	sv, err := a.Keys.SaveService(r.Context(), b)
	if err != nil {
		a.fail(w, err)
		return
	}
	a.s.writeJSON(w, http.StatusOK, sv)
}

func (a *StorageRules) deleteKeyService(w http.ResponseWriter, r *http.Request) {
	a.answer(w, a.Keys.DeleteService(r.PathValue("id")))
}

func (a *StorageRules) answer(w http.ResponseWriter, err error) {
	if err != nil {
		a.fail(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (a *StorageRules) testKeyService(w http.ResponseWriter, r *http.Request) {
	who, err := a.Keys.Test(r.Context(), r.PathValue("id"))
	if err != nil {
		a.fail(w, err)
		return
	}
	a.s.writeJSON(w, http.StatusOK, map[string]string{"answer": who})
}

func (a *StorageRules) rewrapKeyService(w http.ResponseWriter, r *http.Request) {
	n, err := a.Keys.Rewrap(r.Context(), r.PathValue("id"))
	if err != nil {
		a.fail(w, err)
		return
	}
	a.s.writeJSON(w, http.StatusOK, map[string]int{"keys": n})
}

// changeDiskKey locks or unlocks a key, or keeps it in another service.
func (a *StorageRules) changeDiskKey(w http.ResponseWriter, r *http.Request) {
	var b struct {
		Locked  *bool  `json:"locked"`
		Service string `json:"service"`
	}
	if !a.s.decode(w, r, &b) {
		return
	}
	id := r.PathValue("id")
	var err error
	switch {
	case b.Locked != nil:
		err = a.Keys.Lock(id, *b.Locked)
	case b.Service != "":
		err = a.Keys.Move(r.Context(), id, b.Service)
	default:
		err = &httpError{http.StatusUnprocessableEntity, "say what to change"}
	}
	a.answer(w, err)
}

func (a *StorageRules) renewDiskKey(w http.ResponseWriter, r *http.Request) {
	c, ok := a.crypter(w)
	if !ok {
		return
	}
	k, ok := a.Keys.Info(r.PathValue("id"))
	if !ok {
		a.fail(w, fmt.Errorf("%w: no such key", virt.ErrNotFound))
		return
	}
	disks, running, err := a.disksOf(k.ID)
	switch {
	case err != nil:
	case len(disks) == 0:
		err = &httpError{http.StatusConflict, "no disk on this host uses this key; change it on the host the machine is on"}
	case running != "":
		err = &httpError{http.StatusConflict, "shut " + running + " down first: the key is only changed while the machine is off"}
	}
	if err != nil {
		a.fail(w, err)
		return
	}
	job := a.s.jobs.Start("disk-key", "Change the key of "+k.MachineName+" "+k.Target, func(ctx context.Context, report func(string)) (string, error) {
		report("Writing the new key into the disk's header…")
		return "", a.Keys.Rekey(ctx, k.ID, "", func(old, next []byte) error {
			any := false
			for _, d := range disks { // one that has the new key already is left as it is
				touched, err := c.RekeyDisk(ctx, d.Machine, d.Target, old, next)
				any = any || touched
				if err != nil && !any {
					return &diskkeys.Untouched{Err: err}
				}
				if err != nil {
					return fmt.Errorf("%s: %w", d.Name, err)
				}
			}
			return nil
		})
	})
	a.s.writeJSON(w, http.StatusAccepted, job)
}

// diskOf is the disk on this host a key opens.
func (a *StorageRules) diskOf(keyID string) (virt.DiskPlace, bool, error) {
	places, err := a.Policy.Places(true)
	if err != nil {
		return virt.DiskPlace{}, false, err
	}
	i := slices.IndexFunc(places, func(p virt.DiskPlace) bool { return keyID != "" && p.KeyID == keyID })
	if i < 0 {
		return virt.DiskPlace{}, false, nil
	}
	return places[i], true, nil
}

// disksOf are all disks that open with a key: a machine restored from a backup shares the key
// with the one the backup was taken of. running names one that is on.
func (a *StorageRules) disksOf(keyID string) (disks []virt.DiskPlace, running string, err error) {
	places, err := a.Policy.Places(true)
	for _, p := range places {
		if keyID != "" && p.KeyID == keyID {
			disks = append(disks, p)
			if p.Running {
				running = p.Name
			}
		}
	}
	return disks, running, err
}

func (a *StorageRules) dropOldDiskKeys(w http.ResponseWriter, r *http.Request) {
	a.answer(w, a.Keys.DropOld(r.Context(), r.PathValue("id")))
}

// destroyDiskKey needs the machine's name typed: nothing brings the disk back.
func (a *StorageRules) destroyDiskKey(w http.ResponseWriter, r *http.Request) {
	var b struct {
		Name string `json:"name"`
	}
	if !a.s.decode(w, r, &b) {
		return
	}
	k, ok := a.Keys.Info(r.PathValue("id"))
	disks, running, err := a.disksOf(k.ID)
	other := slices.IndexFunc(disks, func(p virt.DiskPlace) bool { return !strings.EqualFold(p.Machine, k.Machine) })
	switch {
	case err != nil:
		a.fail(w, err)
	case !ok:
		a.fail(w, fmt.Errorf("%w: no such key", virt.ErrNotFound))
	case b.Name != k.MachineName:
		a.fail(w, &httpError{http.StatusUnprocessableEntity, "type the machine's name to destroy the key of its disk"})
	case running != "":
		a.fail(w, &httpError{http.StatusConflict, running + " is running from a disk with this key; shut it down first"})
	case other >= 0:
		a.fail(w, &httpError{http.StatusConflict, disks[other].Name + " uses this key too, as a machine restored from a backup does: its disk would be lost with it. Delete that machine first"})
	default:
		a.answer(w, a.Keys.Destroy(r.Context(), k.ID))
	}
}

// DiskCrypt is one disk on a machine's encryption card.
type DiskCrypt struct {
	virt.DiskPlace
	Key *diskkeys.Info `json:"key,omitempty"`
	Old *oldImage      `json:"old,omitempty"`
}

func (a *StorageRules) machineEncryption(w http.ResponseWriter, r *http.Request) {
	places, err := a.Policy.Places(true)
	if err != nil {
		a.fail(w, err)
		return
	}
	out := []DiskCrypt{}
	for _, p := range places {
		if !strings.EqualFold(p.Machine, r.PathValue("uuid")) {
			continue
		}
		d := DiskCrypt{DiskPlace: p}
		if k, ok := a.Keys.Info(p.KeyID); ok {
			d.Key = &k
		}
		if o, ok := a.old(p.Machine, p.Target); ok {
			d.Old = &o
		}
		out = append(out, d)
	}
	services := []map[string]string{}
	for _, s := range a.Keys.Services() {
		services = append(services, map[string]string{"id": s.ID, "name": s.Name, "kind": s.Kind})
	}
	a.s.writeJSON(w, http.StatusOK, map[string]any{"disks": out, "services": services})
}

func (a *StorageRules) cryptMachineDisk(w http.ResponseWriter, r *http.Request) {
	c, ok := a.crypter(w)
	if !ok {
		return
	}
	var b struct {
		Target  string `json:"target"`
		Encrypt bool   `json:"encrypt"`
		Service string `json:"service"`
	}
	if !a.s.decode(w, r, &b) {
		return
	}
	places, err := a.Policy.Places(true)
	if err != nil {
		a.fail(w, err)
		return
	}
	i := slices.IndexFunc(places, func(p virt.DiskPlace) bool {
		return strings.EqualFold(p.Machine, r.PathValue("uuid")) && p.Target == b.Target
	})
	if i < 0 {
		a.fail(w, fmt.Errorf("%w: no such disk", virt.ErrNotFound))
		return
	}
	p := places[i]
	switch _, old := a.old(p.Machine, p.Target); {
	case p.Running:
		err = &httpError{http.StatusConflict, "shut " + p.Name + " down first: its disk is only rewritten while the machine is off"}
	case (p.KeyID != "") == b.Encrypt:
		err = &httpError{http.StatusConflict, "the disk is like that already"}
	case old:
		err = &httpError{http.StatusConflict, "the image from before the last change is still kept; delete it or go back to it first"}
	}
	if err != nil {
		a.fail(w, err)
		return
	}
	title := "Decrypt "
	if b.Encrypt {
		title = "Encrypt "
	}
	job := a.s.jobs.Start("disk-encryption", title+p.Name+" "+p.Target, func(ctx context.Context, report func(string)) (string, error) {
		id := ""
		if b.Encrypt {
			k, err := a.Keys.New(ctx, b.Service, diskkeys.UseDisk, p.Machine, p.Name, p.Target)
			if err != nil {
				return "", err
			}
			id = k.ID
		}
		old, err := c.CryptDisk(ctx, p.Machine, p.Target, "", id, report)
		if err != nil {
			if id != "" { // the key opens nothing
				_ = a.Keys.Destroy(context.WithoutCancel(ctx), id)
			}
			return "", err
		}
		a.s.live.Refresh()
		return old.New, a.changeOlds(func(l []oldImage) []oldImage {
			return append(l, oldImage{OldDisk: old, Machine: p.Machine, Target: p.Target, Made: time.Now().UTC()})
		})
	})
	a.s.writeJSON(w, http.StatusAccepted, job)
}

func (a *StorageRules) undoCrypt(w http.ResponseWriter, r *http.Request) {
	c, ok := a.crypter(w)
	if !ok {
		return
	}
	uuid, target := r.PathValue("uuid"), r.PathValue("target")
	o, ok := a.old(uuid, target)
	if !ok {
		a.fail(w, fmt.Errorf("%w: no earlier image is kept", virt.ErrNotFound))
		return
	}
	if err := c.RestoreDiskImage(uuid, target, o.OldDisk); err != nil {
		a.fail(w, err)
		return
	}
	a.answer(w, a.changeOlds(func(l []oldImage) []oldImage { return slices.DeleteFunc(l, isOld(uuid, target)) }))
}

func (a *StorageRules) deleteOldImage(w http.ResponseWriter, r *http.Request) {
	c, ok := a.crypter(w)
	if !ok {
		return
	}
	uuid, target := r.PathValue("uuid"), r.PathValue("target")
	o, ok := a.old(uuid, target)
	switch {
	case !ok:
		a.fail(w, fmt.Errorf("%w: no earlier image is kept", virt.ErrNotFound))
		return
	case !o.Started:
		a.fail(w, &httpError{http.StatusConflict, "start the machine first: the earlier image is kept until it has run from the new one"})
		return
	}
	if err := c.RemoveOldImage(o.Path); err != nil {
		a.fail(w, err)
		return
	}
	a.answer(w, a.changeOlds(func(l []oldImage) []oldImage { return slices.DeleteFunc(l, isOld(uuid, target)) }))
}
