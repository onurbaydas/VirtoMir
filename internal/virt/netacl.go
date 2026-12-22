package virt

import (
	"fmt"
	"regexp"
	"strings"

	"libvirt.org/go/libvirtxml"
)

// Shared rule sets (#62): a set is an nwfilter of its own that the filters of its machines
// refer to, so libvirt re-applies a changed set to every running machine by itself. A
// machine can follow several sets, so their order must not matter: blocking rules of any
// set count before allowing ones. The machine's own rules come first of all.

const aclPrefix = "virtomir-acl-"

var aclID = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{1,39}$`)

// ACLFilterName is the nwfilter of a rule set.
func ACLFilterName(id string) string { return aclPrefix + id }

// CheckRules says what is wrong with a set's rules.
func CheckRules(rules []FirewallRule) error {
	if len(rules) > maxACLRules {
		return invalidf("A rule set has at most %d rules.", maxACLRules)
	}
	for i, r := range rules {
		if err := r.validate(); err != nil {
			return fmt.Errorf("rule %d: %w", i+1, err)
		}
	}
	return nil
}

func buildACL(id string, rules []FirewallRule) (string, error) {
	if !aclID.MatchString(id) {
		return "", invalidf("%q is not a rule set.", id)
	}
	if err := CheckRules(rules); err != nil {
		return "", err
	}
	f := libvirtxml.NWFilter{Name: ACLFilterName(id), Chain: "root"}
	for i, r := range rules {
		p := aclAllow + i
		if r.Action != "accept" {
			p = aclBlock + i
		}
		f.Entries = append(f.Entries, ruleEntries(r, p)...)
	}
	return f.Marshal()
}

// DefineACL writes a set's rules; running machines that follow it get them at once.
func (c *Client) DefineACL(id string, rules []FirewallRule) error {
	doc, err := buildACL(id, rules)
	if err != nil {
		return err
	}
	l, err := c.conn()
	if err != nil {
		return err
	}
	return defineFilter(l, ACLFilterName(id), doc)
}

// RemoveACL deletes a set's filter; libvirt refuses while a machine's filter refers to it.
func (c *Client) RemoveACL(id string) error {
	l, err := c.conn()
	if err != nil {
		return err
	}
	f, err := l.NwfilterLookupByName(ACLFilterName(id))
	if err != nil {
		return nil
	}
	return classify(l.NwfilterUndefine(f))
}

// ACLUsers lists the machines of this host per rule set.
func (c *Client) ACLUsers() (map[string][]string, error) {
	l, err := c.conn()
	if err != nil {
		return nil, err
	}
	filters, _, err := l.ConnectListAllNwfilters(1, 0)
	if err != nil {
		return nil, classify(err)
	}
	out := map[string][]string{}
	for _, f := range filters {
		uuid, ok := strings.CutPrefix(f.Name, "virtomir-")
		if !ok || strings.HasPrefix(f.Name, aclPrefix) {
			continue
		}
		doc, err := l.NwfilterGetXMLDesc(f, 0)
		if err != nil {
			continue
		}
		fw, err := parseFilter(doc)
		if err != nil {
			continue
		}
		for _, id := range fw.ACLs {
			out[id] = append(out[id], uuid)
		}
	}
	return out, nil
}
