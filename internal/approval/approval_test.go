package approval

import (
	"errors"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func held(t *testing.T, s *Store, user, uri string) Request {
	t.Helper()
	r, fresh, err := s.Hold(Request{User: user, Method: "DELETE", URI: uri, Kinds: []string{"machine"}, Body: []byte(`{"password":"hunter2"}`)})
	if err != nil || !fresh {
		t.Fatalf("hold: %v fresh=%v", err, fresh)
	}
	return r
}

func on2(t *testing.T, path string) *Store {
	t.Helper()
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.SetPolicy(Policy{Enabled: true, Kinds: []string{"machine"}}, []string{"ayse", "deniz"}); err != nil {
		t.Fatal(err)
	}
	return s
}

func TestPolicyNeedsTwoPeople(t *testing.T) {
	s, _ := Open("")
	for name, c := range map[string]struct {
		p      Policy
		admins []string
		ok     bool
	}{
		"one admin":                {Policy{Enabled: true, Kinds: []string{"machine"}}, []string{"ayse"}, false},
		"one person, two accounts": {Policy{Enabled: true, Kinds: []string{"machine"}}, []string{"ayse", "Ayse@ldap"}, false},
		"two":                      {Policy{Enabled: true, Kinds: []string{"machine"}}, []string{"ayse", "deniz"}, true},
		"nothing chosen":           {Policy{Enabled: true}, []string{"ayse", "deniz"}, false},
		"only the fixed kind":      {Policy{Enabled: true, Kinds: []string{KindPolicy}}, []string{"ayse", "deniz"}, false},
		"one approver":             {Policy{Enabled: true, Kinds: []string{"machine"}, Approvers: []string{"ayse"}}, []string{"ayse", "deniz"}, false},
		"approver is no admin":     {Policy{Enabled: true, Kinds: []string{"machine"}, Approvers: []string{"ayse", "mert"}}, []string{"ayse", "deniz"}, false},
		"unknown kind":             {Policy{Kinds: []string{"nope"}}, nil, false},
		"off with one admin":       {Policy{Kinds: []string{"machine"}}, []string{"ayse"}, true},
		"too long":                 {Policy{Hours: 1000}, nil, false},
	} {
		if _, err := s.SetPolicy(c.p, c.admins); (err == nil) != c.ok {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func TestOwnRequestIsNotApproved(t *testing.T) {
	s := on2(t, "")
	r := held(t, s, "ayse", "/api/v1/domains/u1")
	for _, by := range []string{"ayse", "AYSE", "ayse@ldap", "ayse@sso"} {
		if _, err := s.Claim(r.ID, r.Fingerprint, by, ""); !errors.Is(err, ErrRefused) {
			t.Errorf("%s approved: %v", by, err)
		}
	}
	if _, err := s.Claim(r.ID, "x"+r.Fingerprint[1:], "deniz", ""); !errors.Is(err, ErrRefused) {
		t.Errorf("another fingerprint: %v", err)
	}
	if _, err := s.Claim(r.ID, r.Fingerprint, "deniz", ""); err != nil {
		t.Errorf("deniz: %v", err)
	}
}

func TestRunsOnce(t *testing.T) {
	s := on2(t, filepath.Join(t.TempDir(), "approvals"))
	r := held(t, s, "ayse", "/api/v1/domains/u1")
	var got atomic.Int32
	var wg sync.WaitGroup
	for range 20 {
		wg.Go(func() {
			if _, err := s.Claim(r.ID, r.Fingerprint, "deniz", ""); err == nil {
				got.Add(1)
			}
		})
	}
	wg.Wait()
	if got.Load() != 1 {
		t.Fatalf("claimed %d times", got.Load())
	}
	f, err := s.Finish(r.ID, 200, "", "job1")
	if err != nil || f.State != Done || f.Body != nil {
		t.Errorf("finish: %+v %v", f, err)
	}
	if _, err := s.Claim(r.ID, r.Fingerprint, "deniz", ""); err == nil {
		t.Error("claimed again after it ran")
	}
}

func TestStoppedWhileRunningIsNeverRunAgain(t *testing.T) {
	path := filepath.Join(t.TempDir(), "approvals")
	s := on2(t, path)
	r := held(t, s, "ayse", "/api/v1/domains/u1")
	w := held(t, s, "ayse", "/api/v1/domains/u2")
	if _, err := s.Claim(r.ID, r.Fingerprint, "deniz", ""); err != nil {
		t.Fatal(err)
	}
	raw, _ := os.ReadFile(path)
	if len(raw) == 0 || strings.Contains(string(raw), "hunter2") || strings.Contains(string(raw), "domains") {
		t.Error("the file is empty or readable")
	}
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	if g, _ := s.Get(r.ID); g.State != Unknown {
		t.Errorf("state %s", g.State)
	}
	if _, err := s.Claim(r.ID, r.Fingerprint, "deniz", ""); err == nil {
		t.Error("ran again")
	}
	if g, err := s.Claim(w.ID, w.Fingerprint, "deniz", ""); err != nil || string(g.Body) != `{"password":"hunter2"}` {
		t.Errorf("the waiting one: %v %s", err, g.Body)
	}
}

func TestLapses(t *testing.T) {
	s := on2(t, "")
	now := time.Now()
	s.now = func() time.Time { return now }
	r := held(t, s, "ayse", "/api/v1/domains/u1")
	now = now.Add(24 * time.Hour)
	if _, err := s.Claim(r.ID, r.Fingerprint, "deniz", ""); !errors.Is(err, ErrRefused) {
		t.Errorf("a lapsed request: %v", err)
	}
	if g, _ := s.Get(r.ID); g.State != Expired {
		t.Errorf("state %s", g.State)
	}
	if _, err := s.Break(r.ID, r.Fingerprint, "ayse", "the machine burns down"); err == nil {
		t.Error("a lapsed request through the glass")
	}
	if err := s.Sweep(); err != nil {
		t.Error(err)
	}
}

func TestBreakGlass(t *testing.T) {
	s := on2(t, "")
	r := held(t, s, "ayse", "/api/v1/domains/u1")
	if _, err := s.Break(r.ID, r.Fingerprint, "ayse", "now"); !errors.Is(err, ErrInvalid) {
		t.Errorf("without a reason: %v", err)
	}
	if _, err := s.Break(r.ID, r.Fingerprint, "deniz", "because I say so"); !errors.Is(err, ErrRefused) {
		t.Errorf("somebody else's: %v", err)
	}
	if _, err := s.Break(r.ID, r.Fingerprint, "ayse", "nobody answers the phone"); err != nil {
		t.Fatal(err)
	}
	_, _ = s.Finish(r.ID, 200, "", "")
	if _, err := s.Acknowledge(r.ID, "ayse@ldap"); err == nil {
		t.Error("took note of their own")
	}
	if g, err := s.Acknowledge(r.ID, "deniz"); err != nil || g.Seen != "deniz" {
		t.Errorf("%+v %v", g, err)
	}
	// A token never gets through the glass.
	k, _, _ := s.Hold(Request{User: "ayse", TokenID: "t1", Token: "ci", Method: "DELETE", URI: "/x"})
	if _, err := s.Break(k.ID, k.Fingerprint, "ayse", "nobody answers the phone"); err == nil {
		t.Error("a token's request through the glass")
	}
}

func TestNotKeptTwiceAndNotWithoutEnd(t *testing.T) {
	s := on2(t, "")
	a := held(t, s, "ayse", "/api/v1/domains/u1")
	b, fresh, err := s.Hold(Request{User: "ayse", Method: "DELETE", URI: "/api/v1/domains/u1", Body: []byte(`{"password":"hunter2"}`)})
	if err != nil || fresh || b.ID != a.ID {
		t.Errorf("%v %v", fresh, err)
	}
	for i := range maxPerUser {
		_, _, err = s.Hold(Request{User: "ayse", Method: "DELETE", URI: "/n/" + string(rune('a'+i))})
	}
	if !errors.Is(err, ErrRefused) {
		t.Errorf("one user holds more than %d: %v", maxPerUser, err)
	}
	if _, _, err := s.Hold(Request{User: "deniz", Method: "PUT", URI: "/x", Body: make([]byte, MaxBody+1)}); err == nil {
		t.Error("a huge body")
	}
}

func TestRefuseNeedsReason(t *testing.T) {
	s := on2(t, "")
	r := held(t, s, "ayse", "/api/v1/domains/u1")
	if _, err := s.Refuse(r.ID, "deniz", " "); !errors.Is(err, ErrInvalid) {
		t.Error(err)
	}
	if g, err := s.Refuse(r.ID, "deniz", "it is still in use"); err != nil || g.State != Refused || g.Body != nil {
		t.Errorf("%+v %v", g, err)
	}
	r = held(t, s, "ayse", "/api/v1/domains/u1")
	if g, err := s.Refuse(r.ID, "ayse", ""); err != nil || g.State != Withdrawn {
		t.Errorf("%+v %v", g, err)
	}
}

func TestKindsOf(t *testing.T) {
	q := func(s string) url.Values { v, _ := url.ParseQuery(s); return v }
	for _, c := range []struct {
		pattern, query, body, want string
	}{
		{"DELETE /api/v1/domains/{uuid}", "", "", "machine"},
		{"DELETE /api/v1/domains/{uuid}", "storage=remove", "", "machine,disk"},
		{"GET /api/v1/domains/{uuid}", "", "", ""},
		{"PUT /api/v1/domains/{uuid}/firewall", "", `{"enabled":true}`, "firewall"},
		{"PUT /api/v1/domains/{uuid}/firewall", "", `{"enabled":false}`, "firewall-off,firewall"},
		{"PUT /api/v1/domains/{uuid}/firewall", "", `{}`, "firewall-off,firewall"},
		{"PUT /api/v1/domains/{uuid}/firewall", "", `nonsense`, "firewall-off,firewall"},
		{"PUT /api/v1/schedules", "", `{"id":"s1"}`, "backup"},
		{"PUT /api/v1/schedules", "", `{"kind":"backup"}`, ""},
		{"PUT /api/v1/approvals/policy", "", `{}`, "policy"},
		{"POST /api/v1/domains", "", `{}`, ""},
	} {
		if got := strings.Join(KindsOf(c.pattern, q(c.query), []byte(c.body)), ","); got != c.want {
			t.Errorf("%s ?%s %s = %q, want %q", c.pattern, c.query, c.body, got, c.want)
		}
	}
	s := on2(t, "")
	if got := s.Needs([]string{"firewall", "machine", KindPolicy}); !slices.Equal(got, []string{"machine", KindPolicy}) {
		t.Errorf("needs %v", got)
	}
}

func TestMask(t *testing.T) {
	got := Mask("application/json", []byte(`{"name":"x","adminPassword":"p1","ldap":{"bindSecret":"p2","url":"ldap://u:p3@h","hasPassword":true},"keys":[{"key":"p4"}],"n":12345678901234567890,"password":""}`))
	for _, bad := range []string{"p1", "p2", "p3", "p4"} {
		if strings.Contains(got, bad) {
			t.Errorf("%s is shown: %s", bad, got)
		}
	}
	for _, want := range []string{`"name": "x"`, "ldap://u:", `"hasPassword": true`, "12345678901234567890", `"password": ""`} {
		if !strings.Contains(got, want) {
			t.Errorf("%s is missing: %s", want, got)
		}
	}
	if got := Mask("application/xml", []byte(`<graphics type='vnc' passwd="p1"/><secret>p2</secret>`)); strings.Contains(got, "p1") || strings.Contains(got, "p2") {
		t.Error(got)
	}
	if got := MaskURI("/x?token=p1&name=y&To%6ben=p2"); strings.Contains(got, "p1") || strings.Contains(got, "p2") || !strings.Contains(got, "name=y") {
		t.Error(got)
	}
}

func TestClear(t *testing.T) {
	for body, ok := range map[string]bool{
		`{"a":1,"b":{"a":2}}`: true, `[{"a":1},{"a":1}]`: true, `{"enabled":true,"Enabled":false}`: false, `{"a":1,"a":2}`: false,
		`{"kinds":1,"` + "\u212a" + `inds":2}`: false, `{"a":1} {"a":2}`: false, `{"a":1`: false, ``: false,
	} {
		if err := Clear([]byte(body)); (err == nil) != ok {
			t.Errorf("%s: %v", body, err)
		}
	}
}
