// Package netacl is the named rule sets that many machines' firewalls share (#62): the same
// list on every member of a cluster, written into each host's libvirt as network filters.
package netacl

import (
	"regexp"
	"strings"
	"time"

	"github.com/onurbaydas/virtomir/internal/sharedstore"
	"github.com/onurbaydas/virtomir/internal/virt"
)

// ACL is a rule set.
type ACL struct {
	ID          string              `json:"id"`
	Name        string              `json:"name"`
	Description string              `json:"description,omitempty"`
	Rules       []virt.FirewallRule `json:"rules"`
	Updated     time.Time           `json:"updated"`
}

// Key and Label make an ACL an item of a shared list.
func (a ACL) Key() string   { return a.ID }
func (a ACL) Label() string { return a.Name }

var slug = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{1,39}$`)

// Validate checks a set before it is saved.
func (a ACL) Validate() error {
	switch {
	case !slug.MatchString(a.ID):
		return sharedstore.Invalidf("a rule set's ID is 2 to 40 lower-case letters, digits and dashes")
	case strings.TrimSpace(a.Name) == "" || len(a.Name) > 80:
		return sharedstore.Invalidf("a rule set needs a name of at most 80 characters")
	case len(a.Description) > 300:
		return sharedstore.Invalidf("the description is at most 300 characters")
	}
	return virt.CheckRules(a.Rules)
}

// Store keeps the sets.
type Store = sharedstore.Store[ACL]

// Open loads the sets from path.
func Open(path string) (*Store, error) { return sharedstore.Open[ACL]("rule set", path) }
