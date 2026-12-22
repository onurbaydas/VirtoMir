package virt

import (
	"errors"
	"slices"
	"testing"
)

// The guest thaws whatever happens to the backup, and an agent that is not there is no reason
// not to back up.
func TestWhileFrozen(t *testing.T) {
	boom := errors.New("boom")
	for name, c := range map[string]struct {
		freeze, begin error
		thaws         []error // outcomes, one per try
		want          []string
		thawErr       bool
	}{
		"clean":             {thaws: []error{nil}, want: []string{"freeze", "begin", "thaw"}},
		"backup refused":    {begin: boom, thaws: []error{nil}, want: []string{"freeze", "begin", "thaw"}},
		"no agent":          {freeze: boom, thaws: []error{boom}, want: []string{"freeze", "begin", "thaw"}},
		"thaw second time":  {thaws: []error{boom, nil}, want: []string{"freeze", "begin", "thaw", "thaw"}},
		"thaw never":        {thaws: []error{boom, boom, boom}, want: []string{"freeze", "begin", "thaw", "thaw", "thaw"}, thawErr: true},
		"froze but timeout": {freeze: boom, thaws: []error{nil}, want: []string{"freeze", "begin", "thaw"}},
	} {
		var did []string
		freezeErr, thawErr, err := whileFrozen(
			func() error { did = append(did, "freeze"); return c.freeze },
			func() error {
				did = append(did, "thaw")
				out := c.thaws[0]
				c.thaws = c.thaws[1:]
				return out
			},
			func() error { did = append(did, "begin"); return c.begin })
		if !slices.Equal(did, c.want) || !errors.Is(freezeErr, c.freeze) || !errors.Is(err, c.begin) || (thawErr != nil) != c.thawErr {
			t.Errorf("%s: did %v; freeze %v, thaw %v, begin %v", name, did, freezeErr, thawErr, err)
		}
	}
	if s, note := consistencyOf(nil); s != "frozen" || note != "" {
		t.Error(s, note)
	}
	if s, note := consistencyOf(boom); s != "crash" || note != "boom" {
		t.Error(s, note)
	}
}
