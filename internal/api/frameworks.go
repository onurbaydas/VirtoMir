package api

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/onurbaydas/virtomir/internal/activity"
	"github.com/onurbaydas/virtomir/internal/auth"
	"github.com/onurbaydas/virtomir/internal/compliance"
	"github.com/onurbaydas/virtomir/internal/reports"
	"github.com/onurbaydas/virtomir/internal/schedule"
)

// What this host can show for KVKK, ISO 27001 and PCI DSS (ADR-0102): the host checks and facts
// of VirtoMir itself, matched with the controls in internal/compliance/frameworks.go.

type frameworksView struct {
	Host       string                 `json:"host"`
	At         time.Time              `json:"at"`
	Evidence   []compliance.Evidence  `json:"evidence"`
	Frameworks []compliance.Framework `json:"frameworks"`
}

// getFrameworks is for admins: it names machines without a backup and admins without a second
// factor.
func (s *Server) getFrameworks(w http.ResponseWriter, r *http.Request) {
	if identity(r).Role < auth.Admin {
		s.writeJSON(w, http.StatusForbidden, map[string]string{"error": "only administrators see this"})
		return
	}
	_, host := s.hostIdentifiers()
	v := frameworksView{Host: host, At: time.Now().UTC(), Evidence: s.evidence(r.Context(), time.Now())}
	v.Frameworks = compliance.Frameworks(v.Evidence)
	if r.URL.Query().Get("format") != "csv" {
		s.writeJSON(w, http.StatusOK, v)
		return
	}
	i := slices.IndexFunc(v.Frameworks, func(f compliance.Framework) bool { return f.ID == r.URL.Query().Get("framework") })
	if i < 0 {
		s.writeJSON(w, http.StatusUnprocessableEntity, map[string]string{"error": "choose one of the standards"})
		return
	}
	w.Header().Set("Content-Type", "text/csv; charset=utf-8")
	w.Header().Set("Content-Disposition", "attachment; filename=virtomir-"+v.Frameworks[i].ID+".csv")
	_, _ = w.Write([]byte("\ufeff")) // spreadsheets need it to read the letters right
	_, _ = w.Write(compliance.FrameworkCSV(v.Frameworks[i], v.Evidence, v.Host, v.At.Format(time.RFC3339)))
}

