package api

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"path"
	"slices"
	"strings"
	"time"

	"github.com/onurbaydas/virtomir/internal/auth"
	"github.com/onurbaydas/virtomir/internal/cluster"
	"github.com/onurbaydas/virtomir/internal/virt"
	"github.com/onurbaydas/virtomir/internal/zfsrep"
)

// Machines that start from their ZFS replica (#34). The source tells the target which
// machine each copy belongs to; the target defines and starts it there, unless the source
// still runs it, and can then turn the replication round.

func (s *Server) zfsFailoverRoutes(mux *routeMux) {
	mux.HandleFunc("GET /api/v1/storage/zfs/replicas", s.listZFSReplicas)
	mux.HandleFunc("POST /api/v1/storage/zfs/replicas/{uuid}/start", s.startZFSReplica)
	mux.HandleFunc("POST /api/v1/storage/zfs/replicas/{uuid}/reverse", s.reverseZFSReplica)
	mux.HandleFunc("PUT /api/v1/cluster/peer/zfs-replica", s.peerZFSReplica)
	if s.zfsRep != nil {
		s.zfsRep.Done = s.tellZFSTarget
	}
}

// ZFSReplicaView is a replica with what the source says about the machine.
type ZFSReplicaView struct {
	zfsrep.Replica
	// Source: running, stopped, gone (no longer defined there), unreachable.
	Source string `json:"source"`
	// Here: the machine is defined on this host now.
	Here bool `json:"here"`
	// Reversed: this host already replicates it back.
	Reversed bool `json:"reversed"`
}

func (s *Server) noReplicas(w http.ResponseWriter) bool {
	return s.absent(w, s.zfsRep == nil || s.zfsReplicas == nil, "ZFS replicas")
}

// tellZFSTarget sends the machines on a replicated dataset to the target, after a pass.
func (s *Server) tellZFSTarget(ctx context.Context, done zfsrep.Status) {
	if s.cluster == nil || !s.cluster.Clustered() {
		return
	}
	_, host := splitTarget(done.Spec.TargetHost)
	id := s.memberAt(host)
	peer, ok := s.PeerFor(id)
	if id == "" || !ok {
		return
	}
	doms, err := s.backend.ListDomains()
	if err != nil {
		return
	}
	for _, d := range doms {
		if d.Kind == "container" {
			continue
		}
		doc, err := s.backend.DomainXML(d.UUID, true)
		if err != nil || !strings.Contains(doc, done.Spec.Source()) {
			continue
		}
		disks, missing, ok, err := zfsrep.Describe(doc, s.zfsRep.List(), done.Spec.TargetHost)
		if err != nil || !ok {
			continue
		}
		rep := zfsrep.Replica{UUID: strings.ToLower(d.UUID), Name: d.Name, SourceID: s.cluster.SelfID(), SourceName: s.hostName,
			XML: doc, Disks: disks, Missing: missing, Updated: time.Now().UTC()}
		if f, ok := s.backend.(Firewaller); ok {
			if fw, err := f.Firewall(d.UUID); err == nil && fw.Enabled {
				rep.Firewall = &fw
			}
		}
		c, cancel := context.WithTimeout(ctx, 15*time.Second)
		if err := peer.Call(c, http.MethodPut, "/api/v1/cluster/peer/zfs-replica", rep, nil); err != nil {
			s.log.Warn("the replica's machine is not known on the target", "machine", d.Name, "target", host, "err", err)
		}
		cancel()
	}
}

