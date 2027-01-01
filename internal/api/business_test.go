package api

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/onurbaydas/virtomir/internal/auth"
	"github.com/onurbaydas/virtomir/internal/billing"
	"github.com/onurbaydas/virtomir/internal/project"
	"github.com/onurbaydas/virtomir/internal/virt"
)

// anyoneAuthn lets everybody in who knows the password.
type anyoneAuthn struct{}

func (anyoneAuthn) Authenticate(_ context.Context, _, p string) error {
	if p != "pw" {
		return auth.ErrBadCredentials
	}
	return nil
}

func businessServer(t *testing.T) (http.Handler, *businessAPI) {
	t.Helper()
	pj, err := project.Open(filepath.Join(t.TempDir(), "projects.json"))
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range []project.Project{
		{ID: "shop", Name: "Shop", Members: []project.Member{{Kind: "user", Name: "ada", Role: "admin"}, {Kind: "user", Name: "ben", Role: "viewer"}}},
		{ID: "bank", Name: "Bank", Members: []project.Member{{Kind: "user", Name: "cem", Role: "admin"}}},
	} {
		if _, err := pj.Create(p); err != nil {
			t.Fatal(err)
		}
	}
	groups := func(string) []string { return nil }
	m := auth.New(anyoneAuthn{}, RoleOfWithProjects(func(u string) auth.Role {
		return map[string]auth.Role{"onur": auth.Admin, "view": auth.Viewer}[u]
	}, pj, nil, groups))
	b := &fakeBackend{domains: []virt.Domain{{UUID: "U-1", Name: "web", Project: "shop", VCPUs: 2, MaxMemoryKiB: 2 << 20, State: virt.StateRunning}}}
	s := NewServer(Options{Backend: b, Live: &fakeLive{}, Auth: m, Projects: pj, GroupsOf: groups, StateDir: t.TempDir(), Log: slog.New(slog.NewTextHandler(io.Discard, nil))})
	a := newBusinessAPI(s)
	mux := newRouteMux()
	s.authRoutes(mux)
	a.routes(mux)
	return secureHeaders(s.guard(mux)), a
}