// evidence looks at this host and at VirtoMir on it. What cannot be read is an error, not a pass.
func (s *Server) evidence(ctx context.Context, now time.Time) []compliance.Evidence {
	out := []compliance.Evidence{}
	add := func(id, title string, st compliance.Status, format string, args ...any) {
		out = append(out, compliance.Evidence{ID: id, Title: title, Status: st, Detail: fmt.Sprintf(format, args...)})
	}
	const pass, fail, warn, bad = compliance.StatusPass, compliance.StatusFail, compliance.StatusWarn, compliance.StatusError

	hostID, hostName := s.hostIdentifiers()
	for _, c := range s.scanner().Scan(ctx, hostID, hostName).Results {
		out = append(out, compliance.Evidence{ID: c.ID, Title: c.Title, Status: c.Status, Detail: c.Detail})
	}

	const signIn, second = "Everybody signs in as themselves", "Administrators use a second factor"
	if s.auth == nil {
		add(compliance.EvSignIn, signIn, fail, "VirtoMir runs without sign-in")
		add(compliance.EvSecond, second, fail, "VirtoMir runs without sign-in")
	} else {
		add(compliance.EvSignIn, signIn, pass, "Accounts of this host, LDAP or a sign-in provider, with the roles administrator, operator and viewer and rights on single machines; %d wrong passwords from one address lock it for %d minutes",
			auth.MaxFailures, int(auth.FailureWindow.Minutes()))
		if without, n, ok := s.adminsWithoutCode(now); !ok {
			add(compliance.EvSecond, second, bad, "the activity log does not show which administrators signed in")
		} else if len(without) > 0 {
			add(compliance.EvSecond, second, fail, "%d of %d administrators who signed in within 90 days have no one-time code in VirtoMir: %s", len(without), n, some(without))
		} else {
			add(compliance.EvSecond, second, pass, "All %d administrators who signed in within 90 days have one", n)
		}
	}

	const tls = "VirtoMir is reached over an encrypted connection"
	if s.fingerprint != "" {
		add(compliance.EvTLS, tls, pass, "TLS 1.2 or newer")
	} else {
		add(compliance.EvTLS, tls, warn, "VirtoMir itself answers without encryption; it is fine only behind a proxy that adds it")
	}

	const logged = "Every change is logged, and the log shows when it was altered"
	switch {
	case s.activity == nil:
		add(compliance.EvLog, logged, fail, "There is no activity log")
	case !s.auditValidity():
		add(compliance.EvLog, logged, fail, "The chain of checksums does not add up: entries were changed or are missing")
	default:
		add(compliance.EvLog, logged, pass, "Who did what, when and from where; the chain of checksums adds up. VirtoMir keeps a limited number of entries: export or forward them to keep them longer")
	}

	const secondPerson = "Risky actions need a second administrator"
	if s.approvals != nil && s.approvals.store.Policy().Enabled {
		add(compliance.EvApproval, secondPerson, pass, "Switched on for %d kinds of actions", len(s.approvals.store.Policy().Kinds))
	} else {
		add(compliance.EvApproval, secondPerson, warn, "Switched off; one administrator can do everything alone")
	}

	const alerted = "Somebody is told when something goes wrong"
	on := 0
	if s.alerts != nil {
		for _, c := range s.alerts.Config().Channels {
			if c.Enabled {
				on++
			}
		}
	}
	if on > 0 {
		add(compliance.EvAlerts, alerted, pass, "%s", count(on, "Alerts go to one channel", "Alerts go to %d channels"))
	} else {
		add(compliance.EvAlerts, alerted, fail, "Alerts are only shown in VirtoMir; no e-mail or webhook is set up")
	}

	return append(out, s.machineEvidence(ctx, now)...)
}

// adminsWithoutCode are administrators who used VirtoMir lately without a second factor. ok is
// false when nobody is known.
func (s *Server) adminsWithoutCode(now time.Time) (without []string, n int, ok bool) {
	if s.activity == nil || s.approvals == nil || s.auth.TwoFactor() == nil {
		return nil, 0, false
	}
	admins := s.approvals.admins()
	seen := map[string]bool{}
	for _, e := range s.activity.List(activity.Keep, activity.Filter{}) {
		if e.Path != "/api/v1/auth/login" || !e.OK() || now.Sub(e.Time) > 90*24*time.Hour || seen[e.User] || !slices.Contains(admins, e.User) {
			continue
		}
		seen[e.User] = true
		if !s.auth.TwoFactor().Status(e.User).Enabled {
			without = append(without, e.User)
		}
	}
	slices.Sort(without)
	return without, len(seen), len(seen) > 0
}

// some names a few and counts the rest.
func some(names []string) string {
	if len(names) > 5 {
		return strings.Join(names[:5], ", ") + fmt.Sprintf(" and %d more", len(names)-5)
	}
	return strings.Join(names, ", ")
}

