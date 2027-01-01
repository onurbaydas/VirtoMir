package api

import (
	"context"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/onurbaydas/virtomir/internal/activity"
	"github.com/onurbaydas/virtomir/internal/cluster"
	"github.com/onurbaydas/virtomir/internal/schedule"
	"github.com/onurbaydas/virtomir/internal/virt"
)

// Automatic snapshots and backups belong to a machine, not to the host it was on when they were
// set up: when it moves, they go with it. Otherwise its backups would quietly stop.

func (s *Server) scheduleMoveRoutes(mux *routeMux) {
	mux.HandleFunc("POST /api/v1/cluster/peer/schedules", s.peerTakeSchedules)
}

// RunScheduleHandOver looks every minute: a move is not the only way a machine changes its
// host (high availability, a host that was away when it happened).
func (s *Server) RunScheduleHandOver(ctx context.Context) {
	t := time.NewTicker(time.Minute)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		s.handOverSchedules(ctx)
	}
}

// handOverSchedules gives the schedules of machines that are not here any more to the member
// that has them now. They leave this host only after that member has written them down.
func (s *Server) handOverSchedules(ctx context.Context) {
	if s.schedules == nil || s.cluster == nil || !s.cluster.Clustered() {
		return
	}
	s.scheduleMove.Lock()
	defer s.scheduleMove.Unlock()
	here, err := s.backend.ListDomains()
	if err != nil {
		return
	}
	has := func(list []virt.Domain, uuid string) bool {
		return slices.ContainsFunc(list, func(d virt.Domain) bool { return strings.EqualFold(d.UUID, uuid) })
	}
	var gone []string
	for _, sc := range s.schedules.List("") {
		if strings.Contains(sc.Domain, ":") { // a machine of another hypervisor
			continue
		}
		if !has(here, sc.Domain) && !slices.Contains(gone, sc.Domain) {
			gone = append(gone, sc.Domain)
		}
	}
	if len(gone) == 0 {
		return
	}
	nodes, _ := s.cluster.Members()
	for _, n := range nodes {
		if n.ID == s.cluster.SelfID() {
			continue
		}
		var there struct{ Domains []virt.Domain }
		c, cancel := context.WithTimeout(ctx, 10*time.Second)
		err := s.callHost(c, drsIdentity, n.ID, http.MethodGet, "/api/v1/domains", nil, &there)
		cancel()
		if err != nil {
			continue
		}
		for _, uuid := range gone {
			if has(there.Domains, uuid) {
				s.giveSchedules(ctx, n, uuid)
			}
		}
	}
}

func (s *Server) giveSchedules(ctx context.Context, n cluster.Node, uuid string) {
	list := s.schedules.Resting(uuid)
	if len(list) == 0 {
		return
	}
	c, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	path := "/api/v1/cluster/peer/schedules"
	if err := s.peer(n).Call(c, http.MethodPost, path, map[string]any{"schedules": list}, nil); err != nil {
		s.log.Warn("schedules of a moved machine stay here", "machine", uuid, "member", n.Name, "err", err)
		return
	}
	for _, sc := range list {
		if err := s.schedules.Delete(sc.ID); err != nil {
			s.log.Warn("schedule of a moved machine", "schedule", sc.ID, "err", err)
		}
	}
	s.log.Info("schedules moved with their machine", "machine", uuid, "to", n.Name, "count", len(list))
	s.record(activity.Entry{User: "schedules", Method: http.MethodPost, Path: path, Status: http.StatusNoContent,
		Detail: count(len(list), "an automatic backup or snapshot", "%d automatic backups and snapshots") + " of machine " + uuid + " went with it to " + n.Name})
}

func (s *Server) peerTakeSchedules(w http.ResponseWriter, r *http.Request) {
	var b struct {
		Schedules []schedule.Schedule `json:"schedules"`
	}
	if s.notPeer(w, r) || !s.decode(w, r, &b) {
		return
	}
	if s.schedules == nil {
		s.writeJSON(w, http.StatusNotImplemented, map[string]string{"error": "schedules are not available"})
		return
	}
	if err := s.schedules.Adopt(b.Schedules); err != nil {
		s.writeJSON(w, http.StatusUnprocessableEntity, map[string]string{"error": err.Error()})
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
