// Package perm is permissions on single objects (#64), on top of the global roles and the
// project roles: "Ayşe may open the console of these three machines and nothing else". A
// grant gives a user or a group relations to one object; it only ever adds rights. The same
// rules narrow an API token down to a few objects.
package perm

import (
	"crypto/rand"
	"encoding/hex"
	"slices"
	"strings"
	"time"

	"github.com/onurbaydas/virtomir/internal/sharedstore"
)

// Relations somebody can have to an object.
const (
	View    = "can_view"
	Operate = "can_operate" // power, media, snapshots, backups
	Console = "can_console"
	Edit    = "can_edit"
	Delete  = "can_delete"
	// Backup reads whole disks and makes machines from copies (backup software, #79).
	Backup = "can_backup"
)

// Relations in the order they are shown.
var Relations = []string{View, Console, Operate, Edit, Delete, Backup}

// Kinds of objects.
const (
	Machine = "machine"
	Pool    = "pool"
	Network = "network"
	Project = "project" // the machines in it, too
	Cluster = "cluster" // everything but servers
	// Server is the operating system of a machine ("vm-UUID") or of a server over SSH: there is
	// more in it than in the machine around it, so only a grant that names it counts.
	Server = "server"
	// Models are the language models of the model servers.
	Models = "models"
	// Desktops is a pool of desktops: seeing it is taking a desktop of it.
	Desktops = "desktops"
)

var kinds = map[string][]string{
	Machine: Relations, Project: Relations, Cluster: Relations,
	Pool: {View, Edit, Delete}, Network: {View, Operate, Edit, Delete}, Server: {View, Operate}, Models: {View, Operate}, Desktops: {View},
}

// Object is one machine (by UUID), pool or network (by name), project (by ID) the cluster or a server (by ID).
type Object struct {
	Kind string `json:"kind"`
	ID   string `json:"id,omitempty"`
	// Name is what the UI shows; it decides nothing.
	Name string `json:"name,omitempty"`
}

// Rule is relations to an object.
type Rule struct {
	Object    Object   `json:"object"`
	Relations []string `json:"relations"`
}

// Subject is who a grant is for.
type Subject struct {
	Kind string `json:"kind"` // user or group
	Name string `json:"name"`
}

// Grant gives a subject a rule.
type Grant struct {
	ID      string  `json:"id"`
	Subject Subject `json:"subject"`
	Rule
	By      string    `json:"by,omitempty"`
	Created time.Time `json:"created"`
}

func (g Grant) Key() string { return g.ID }
func (g Grant) Label() string {
	return g.Subject.Kind + " " + strings.ToLower(g.Subject.Name) + " " + g.Object.Kind + " " + g.Object.ID
}

// Store holds the grants of the cluster.
type Store = sharedstore.Store[Grant]

// Open loads the grants. An unreadable file is an empty list: nobody gains anything.
func Open(path string) (*Store, error) { return sharedstore.Open[Grant]("permission", path) }

// NewID for a grant.
func NewID() string {
	b := make([]byte, 8)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

// Tidy checks a rule and puts it in its normal form. Whoever may operate, edit or delete
// something may also see it; the console alone does not need that.
func (r Rule) Tidy() (Rule, error) {
	allowed, ok := kinds[r.Object.Kind]
	if !ok {
		return r, sharedstore.Invalidf("no objects of kind %q (machine, pool, network, project, server, models, desktops or cluster)", r.Object.Kind)
	}
	r.Object.ID = strings.TrimSpace(r.Object.ID)
	switch {
	case r.Object.Kind == Cluster:
		r.Object.ID, r.Object.Name = "", ""
	case r.Object.Kind == Models:
		r.Object.ID, r.Object.Name = Models, ""
	case r.Object.ID == "" || len(r.Object.ID) > 256 || strings.Contains(r.Object.ID, "/"):
		return r, sharedstore.Invalidf("name the %s", r.Object.Kind)
	case r.Object.Kind == Machine:
		r.Object.ID = strings.ToLower(r.Object.ID)
	}
	for _, x := range r.Relations {
		if !slices.Contains(allowed, x) {
			return r, sharedstore.Invalidf("%q is no permission on a %s", x, r.Object.Kind)
		}
	}
	has := func(x string) bool {
		return slices.Contains(r.Relations, x) ||
			x == View && (slices.Contains(r.Relations, Operate) || slices.Contains(r.Relations, Edit) || slices.Contains(r.Relations, Delete))
	}
	out := []string{}
	for _, x := range Relations {
		if has(x) {
			out = append(out, x)
		}
	}
	if len(out) == 0 {
		return r, sharedstore.Invalidf("choose at least one permission")
	}
	r.Relations = out
	return r, nil
}

// Tidy checks a grant.
func (g Grant) Tidy() (Grant, error) {
	g.Subject.Name = strings.TrimSpace(g.Subject.Name)
	if g.Subject.Kind != "user" && g.Subject.Kind != "group" {
		return g, sharedstore.Invalidf("a permission is for a user or a group")
	}
	if g.Subject.Name == "" || len(g.Subject.Name) > 256 {
		return g, sharedstore.Invalidf("name the %s", g.Subject.Kind)
	}
	var err error
	g.Rule, err = g.Rule.Tidy()
	return g, err
}

// For is what a user has, directly and through their groups.
func For(all []Grant, user string, groups []string) []Rule {
	var out []Rule
	now := time.Now()
	for _, g := range all {
		if g.Over(now) {
			continue
		}
		if g.Subject.Kind == "user" && g.Subject.Name == user || g.Subject.Kind == "group" && slices.Contains(groups, g.Subject.Name) {
			out = append(out, g.Rule)
		}
	}
	return out
}

// On collects the relations rules give to an object; project is the one a machine is in.
func On(rules []Rule, o Object, project string) []string {
	have := map[string]bool{}
	for _, r := range rules {
		k, id := r.Object.Kind, r.Object.ID
		hit := k == Cluster && o.Kind != Server && o.Kind != Desktops || k == o.Kind && (id == o.ID || k == Machine && strings.EqualFold(id, o.ID)) ||
			k == Project && o.Kind == Machine && project != "" && id == project
		if !hit {
			continue
		}
		for _, x := range r.Relations {
			if slices.Contains(kinds[o.Kind], x) {
				have[x] = true
			}
		}
	}
	out := []string{}
	for _, x := range Relations {
		if have[x] {
			out = append(out, x)
		}
	}
	return out
}