func TestBusiness(t *testing.T) {
	h, a := businessServer(t)
	boss, ada, ben, cem, view := signIn(t, h, "onur"), signIn(t, h, "ada"), signIn(t, h, "ben"), signIn(t, h, "cem"), signIn(t, h, "view")
	ok := func(rec *httptest.ResponseRecorder, code int, want string) {
		t.Helper()
		if rec.Code != code || !strings.Contains(rec.Body.String(), want) {
			t.Fatalf("%d %s, want %d %s", rec.Code, rec.Body, code, want)
		}
	}
	ok(do(h, "PUT", "/api/v1/business/prices", `{"name":"Std","currency":"EUR","versions":[{"from":"2020-01-01","prices":{"cpu":"0.01"}}]}`, boss), 200, `"cpu":"0.01"`)
	ok(do(h, "PUT", "/api/v1/business/settings", `{"seller":{"name":"Host"},"taxRate":"20","dueDays":10}`, boss), 200, `"series":"INV"`)
	ok(do(h, "PUT", "/api/v1/business/customers", `{"name":"Shop Ltd","projects":["nope"]}`, boss), 422, "no project nope")
	ok(do(h, "PUT", "/api/v1/business/customers", `{"name":"Shop Ltd","projects":["shop"],"brand":{"title":"Shop Cloud","accent":"#ffee00","domain":"cloud.shop.example"}}`, boss), 200, `"id"`)

	// Last month: two machines, one of somebody else.
	mo := billing.MonthOf(time.Now().UTC().AddDate(0, 0, -time.Now().UTC().Day()))
	at := mo.Start().Add(time.Hour)
	for i := range 61 {
		if err := a.meter.Tick(at.Add(time.Duration(i)*time.Minute), []billing.Sample{{Machine: "u-1", Name: "web", Project: "shop", Running: true, VCPUs: 100}, {Machine: "u-2", Name: "x", Project: "bank", Running: true, VCPUs: 900}}); err != nil {
			t.Fatal(err)
		}
	}
	rec := do(h, "GET", "/api/v1/business/drafts?month="+string(mo), "", boss)
	ok(rec, 200, `"net":100,`)
	c := a.book.Customers()[0]
	ok(do(h, "POST", "/api/v1/business/invoices", `{"customer":"`+c.ID+`","month":"`+string(mo)+`"}`, boss), 201, `"total":120,`)
	ok(do(h, "POST", "/api/v1/business/invoices", `{"customer":"`+c.ID+`","month":"`+string(mo)+`"}`, boss), 409, "credit note")
	n := a.book.Invoices("")[0].Number

	// Nobody but admins reads /business; a customer's admin reads their own invoices only.
	for _, who := range []*http.Cookie{ada, ben, cem, view} {
		for _, p := range []string{"", "/invoices", "/invoices/" + n, "/usage", "/drafts"} {
			ok(do(h, "GET", "/api/v1/business"+p, "", who), 403, "")
		}
		ok(do(h, "POST", "/api/v1/business/invoices/"+n+"/credit", `{"reason":"x"}`, who), 403, "")
	}
	ok(do(h, "GET", "/api/v1/account/portal", "", ada), 200, n)
	ok(do(h, "GET", "/api/v1/account/invoices/"+n+"?format=html&lang=tr", "", ada), 200, "1.20 EUR")
	if rec := do(h, "GET", "/api/v1/account/portal", "", ben); strings.Contains(rec.Body.String(), n) || !strings.Contains(rec.Body.String(), "Shop Cloud") {
		t.Errorf("a viewer of the project: %s", rec.Body)
	}
	for _, who := range []*http.Cookie{ben, cem, view} {
		ok(do(h, "GET", "/api/v1/account/invoices/"+n, "", who), 404, "")
	}
	ok(do(h, "GET", "/api/v1/account/portal", "", cem), 200, `"portal":null`)
	ok(do(h, "GET", "/api/v1/account/portal", "", nil), 401, "")

	// Before signing in, only the look and only on the customer's own domain.
	ok(do(h, "GET", "/api/v1/auth/portal", "", nil), 200, `"portal":null`)
	req := httptest.NewRequest("GET", "/api/v1/auth/portal", nil)
	req.Host = "cloud.shop.example:8420"
	out := httptest.NewRecorder()
	h.ServeHTTP(out, req)
	ok(out, 200, "Shop Cloud")
	if strings.Contains(out.Body.String(), "Ltd") || strings.Contains(out.Body.String(), "ffee00") {
		t.Errorf("too much, or a colour nobody can read: %s", out.Body)
	}

	ok(do(h, "POST", "/api/v1/business/invoices/"+n+"/credit", `{"net":0,"reason":"Mistake"}`, boss), 201, `"total":-120,`)
}

func TestBudgetStopsOrdersOnly(t *testing.T) {
	_, a := businessServer(t)
	if _, err := a.book.PutPriceList(billing.PriceList{Name: "P", Currency: "EUR", Versions: []billing.PriceVersion{{From: "2020-01-01", Prices: map[string]billing.Dec{billing.CPU: 1_000_000}}}}); err != nil {
		t.Fatal(err)
	}
	may := func() (bool, string) {
		rec := httptest.NewRecorder()
		return a.mayOrder(rec, httptest.NewRequest("POST", "/", nil), "shop"), rec.Body.String()
	}
	if ok, _ := may(); !ok {
		t.Error("refused without a budget")
	}
	if err := a.book.SetBudget(billing.Budget{Project: "shop", Amount: 100, StopOrders: true}); err != nil {
		t.Fatal(err)
	}
	now := time.Now().Add(-time.Minute)
	s, err := a.samples(t.Context())
	if err != nil || len(s) != 1 || s[0].Machine != "u-1" || s[0].MemoryMiB != 2048 || !s[0].Running {
		t.Fatalf("%+v %v", s, err)
	}
	s[0].VCPUs = 6000
	for _, at := range []time.Time{now, now.Add(time.Minute)} {
		if err := a.meter.Tick(at, s); err != nil {
			t.Fatal(err)
		}
	}
	if ok, msg := may(); ok || !strings.Contains(msg, "used up") {
		t.Errorf("%v %s", ok, msg)
	}
	a.watchBudgets(t.Context())
	if g := a.book.Budgets()[0]; g.Warned != 100 {
		t.Errorf("%+v", g)
	}
}
