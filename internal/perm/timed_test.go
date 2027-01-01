package perm

import (
	"testing"
	"time"
)

func TestTimedGrants(t *testing.T) {
	now := time.Now()
	g := Grant{ID: TimedID(now.Add(time.Hour))}
	if at, ok := g.Until(); !ok || at.Unix() != now.Add(time.Hour).Unix() || g.Over(now) || !g.Over(now.Add(time.Hour)) {
		t.Errorf("%s ends %v", g.ID, at)
	}
	if (Grant{ID: NewID()}).Over(now.AddDate(100, 0, 0)) {
		t.Error("an ordinary grant ended")
	}
	if !(Grant{ID: "until-nonsense"}).Over(now) {
		t.Error("an unreadable end counts as over")
	}
}