func (s *Server) peerZFSReplica(w http.ResponseWriter, r *http.Request) {
	if s.notPeer(w, r) || s.noReplicas(w) {
		return
	}
	var rep zfsrep.Replica
	if !s.decode(w, r, &rep) {
		return
	}
	if rep.UUID == "" || rep.XML == "" {
		s.writeJSON(w, http.StatusUnprocessableEntity, map[string]string{"error": "the replica has no machine"})
		return
	}
	rep.Started = time.Time{}
	if err := s.zfsReplicas.Put(rep); err != nil {
		s.writeError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// sourceState asks a replica's source host about the machine.
func (s *Server) sourceState(ctx context.Context, id auth.Identity, rep zfsrep.Replica) string {
	if s.cluster == nil {
		return "unreachable"
	}
	c, cancel := context.WithTimeout(ctx, 6*time.Second)
	defer cancel()
	var v struct{ Domains []virt.Domain }
	if err := s.callHost(c, id, rep.SourceID, http.MethodGet, "/api/v1/domains", nil, &v); err != nil {
		return "unreachable"
	}
	for _, d := range v.Domains {
		if strings.EqualFold(d.UUID, rep.UUID) {
			if d.State == virt.StateShutoff || d.State == virt.StateCrashed {
				return "stopped"
			}
			return "running"
		}
	}
	return "gone"
}

func (s *Server) replicaView(ctx context.Context, id auth.Identity, rep zfsrep.Replica, here []virt.Domain) ZFSReplicaView {
	v := ZFSReplicaView{Replica: rep, Source: s.sourceState(ctx, id, rep)}
	v.Here = slices.ContainsFunc(here, func(d virt.Domain) bool { return strings.EqualFold(d.UUID, rep.UUID) })
	v.Reversed = len(rep.Disks) > 0 && !slices.ContainsFunc(rep.Disks, func(d zfsrep.ReplicaDisk) bool {
		return !slices.ContainsFunc(s.zfsRep.List(), func(t zfsrep.Status) bool { return t.Spec.Source() == d.Dataset })
	})
	return v
}

func (s *Server) listZFSReplicas(w http.ResponseWriter, r *http.Request) {
	if s.noReplicas(w) {
		return
	}
	here, err := s.backend.ListDomains()
	if err != nil {
		s.writeError(w, err)
		return
	}
	out := []ZFSReplicaView{}
	for _, rep := range s.zfsReplicas.List() {
		out = append(out, s.replicaView(r.Context(), identity(r), rep, here))
	}
	s.writeJSON(w, http.StatusOK, map[string]any{"replicas": out})
}

// startZFSReplica: {"sourceIsOff": true} confirms that an unreachable source does not run
// the machine any more; two running copies would drift apart.
func (s *Server) startZFSReplica(w http.ResponseWriter, r *http.Request) {
	if s.noReplicas(w) {
		return
	}
	var body struct {
		SourceIsOff bool `json:"sourceIsOff"`
	}
	if !s.decode(w, r, &body) {
		return
	}
	rep, err := s.zfsReplicas.Get(strings.ToLower(r.PathValue("uuid")))
	if err != nil {
		s.writeError(w, err)
		return
	}
	here, err := s.backend.ListDomains()
	if err != nil {
		s.writeError(w, err)
		return
	}
	id := identity(r)
	v := s.replicaView(r.Context(), id, rep, here)
	why := ""
	switch {
	case v.Here:
		why = rep.Name + " is on this host already"
	case len(rep.Missing) > 0:
		why = fmt.Sprintf("disk %s of %s is not replicated here", strings.Join(rep.Missing, ", "), rep.Name)
	case v.Source == "running":
		why = rep.Name + " still runs on " + rep.SourceName + ": shut it down there first, or migrate it"
	case v.Source == "unreachable" && !body.SourceIsOff:
		why = rep.SourceName + " does not answer. Make sure it is off, then confirm that: two running copies of a machine destroy each other's data"
	}
	if why != "" {
		s.writeJSON(w, http.StatusConflict, map[string]string{"error": why})
		return
	}
	job := s.jobs.Start("zfs-failover", "Start "+rep.Name+" from its replica", func(ctx context.Context, report func(string)) (string, error) {
		return s.runFromReplica(ctx, id, rep, v.Source, report)
	})
	s.writeJSON(w, http.StatusAccepted, job)
}

func (s *Server) runFromReplica(ctx context.Context, id auth.Identity, rep zfsrep.Replica, source string, report func(string)) (string, error) {
	doc, err := rep.Definition()
	if err != nil {
		return "", err
	}
	if source != "unreachable" {
		report("Stopping the replication on " + rep.SourceName + "…")
		if err := s.pauseReplications(ctx, id, rep); err != nil {
			return "", err
		}
	}
	report("Taking over the disks…")
	if err := s.zfsRep.SetActive(ctx, rep, true); err != nil {
		return "", err
	}
	undo := func(err error) (string, error) {
		return "", errors.Join(err, s.zfsRep.SetActive(context.WithoutCancel(ctx), rep, false))
	}
	if a, ok := s.backend.(ACLer); ok && rep.Firewall != nil {
		if err := s.defineACLs(append([]string{}, rep.Firewall.ACLs...)); err != nil {
			return undo(err)
		}
		if err := a.DefineFirewall(rep.UUID, *rep.Firewall); err != nil {
			return undo(err)
		}
	}
	imp, ok := s.backend.(interface {
		AdoptDomain(xml string) (string, error)
	})
	if !ok {
		return undo(errors.New("machines cannot be defined on this host"))
	}
	uuid, err := imp.AdoptDomain(doc)
	if err != nil {
		return undo(err)
	}
	rep.Started = time.Now().UTC()
	if err := s.zfsReplicas.Put(rep); err != nil {
		s.log.Warn("ZFS replicas", "err", err)
	}
	report("Starting " + rep.Name + "…")
	if err := s.backend.DomainAction(uuid, "start"); err != nil {
		return uuid, fmt.Errorf("%s is defined here, but did not start: %w", rep.Name, err)
	}
	s.live.Refresh()
	return uuid, nil
}

// pauseReplications switches the replications of rep's disks off on the source host.
func (s *Server) pauseReplications(ctx context.Context, id auth.Identity, rep zfsrep.Replica) error {
	var v struct{ Replications []zfsrep.Status }
	if err := s.callHost(ctx, id, rep.SourceID, http.MethodGet, "/api/v1/storage/zfs/replications", nil, &v); err != nil {
		return err
	}
	for _, t := range v.Replications {
		if !t.Spec.Enabled || !slices.ContainsFunc(rep.Disks, func(d zfsrep.ReplicaDisk) bool { return d.Task == t.Spec.ID }) {
			continue
		}
		t.Spec.Enabled = false
		if err := s.callHost(ctx, id, rep.SourceID, http.MethodPut, "/api/v1/storage/zfs/replications/"+t.Spec.ID, t.Spec, nil); err != nil {
			return fmt.Errorf("stop the replication on %s: %w", rep.SourceName, err)
		}
	}
	return nil
}

// reverseZFSReplica replicates a machine that was started here back to its old host: the
// old definition and schedules go there, its disks stay and become the copies.
func (s *Server) reverseZFSReplica(w http.ResponseWriter, r *http.Request) {
	if s.noReplicas(w) {
		return
	}
	rep, err := s.zfsReplicas.Get(strings.ToLower(r.PathValue("uuid")))
	if err != nil {
		s.writeError(w, err)
		return
	}
	id := identity(r)
	state := s.sourceState(r.Context(), id, rep)
	why := ""
	switch {
	case rep.Started.IsZero():
		why = rep.Name + " was not started from its replica here"
	case state == "unreachable":
		why = rep.SourceName + " does not answer yet: turn the replication round when it is back"
	case state == "running":
		why = rep.Name + " runs on " + rep.SourceName + " too: shut it down there first. What it wrote there is lost when the replication is turned round"
	}
	if why != "" {
		s.writeJSON(w, http.StatusConflict, map[string]string{"error": why})
		return
	}
	job := s.jobs.Start("zfs-reverse", "Replicate "+rep.Name+" back to "+rep.SourceName, func(ctx context.Context, report func(string)) (string, error) {
		return s.reverse(ctx, id, rep, state, report)
	})
	s.writeJSON(w, http.StatusAccepted, job)
}

func (s *Server) reverse(ctx context.Context, id auth.Identity, rep zfsrep.Replica, state string, report func(string)) (string, error) {
	members, _ := s.cluster.Members()
	i := slices.IndexFunc(members, func(n cluster.Node) bool { return n.ID == rep.SourceID })
	if i < 0 {
		return "", fmt.Errorf("%s is no longer in this cluster", rep.SourceName)
	}
	back, err := memberIP(ctx, members[i].Address)
	if err != nil {
		return "", err
	}
	report("Letting this host sign in on " + rep.SourceName + "…")
	var trust sshTrust
	if err := s.callHost(ctx, id, s.cluster.SelfID(), http.MethodPost, "/api/v1/host/setup/ssh-trust", map[string]string{"target": back}, &trust); err != nil {
		return "", err
	}
	if !trust.Verified {
		return "", errors.New(trust.Reason)
	}
	report("Taking the old machine and its replication off " + rep.SourceName + "…")
	if state == "stopped" { // its disks stay: they become the copies
		if err := s.callHost(ctx, id, rep.SourceID, http.MethodDelete, "/api/v1/domains/"+rep.UUID, nil, nil); err != nil {
			return "", err
		}
	}
	var v struct{ Replications []zfsrep.Status }
	if err := s.callHost(ctx, id, rep.SourceID, http.MethodGet, "/api/v1/storage/zfs/replications", nil, &v); err != nil {
		return "", err
	}
	report("Replicating back…")
	for _, d := range rep.Disks {
		old := zfsrep.Spec{IntervalMinutes: 15}
		for _, t := range v.Replications {
			if t.Spec.ID != d.Task {
				continue
			}
			old = t.Spec
			if err := s.callHost(ctx, id, rep.SourceID, http.MethodDelete, "/api/v1/storage/zfs/replications/"+t.Spec.ID, nil, nil); err != nil {
				return "", err
			}
		}
		was := strings.TrimPrefix(d.Path, "/dev/zvol/")
		// Both ends keep the volume's own name; only the datasets above it differ.
		pool, volume := path.Dir(d.Dataset), path.Base(d.Dataset)
		if path.Base(was) != volume {
			return "", fmt.Errorf("%s and %s do not match", was, d.Dataset)
		}
		if slices.ContainsFunc(s.zfsRep.List(), func(t zfsrep.Status) bool { return t.Spec.Source() == d.Dataset }) {
			continue
		}
		st, err := s.zfsRep.Put(zfsrep.Spec{SourcePool: pool, SourceVolume: volume, TargetHost: "root@" + back, TargetPool: path.Dir(was),
			IntervalMinutes: old.IntervalMinutes, Keep: old.Keep, Enabled: true})
		if err != nil {
			return "", err
		}
		if _, err := s.zfsRep.Start(st.Spec.ID); err != nil {
			return "", err
		}
	}
	if err := s.zfsReplicas.Drop(rep.UUID); err != nil {
		return "", err
	}
	return "Replicates to " + rep.SourceName + " now.", s.zfsRep.SetActive(ctx, rep, false)
}
