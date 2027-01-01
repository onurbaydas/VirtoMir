package api

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/onurbaydas/virtomir/internal/journal"
)

// journalNode gives a member of a cluster journals.
func journalNode(t *testing.T, n *testNode, state string) (*journalHost, func()) {
	t.Helper()
	h := &journalHost{fakeBackend: n.backend, pool: t.TempDir(), state: []byte(strings.Repeat(state, 4096)[:4096])}
	n.api.backend = h
	a, err := newJournalAPI(n.api, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	n.api.journal = a
	n.srv.Config.Handler = n.api.Handler()
	ctx, stop := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { defer close(done); a.Run(ctx) }()
	end := func() { stop(); <-done }
	t.Cleanup(end)
	return h, end
}

func TestJournalCopyBetweenMembers(t *testing.T) {
	a, b := newTestNode(t, "alpha", nil), newTestNode(t, "beta", nil)
	_, stopA := journalNode(t, a, "what alpha wrote ")
	hb, _ := journalNode(t, b, "x")
	joinNodes(t, a, b)
	admin, other := a.signIn(t, "onur"), b.signIn(t, "onur")
	id := b.store.SelfID()
	settings := func(pool string) string {
		return `{"mode":"interval","pool":"vault","keepHours":24,"maxGiB":10,"intervalMinutes":5,"enabled":true,"copyTo":"` + id + `","copyPool":"` + pool + `"}`
	}
	path := "/api/v1/domains/" + journalVM + "/journal"
	if r, body := admin.req("GET", "/api/v1/hosts/"+id+"/journals/pools", ""); r.StatusCode != 200 || !strings.Contains(body, "vault") {
		t.Fatal("pools there:", r.StatusCode, body)
	}
	if r, body := admin.req("PUT", path, settings("nowhere")); r.StatusCode != http.StatusConflict || !strings.Contains(body, "nowhere") {
		t.Error("a pool that is not there:", r.StatusCode, body)
	}
	if r, body := admin.req("PUT", path, settings("vault")); r.StatusCode != 200 {
		t.Fatal(r.StatusCode, body)
	}
	var v JournalView
	for end := time.Now().Add(40 * time.Second); ; time.Sleep(200 * time.Millisecond) {
		_, body := admin.req("GET", path, "")
		if v = (JournalView{}); json.Unmarshal([]byte(body), &v) != nil || v.Journal == nil {
			t.Fatal(body)
		}
		if v.Journal.Copy != nil && v.Journal.Copy.State == "live" && !v.Journal.Copy.Until.IsZero() {
			break
		}
		if time.Now().After(end) {
			t.Fatalf("no copy: %+v", v.Journal.Copy)
		}
	}
	// A person cannot speak as a host, neither there nor through this one.
	for _, c := range []*browser{admin, other} {
		if r, _ := c.req("GET", peerJournals+journalVM+"?pool=vault", ""); r.StatusCode != http.StatusForbidden {
			t.Error("the protocol of the members is open:", r.StatusCode)
		}
	}
	if r, _ := admin.req("DELETE", "/api/v1/hosts/"+id+"/cluster/peer/journals/"+journalVM+"?pool=vault", ""); r.StatusCode < 400 {
		t.Error("the protocol of the members is forwarded")
	}
	var l struct{ Journals []journal.Foreign }
	_, body := other.req("GET", "/api/v1/journals/foreign", "")
	if json.Unmarshal([]byte(body), &l) != nil || len(l.Journals) != 1 || !l.Journals[0].Copy || !l.Journals[0].Complete {
		t.Fatal(body)
	}
	stopA()
	// What alpha sent last may still be on its way to the disk here; until then it counts as writing.
	for end := time.Now().Add(30 * time.Second); ; time.Sleep(200 * time.Millisecond) {
		err := b.api.journal.m.TakeOver(t.Context(), "vault", journalVM)
		if err == nil {
			break
		}
		if !strings.Contains(err.Error(), "still writes") || time.Now().After(end) {
			t.Fatal(err)
		}
	}
	if _, _, err := b.api.journal.m.MakeMachine(t.Context(), journalVM, time.Time{}, journal.NewMachine{Name: "db"}, func(string) {}); err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(string(hb.made), "what alpha wrote") {
		t.Error("the machine made there has something else on its disk")
	}
}
