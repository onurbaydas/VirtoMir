package api

import (
	"encoding/json"
	"log/slog"
	"net/http"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/onurbaydas/virtomir/internal/approval"
	"github.com/onurbaydas/virtomir/internal/atomicfile"
	"github.com/onurbaydas/virtomir/internal/perm"
	"github.com/onurbaydas/virtomir/internal/virt"
)

func openAsks(path string, log *slog.Logger) *askStore {
	s := &askStore{path: path}
	if path == "" {
		return s
	}
	if raw, err := os.ReadFile(path); err == nil {
		if err := json.Unmarshal(raw, &s.list); err != nil {
			log.Warn("requests for access", "err", atomicfile.Quarantine(path, err))
		}
	}
	return s
}

// all that wait; after a week a request is forgotten.
func (s *askStore) all() []AccessAsk {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.DeleteFunc(slices.Clone(s.list), func(k AccessAsk) bool { return time.Since(k.Created) > longestAsked })
}

func (s *askStore) change(f func([]AccessAsk) ([]AccessAsk, error)) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	next, err := f(slices.DeleteFunc(slices.Clone(s.list), func(k AccessAsk) bool { return time.Since(k.Created) > longestAsked }))
	if err != nil {
		return err
	}
	if s.path != "" {
		raw, err := json.Marshal(next)
		if err != nil {
			return err
		}
		if err := atomicfile.Write(s.path, raw, 0o600); err != nil {
			return err
		}
	}
	s.list = next
	return nil
}

// askForAccess: who may see something can ask to do more with it for a while.
func (a *approvalsAPI) askForAccess(w http.ResponseWriter, r *http.Request) {
	var b struct {
		Object    perm.Object `json:"object"`
		Relations []string    `json:"relations"`
		Minutes   int         `json:"minutes"`
		Reason    string      `json:"reason"`
	}
	if !a.s.decode(w, r, &b) {
		return
	}
	id := identity(r)
	no := func(status int, msg string) { a.s.writeJSON(w, status, map[string]string{"error": msg}) }
	b.Reason = strings.TrimSpace(b.Reason)
	switch {
	case id.Token != "" || id.Via != "":
		no(http.StatusForbidden, "sign in to the web UI of this host to ask")
		return
	case b.Object.Kind != perm.Machine && b.Object.Kind != perm.Server:
		no(http.StatusUnprocessableEntity, "ask for one machine or server")
		return
	case b.Minutes < 5 || time.Duration(b.Minutes)*time.Minute > longestAsked:
		no(http.StatusUnprocessableEntity, "ask for between 5 minutes and 7 days")
		return
	case b.Reason == "" || len(b.Reason) > 500:
		no(http.StatusUnprocessableEntity, "say why, in at most 500 characters")
		return
	}
	// What somebody cannot see is not there for them, asking included.
	rule, err := a.timedRule(b.Object, b.Relations)
	seen := false
	if err == nil && b.Object.Kind == perm.Server {
		seen = a.s.seesServer(id, rule.Object.ID)
	} else if err == nil {
		seen = seesAll(id)
		if doms, derr := a.s.backend.ListDomains(); !seen && derr == nil {
			see := a.s.view(id)
			seen = slices.ContainsFunc(doms, func(d virt.Domain) bool {
				_, ok := see(d)
				return ok && strings.EqualFold(d.UUID, rule.Object.ID)
			})
		}
		if !seen {
			err = &httpError{http.StatusNotFound, "no such machine"}
		}
	}
	if err != nil {
		a.s.writeError(w, err)
		return
	}
	if !seen {
		no(http.StatusNotFound, "no such server")
		return
	}
	k := AccessAsk{ID: perm.NewID(), User: id.Name, Object: rule.Object, Relations: rule.Relations, Minutes: b.Minutes, Reason: b.Reason, Created: time.Now().UTC()}
	err = a.asks.change(func(l []AccessAsk) ([]AccessAsk, error) {
		l = slices.DeleteFunc(l, func(o AccessAsk) bool {
			return o.User == k.User && o.Object.Kind == k.Object.Kind && o.Object.ID == k.Object.ID
		})
		n := 0
		for _, o := range l {
			if o.User == k.User {
				n++
			}
		}
		if n >= 10 || len(l) >= 200 {
			return nil, &httpError{http.StatusConflict, "too many requests wait already"}
		}
		return append(l, k), nil
	})
	if err != nil {
		a.s.writeError(w, err)
		return
	}
	noteDetail(r, strings.Join(k.Relations, ", ")+" on "+k.Object.Kind+" "+k.Object.Name+": "+k.Reason)
	a.s.alerts.Notice("Access asked for", k.User+" asks for "+strings.Join(k.Relations, ", ")+" on "+k.Object.Kind+" "+k.Object.Name+": "+k.Reason)
	a.s.writeJSON(w, http.StatusCreated, k)
}

// answerAccess: give or refuse, by another administrator; withdraw, by who asked.
func (a *approvalsAPI) answerAccess(w http.ResponseWriter, r *http.Request) {
	id, answer := identity(r), r.PathValue("answer")
	fail := func(status int, msg string) { a.s.writeError(w, &httpError{status, msg}) }
	if answer != "give" && answer != "refuse" && answer != "withdraw" {
		fail(http.StatusNotFound, "no such answer")
		return
	}
	var ask AccessAsk
	for _, k := range a.asks.all() {
		if k.ID == r.PathValue("id") {
			ask = k
		}
	}
	own := ask.User == id.Name
	if answer == "withdraw" {
		if ask.ID == "" || !own || id.Token != "" {
			fail(http.StatusNotFound, "no such request")
			return
		}
	} else {
		if err := a.adminNow(r); err != nil {
			a.s.writeError(w, err)
			return
		}
		if ask.ID == "" {
			fail(http.StatusNotFound, "no such request")
			return
		}
		if approval.Person(ask.User) == approval.Person(id.Name) {
			fail(http.StatusConflict, "nobody answers their own request")
			return
		}
	}
	// Taken out first: two administrators at once give it only once.
	err := a.asks.change(func(l []AccessAsk) ([]AccessAsk, error) {
		n := len(l)
		if l = slices.DeleteFunc(l, func(k AccessAsk) bool { return k.ID == ask.ID }); len(l) == n {
			return nil, &httpError{http.StatusConflict, "this was answered already"}
		}
		return l, nil
	})
	if err != nil {
		a.s.writeError(w, err)
		return
	}
	noteDetail(r, ask.User+": "+strings.Join(ask.Relations, ", ")+" on "+ask.Object.Kind+" "+ask.Object.Name)
	if answer == "give" {
		g, err := a.grant(r, perm.Subject{Kind: "user", Name: ask.User}, perm.Rule{Object: ask.Object, Relations: ask.Relations}, time.Now().Add(time.Duration(ask.Minutes)*time.Minute))
		if err != nil {
			a.s.writeError(w, err)
			return
		}
		a.s.writeJSON(w, http.StatusOK, g)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
