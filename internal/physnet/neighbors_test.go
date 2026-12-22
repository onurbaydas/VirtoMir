package physnet

import (
	"context"
	"errors"
	"net/netip"
	"testing"
)

type oneAnswer struct {
	out string
	err error
}

func (o oneAnswer) Run(context.Context, string, ...string) ([]byte, error) {
	return []byte(o.out), o.err
}

func TestTaken(t *testing.T) {
	got := Taken(t.Context(), oneAnswer{out: `[{"dst":"192.0.2.5","dev":"br0","lladdr":"52:54:00:AA:00:01","state":["STALE"]},
		{"dst":"192.0.2.6","dev":"br0","state":["FAILED"]},{"dst":"192.0.2.7","lladdr":"52:54:00:aa:00:02","state":["INCOMPLETE"]},
		{"dst":"2001:db8::5","lladdr":"52:54:00:aa:00:03","state":["REACHABLE"]},{"dst":"?","lladdr":"x"}]`})
	if len(got) != 2 || got[netip.MustParseAddr("192.0.2.5")] != "52:54:00:aa:00:01" || got[netip.MustParseAddr("2001:db8::5")] == "" {
		t.Errorf("%v", got)
	}
	for _, r := range []oneAnswer{{err: errors.New("no ip")}, {out: "not json"}} {
		if n := len(Taken(t.Context(), r)); n != 0 {
			t.Errorf("%+v: %d", r, n)
		}
	}
	if a := netip.MustParseAddr("192.0.2.9"); !Answers(t.Context(), oneAnswer{}, a) || Answers(t.Context(), oneAnswer{err: errors.New("exit 1")}, a) {
		t.Error("ping's answer is read the wrong way round")
	}
}
