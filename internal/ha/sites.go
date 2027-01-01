package ha

import (
	"slices"
)

// SiteState is what losing a whole site (a building, a data center) would mean, worked out
// from the members and the settings, as if every other member were up (ADR-0104).
type SiteState struct {
	Name string `json:"name"`
	// Nodes are the IDs of the members that stand there.
	Nodes []string `json:"nodes"`
	// Machines is how many protected machines run there.
	Machines int `json:"machines"`
	// WitnessHere: the witness stands there too, so its vote goes with the site.
	WitnessHere bool `json:"witnessHere,omitempty"`
	// Votes is what the others keep of TotalVotes when this site is gone; Required is a majority.
	Votes      int  `json:"votes"`
	TotalVotes int  `json:"totalVotes"`
	Required   int  `json:"required"`
	Quorate    bool `json:"quorate"`
	// ByHand are the members (IDs) whose machines would wait for an admin's word that they are
	// off: a BMC loses its power together with its site, so only a watchdog proves it.
	ByHand []string `json:"byHand"`
	// Split: the witness votes for both sides at once when they lose sight of each other, so
	// not even a watchdog proves that a site is off.
	Split bool `json:"split,omitempty"`
}

func (m *Manager) sites() map[string]string {
	if m.Sites == nil {
		return nil
	}
	return m.Sites()
}

// siteStates judges every site; fewer than two sites are no sites.
func siteStates(cfg Config, members []Node, sites map[string]string, machines map[string]int) []SiteState {
	byName := map[string]*SiteState{}
	names := []string{}
	for _, n := range members {
		name := sites[n.ID]
		if name == "" {
			continue
		}
		s := byName[name]
		if s == nil {
			s = &SiteState{Name: name, ByHand: []string{}}
			byName[name] = s
			names = append(names, name)
		}
		s.Nodes = append(s.Nodes, n.ID)
		s.Machines += machines[n.ID]
	}
	out := []SiteState{}
	if len(names) < 2 {
		return out
	}
	slices.Sort(names)
	for _, name := range names {
		s := byName[name]
		s.TotalVotes, s.Votes = len(members), len(members)-len(s.Nodes)
		theirs := len(s.Nodes)
		if cfg.Witness != "" {
			s.TotalVotes++
			s.WitnessHere = cfg.WitnessSite == name
			if !s.WitnessHere {
				s.Votes++
			}
			if s.WitnessHere || !IsLeaseWitness(cfg.Witness) {
				theirs++
			}
		}
		s.Required = s.TotalVotes/2 + 1
		s.Quorate = s.Votes >= s.Required
		s.Split = s.Quorate && theirs >= s.Required
		for _, id := range s.Nodes {
			if machines[id] > 0 && (!cfg.Watchdog || s.Split) {
				s.ByHand = append(s.ByHand, id)
			}
		}
		out = append(out, *s)
	}
	return out
}