func (s *Server) machineEvidence(ctx context.Context, now time.Time) []compliance.Evidence {
	var out []compliance.Evidence
	// judge: nothing missing is a pass, everything missing a fail.
	judge := func(id, title, good string, missing []string, n int) {
		e := compliance.Evidence{ID: id, Title: title, Status: compliance.StatusPass, Detail: fmt.Sprintf(good, n)}
		switch {
		case n == 0:
			e.Detail = "There is no machine on this host"
		case len(missing) == n:
			e.Status, e.Detail = compliance.StatusFail, fmt.Sprintf("None of the %d machines", n)
		case len(missing) > 0:
			e.Status, e.Detail = compliance.StatusWarn, fmt.Sprintf("Not for %d of %d machines: %s", len(missing), n, some(missing))
		}
		out = append(out, e)
	}
	unread := func(id, title string, why string) {
		out = append(out, compliance.Evidence{ID: id, Title: title, Status: compliance.StatusError, Detail: why})
	}
	const backup, restore = "Machines are backed up automatically", "Backups are restored as a test"
	const crypt, fw, again = "Disks of machines are encrypted", "Machines have a firewall of their own", "Machines start again on another host when this one fails"

	facts, err := s.localFacts(ctx)
	if err != nil {
		for _, x := range [][2]string{{compliance.EvBackup, backup}, {compliance.EvRestore, restore}, {compliance.EvEncryption, crypt}, {compliance.EvFirewall, fw}, {compliance.EvHA, again}} {
			unread(x[0], x[1], "the machines cannot be listed: "+err.Error())
		}
		return out
	}
	vms := slices.DeleteFunc(slices.Clone(facts.Machines), func(m reports.Machine) bool { return m.Template })
	without := func(has func(reports.Machine) bool) (missing []string) {
		for _, m := range vms {
			if !has(m) {
				missing = append(missing, m.Name)
			}
		}
		return missing
	}

	judge(compliance.EvBackup, backup, "All %d machines have a recent automatic backup", without(func(m reports.Machine) bool {
		return backedUp(facts, m.UUID, now)
	}), len(vms))

	tested := map[string]bool{}
	if s.schedules != nil {
		for _, sc := range s.schedules.List("") {
			if sc.Kind == schedule.RestoreTests && sc.Enabled && sc.LastError == "" && sc.LastResult != "" && sc.LastRun != nil && now.Sub(*sc.LastRun) < 100*24*time.Hour {
				tested[strings.ToLower(sc.Domain)] = true
			}
		}
	}
	judge(compliance.EvRestore, restore, "A restore test of all %d machines worked within 100 days", without(func(m reports.Machine) bool { return tested[strings.ToLower(m.UUID)] }), len(vms))

	if s.storageRules == nil || s.storageRules.Policy == nil {
		unread(compliance.EvEncryption, crypt, "disk encryption is not available on this host")
	} else if places, err := s.storageRules.Policy.Places(false); err != nil {
		unread(compliance.EvEncryption, crypt, "the disks cannot be read: "+err.Error())
	} else { // a disk nobody can say anything about counts as open
		sealed := map[string]int{}
		for _, p := range places {
			if p.KeyID != "" {
				sealed[strings.ToLower(p.Machine)]++
			}
		}
		judge(compliance.EvEncryption, crypt, "VirtoMir encrypts every disk of all %d machines", without(func(m reports.Machine) bool { return sealed[strings.ToLower(m.UUID)] >= m.Disks }), len(vms))
	}

	if f, ok := s.backend.(Firewaller); !ok {
		unread(compliance.EvFirewall, fw, "firewalls of machines are not available on this host")
	} else {
		var ferr error
		missing := without(func(m reports.Machine) bool {
			x, err := f.Firewall(m.UUID)
			if err != nil {
				ferr = err
			}
			return err == nil && x.Enabled
		})
		if ferr != nil {
			unread(compliance.EvFirewall, fw, "a firewall cannot be read: "+ferr.Error())
		} else {
			judge(compliance.EvFirewall, fw, "All %d machines", missing, len(vms))
		}
	}

	protected := map[string]bool{}
	if s.haMgr != nil {
		for _, p := range s.haMgr.Status().Config.VMPolicies {
			if p.Enabled {
				protected[strings.ToLower(p.UUID)] = true
			}
		}
	}
	judge(compliance.EvHA, again, "High availability watches all %d machines", without(func(m reports.Machine) bool { return protected[strings.ToLower(m.UUID)] }), len(vms))
	return out
}

// backedUp: it has an automatic backup, and the newest one is not older than it should be.
func backedUp(f reports.HostFacts, uuid string, now time.Time) bool {
	var every time.Duration
	for _, sc := range f.Schedules {
		if strings.EqualFold(sc.DomainUUID, uuid) && (every == 0 || sc.Interval < every) {
			every = sc.Interval
		}
	}
	return every > 0 && slices.ContainsFunc(f.Backups, func(b reports.Backup) bool {
		return strings.EqualFold(b.DomainUUID, uuid) && now.Sub(b.Created) < every+every/2
	})
}
