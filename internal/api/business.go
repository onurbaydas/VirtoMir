package api

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/onurbaydas/virtomir/internal/auth"
	"github.com/onurbaydas/virtomir/internal/billing"
	"github.com/onurbaydas/virtomir/internal/virt"
)

// Customers and their money: who owns which projects, what the machines in them use, price
// lists, invoices, credit notes and budgets (internal/billing). Everything under /business is
// for admins. A customer's own people read their portal under /account/portal and, as admins of
// a project, their invoices; /auth/portal says how the sign-in page of a customer's domain
// looks and nothing else.

type businessAPI struct {
	s     *Server
	book  *billing.Book
	meter *billing.Meter
	// backups remembers what backups take between two looks at the folder.
	backups   map[string]int64
	backupsAt time.Time
}

func newBusinessAPI(s *Server) *businessAPI {
	a := &businessAPI{s: s}
	if s.stateDir == "" {
		return a
	}
	// A state folder that is not there is a disk that is not mounted: nothing is made in its place.
	if _, err := os.Stat(s.stateDir); err != nil {
		s.log.Error("metering", "err", err)
		return a
	}
	dir := filepath.Join(s.stateDir, "billing")
	var err error
	if a.meter, err = billing.OpenMeter(filepath.Join(dir, "usage")); err != nil {
		s.log.Error("metering", "err", err)
	}
	if a.book, err = billing.OpenBook(dir); err != nil {
		s.log.Error("invoices", "err", err)
	}
	return a
}

func init() {
	num, str := map[string]any{"type": "integer"}, map[string]any{"type": "string"}
	inv := schemaFor[billing.Invoice]()
	for path, sch := range map[string]map[string]any{
		"/settings":  schemaFor[billing.Settings](),
		"/customers": schemaFor[billing.Customer](),
		"/prices":    schemaFor[billing.PriceList](),
		"/budgets":   objOf(map[string]any{"project": str, "amount": num, "stopOrders": map[string]any{"type": "boolean"}}),
		"/invoices":  objOf(map[string]any{"customer": str, "month": str}),

		"/invoices/{number}/credit": objOf(map[string]any{"net": num, "reason": str}),
	} {
		typedBodies["/api/v1/business"+path] = sch
	}
	responseSchemas["GET /api/v1/business"] = objOf(map[string]any{
		"settings": schemaFor[billing.Settings](), "customers": schemaFor[[]billing.Customer](), "prices": schemaFor[[]billing.PriceList](),
		"metrics": schemaFor[[]PriceMetric](), "currencies": schemaFor[[]string](), "month": str, "budgets": schemaFor[[]billing.Spent](), "warning": str, "damaged": str})
	responseSchemas["GET /api/v1/business/drafts"] = objOf(map[string]any{
		"month": str, "over": map[string]any{"type": "boolean"}, "drafts": schemaFor[[]DraftInvoice](), "unwatched": num, "warning": str})
	responseSchemas["GET /api/v1/business/invoices"] = listIn("invoices", inv)
	responseSchemas["POST /api/v1/business/invoices"] = inv
	responseSchemas["POST /api/v1/business/invoices/{number}/credit"] = inv
	portal := map[string]any{"anyOf": []any{schemaFor[Portal](), map[string]any{"type": "null"}}}
	responseSchemas["GET /api/v1/account/portal"] = objOf(map[string]any{"portal": portal, "customer": str, "invoices": schemaFor[[]billing.Invoice]()})
	responseSchemas["GET /api/v1/auth/portal"] = objOf(map[string]any{"portal": portal})
}

func (a *businessAPI) routes(mux *routeMux) {
	// Admin.
	mux.named("GET /api/v1/business", "getBusiness", a.admin(a.overview))
	mux.named("PUT /api/v1/business/settings", "setBillingSettings", a.admin(a.putSettings))
	mux.named("PUT /api/v1/business/customers", "saveCustomer", a.admin(a.putCustomer))
	mux.named("DELETE /api/v1/business/customers/{id}", "deleteCustomer", a.admin(a.deleteCustomer))
	mux.named("PUT /api/v1/business/customers/{id}/logo", "setCustomerLogo", a.admin(a.putLogo))
	mux.named("DELETE /api/v1/business/customers/{id}/logo", "deleteCustomerLogo", a.admin(a.deleteLogo))
	mux.named("PUT /api/v1/business/prices", "savePriceList", a.admin(a.putPrices))
	mux.named("DELETE /api/v1/business/prices/{id}", "deletePriceList", a.admin(a.deletePrices))
	mux.named("PUT /api/v1/business/budgets", "setProjectBudget", a.admin(a.putBudget))
	mux.named("GET /api/v1/business/usage", "getMeteredUsage", a.admin(a.usage))
	mux.named("GET /api/v1/business/drafts", "listInvoiceDrafts", a.admin(a.drafts))
	mux.named("GET /api/v1/business/invoices", "listInvoices", a.admin(a.invoices))
	mux.named("POST /api/v1/business/invoices", "issueInvoice", a.admin(a.issue))
	mux.named("GET /api/v1/business/invoices/{number}", "getInvoice", a.admin(a.invoice))
	mux.named("POST /api/v1/business/invoices/{number}/credit", "creditInvoice", a.admin(a.credit))
	// Everybody who is signed in, about their own customer only.
	mux.HandleFunc("GET /api/v1/account/portal", a.myPortal)
	mux.HandleFunc("GET /api/v1/account/portal/logo", a.myLogo)
	mux.HandleFunc("GET /api/v1/account/invoices/{number}", a.myInvoice)
	// Before the sign-in.
	mux.HandleFunc("GET /api/v1/auth/portal", a.publicPortal)
	mux.HandleFunc("GET /api/v1/auth/portal/logo", a.publicLogo)
}

func (a *businessAPI) missing(w http.ResponseWriter) bool {
	return a.s.absent(w, a.book == nil || a.meter == nil, "customers and invoices")
}

// admin asks for the role itself: reading invoices takes more than the viewer that other GETs do.
func (a *businessAPI) admin(h http.HandlerFunc) func(http.ResponseWriter, *http.Request) {
	return func(w http.ResponseWriter, r *http.Request) {
		if identity(r).Role < auth.Admin {
			a.s.writeJSON(w, http.StatusForbidden, map[string]string{"error": "customers and invoices are for admins"})
			return
		}
		if !a.missing(w) {
			h(w, r)
		}
	}
}

// PriceMetric is something that can have a price.
type PriceMetric struct {
	ID   string `json:"id"`
	Unit string `json:"unit"`
}

func (a *businessAPI) overview(w http.ResponseWriter, r *http.Request) {
	metrics := []PriceMetric{}
	for _, m := range billing.Metrics {
		metrics = append(metrics, PriceMetric{m, billing.Units[m]})
	}
	mo := billing.MonthOf(time.Now())
	out := map[string]any{"settings": a.book.Settings(), "customers": a.book.Customers(), "prices": a.book.PriceLists(), "metrics": metrics, "currencies": billing.Currencies(), "month": mo}
	rows, warning := a.rows(r.Context(), identity(r), mo)
	out["budgets"] = a.book.Spending(mo, rows)
	if warning != nil {
		out["warning"] = warning.Error()
	}
	if err := a.book.Check(); err != nil {
		out["damaged"] = err.Error()
	}
	a.s.writeJSON(w, http.StatusOK, out)
}

func (a *businessAPI) putSettings(w http.ResponseWriter, r *http.Request) {
	var b billing.Settings
	if !a.s.decode(w, r, &b) {
		return
	}
	a.answer(w)(a.book.SetSettings(b))
}

// answer writes what a change made, or why it did not.
func (a *businessAPI) answer(w http.ResponseWriter) func(any, error) {
	return func(v any, err error) {
		if err != nil {
			a.s.writeError(w, err)
			return
		}
		a.s.writeJSON(w, http.StatusOK, v)
	}
}

func (a *businessAPI) putCustomer(w http.ResponseWriter, r *http.Request) {
	var b billing.Customer
	if !a.s.decode(w, r, &b) {
		return
	}
	for _, p := range b.Projects {
		if a.s.projects == nil {
			break
		}
		if _, ok := a.s.projects.Get(p); !ok {
			a.s.writeError(w, &virt.InvalidError{Message: "There is no project " + p + "."})
			return
		}
	}
	a.answer(w)(a.book.PutCustomer(b))
}

func (a *businessAPI) deleteCustomer(w http.ResponseWriter, r *http.Request) {
	if err := a.book.DeleteCustomer(r.PathValue("id")); err != nil {
		a.s.writeError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (a *businessAPI) putLogo(w http.ResponseWriter, r *http.Request) {
	raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, billing.MaxLogo+1))
	if err != nil || len(raw) == 0 {
		a.s.writeError(w, &virt.InvalidError{Message: fmt.Sprintf("A logo is a PNG picture of at most %d KiB.", billing.MaxLogo>>10)})
		return
	}
	a.answer(w)(a.book.SetLogo(r.PathValue("id"), raw))
}

func (a *businessAPI) deleteLogo(w http.ResponseWriter, r *http.Request) {
	a.answer(w)(a.book.SetLogo(r.PathValue("id"), nil))
}

func (a *businessAPI) putPrices(w http.ResponseWriter, r *http.Request) {
	var b billing.PriceList
	if !a.s.decode(w, r, &b) {
		return
	}
	a.answer(w)(a.book.PutPriceList(b))
}

func (a *businessAPI) deletePrices(w http.ResponseWriter, r *http.Request) {
	if err := a.book.DeletePriceList(r.PathValue("id")); err != nil {
		a.s.writeError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (a *businessAPI) putBudget(w http.ResponseWriter, r *http.Request) {
	var b struct {
		Project    string        `json:"project"`
		Amount     billing.Minor `json:"amount"` // 0 removes it
		StopOrders bool          `json:"stopOrders"`
	}
	if !a.s.decode(w, r, &b) {
		return
	}
	if err := a.book.SetBudget(billing.Budget{Project: b.Project, Amount: b.Amount, StopOrders: b.StopOrders}); err != nil {
		a.s.writeError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (a *businessAPI) monthOf(w http.ResponseWriter, r *http.Request) (billing.Month, bool) {
	mo, err := billing.ParseMonth(cmp.Or(r.URL.Query().Get("month"), string(billing.MonthOf(time.Now()))))
	if err != nil {
		a.s.writeError(w, err)
	}
	return mo, err == nil
}

// rows of this host and, in a cluster, of the other members. The error names members that did
// not answer; the rows of the others are there.
func (a *businessAPI) rows(ctx context.Context, id auth.Identity, mo billing.Month) ([]billing.Row, error) {
	rows, err := a.meter.Rows(mo)
	if err != nil || a.s.cluster == nil || !a.s.cluster.Clustered() {
		return rows, err
	}
	members, _ := a.s.cluster.Members()
	var errs []error
	for _, n := range members {
		if n.ID == a.s.cluster.SelfID() {
			continue
		}
		var out struct {
			Rows []billing.Row `json:"rows"`
		}
		if err := a.s.callHost(ctx, id, n.ID, http.MethodGet, "/api/v1/business/usage?local=1&month="+string(mo), nil, &out); err != nil {
			errs = append(errs, fmt.Errorf("%s did not say what its machines used: %w", n.Name, err))
			continue
		}
		rows = append(rows, out.Rows...)
	}
	return rows, errors.Join(errs...)
}

// usage of a month: totals per machine, ?format=csv every hour. ?local=1 is what members ask
// each other: the hours of this host alone.
func (a *businessAPI) usage(w http.ResponseWriter, r *http.Request) {
	mo, ok := a.monthOf(w, r)
	if !ok {
		return
	}
	if r.URL.Query().Get("local") != "" {
		rows, err := a.meter.Rows(mo)
		a.answer(w)(map[string]any{"rows": rows}, err)
		return
	}
	rows, warning := a.rows(r.Context(), identity(r), mo)
	if r.URL.Query().Get("format") == "csv" {
		raw, err := billing.UsageCSV(mo, rows)
		if err == nil {
			err = warning
		}
		a.file(w, raw, err, "text/csv; charset=utf-8", "usage-"+string(mo)+".csv")
		return
	}
	out := map[string]any{"month": mo, "machines": billing.Totals(rows), "unwatched": billing.Unwatched(mo, rows)}
	if warning != nil {
		out["warning"] = warning.Error()
	}
	a.s.writeJSON(w, http.StatusOK, out)
}

func (a *businessAPI) file(w http.ResponseWriter, raw []byte, err error, kind, name string) {
	if err != nil {
		a.s.writeError(w, err)
		return
	}
	w.Header().Set("Content-Type", kind)
	if name != "" {
		w.Header().Set("Content-Disposition", `attachment; filename="`+name+`"`)
	}
	_, _ = w.Write(raw)
}

// DraftInvoice is what a customer would be charged now.
type DraftInvoice struct {
	billing.Invoice
	Error string `json:"error,omitempty"`
}

func (a *businessAPI) drafts(w http.ResponseWriter, r *http.Request) {
	mo, ok := a.monthOf(w, r)
	if !ok {
		return
	}
	rows, warning := a.rows(r.Context(), identity(r), mo)
	billed := map[string]string{}
	for _, i := range a.book.Invoices("") {
		if i.Kind == billing.KindInvoice && i.Period == mo && a.book.Open(i) != 0 {
			billed[i.CustomerID] = i.Number
		}
	}
	list := []DraftInvoice{}
	for _, c := range a.book.Customers() {
		d, err := a.book.Draft(c, mo, rows)
		d.CustomerID, d.Customer, d.Number = c.ID, c.Party, billed[c.ID]
		x := DraftInvoice{Invoice: d}
		if err != nil {
			x.Error = err.Error()
		}
		list = append(list, x)
	}
	out := map[string]any{"month": mo, "over": !time.Now().Before(mo.End()), "drafts": list, "unwatched": billing.Unwatched(mo, rows)}
	if warning != nil {
		out["warning"] = warning.Error()
	}
	a.s.writeJSON(w, http.StatusOK, out)
}

func (a *businessAPI) invoices(w http.ResponseWriter, r *http.Request) {
	list := a.book.Invoices(r.URL.Query().Get("customer"))
	slices.Reverse(list)
	for i := range list {
		list[i].Machines = nil // long, and on the invoice itself
	}
	a.s.writeJSON(w, http.StatusOK, map[string]any{"invoices": list})
}

// issue is refused while a member of the cluster does not answer: the invoice would be short.
func (a *businessAPI) issue(w http.ResponseWriter, r *http.Request) {
	var b struct {
		Customer string `json:"customer"`
		Month    string `json:"month"`
	}
	if !a.s.decode(w, r, &b) {
		return
	}
	mo, err := billing.ParseMonth(b.Month)
	if err != nil {
		a.s.writeError(w, err)
		return
	}
	c, ok := a.book.Customer(b.Customer)
	if !ok {
		a.s.writeError(w, &virt.InvalidError{Message: "Choose the customer from the list."})
		return
	}
	rows, err := a.rows(r.Context(), identity(r), mo)
	if err != nil {
		a.s.writeError(w, &virt.OperationError{Message: "The invoice would not be complete: " + err.Error()})
		return
	}
	i, err := a.book.Issue(c, mo, rows, billing.Unwatched(mo, rows), identity(r).Name, time.Now())
	if err != nil {
		a.s.writeError(w, err)
		return
	}
	noteDetail(r, i.Number+", "+i.Total.Format(i.Currency)+", "+c.Name)
	a.s.writeJSON(w, http.StatusCreated, i)
}

func (a *businessAPI) credit(w http.ResponseWriter, r *http.Request) {
	var b struct {
		Net    billing.Minor `json:"net"` // 0: all that is left
		Reason string        `json:"reason"`
	}
	if !a.s.decode(w, r, &b) {
		return
	}
	i, err := a.book.Credit(r.PathValue("number"), b.Net, b.Reason, identity(r).Name, time.Now())
	if err != nil {
		a.s.writeError(w, err)
		return
	}
	noteDetail(r, i.Number+", "+i.Total.Format(i.Currency))
	a.s.writeJSON(w, http.StatusCreated, i)
}

func (a *businessAPI) invoice(w http.ResponseWriter, r *http.Request) {
	i, ok := a.book.Invoice(r.PathValue("number"))
	if !ok {
		a.s.writeJSON(w, http.StatusNotFound, map[string]string{"error": "no such invoice"})
		return
	}
	a.writeInvoice(w, r, i)
}

// writeInvoice answers ?format=json (default), csv or html (?lang=en or tr).
func (a *businessAPI) writeInvoice(w http.ResponseWriter, r *http.Request, i billing.Invoice) {
	switch f := r.URL.Query().Get("format"); f {
	case "", "json":
		w.Header().Set("Content-Disposition", `inline; filename="`+i.Number+`.json"`)
		a.s.writeJSON(w, http.StatusOK, i)
	case "csv":
		raw, err := i.CSV()
		a.file(w, raw, err, "text/csv; charset=utf-8", i.Number+".csv")
	case "html":
		names := map[string]string{}
		if a.s.projects != nil {
			for _, p := range a.s.projects.List() {
				names[p.ID] = p.Name
			}
		}
		raw, err := i.HTML(r.URL.Query().Get("lang"), names)
		w.Header().Set("Content-Security-Policy", reportPolicy) // its own styles, no script
		a.file(w, raw, err, "text/html; charset=utf-8", "")
	default:
		a.s.writeError(w, &virt.InvalidError{Message: "The format is json, csv or html."})
	}
}

// ---- The customers' side ------------------------------------------------------------------

// mine is the customer of somebody's projects, and whether they may see the invoices: that
// takes the admin role in every one of the customer's projects, because an invoice has them all.
func (a *businessAPI) mine(id auth.Identity) (billing.Customer, bool, bool) {
	if a.book == nil || a.s.projects == nil || id.Scope != nil {
		return billing.Customer{}, false, false
	}
	groups := a.s.groupsOf(id.Name)
	for _, p := range a.s.projects.ProjectsFor(id.Name, groups) {
		c, ok := a.book.CustomerOf(p.ID)
		if !ok {
			continue
		}
		all := !slices.ContainsFunc(c.Projects, func(q string) bool {
			role, _ := a.s.projects.RoleFor(q, id.Name, groups)
			return role != "admin"
		})
		return c, true, all
	}
	return billing.Customer{}, false, false
}

// Portal is how a customer's pages look.
type Portal struct {
	Title  string           `json:"title,omitempty"`
	Accent *billing.Accents `json:"accent,omitempty"`
	// Logo is its checksum: the picture is at …/portal/logo.
	Logo string `json:"logo,omitempty"`
}

func portalOf(c billing.Customer) Portal {
	p := Portal{Title: cmp.Or(c.Brand.Title, c.Name), Logo: c.Brand.Logo}
	if c.Brand.Accent != "" {
		x := billing.ForThemes(c.Brand.Accent)
		p.Accent = &x
	}
	return p
}

func (a *businessAPI) myPortal(w http.ResponseWriter, r *http.Request) {
	c, ok, full := a.mine(identity(r))
	if !ok {
		a.s.writeJSON(w, http.StatusOK, map[string]any{"portal": nil})
		return
	}
	out := map[string]any{"portal": portalOf(c), "customer": c.Name}
	if full {
		list := a.book.Invoices(c.ID)
		slices.Reverse(list)
		for i := range list {
			list[i].Machines, list[i].IssuedBy = nil, ""
		}
		out["invoices"] = list
	}
	a.s.writeJSON(w, http.StatusOK, out)
}

func (a *businessAPI) myInvoice(w http.ResponseWriter, r *http.Request) {
	c, _, full := a.mine(identity(r))
	if full {
		if i, ok := a.book.Invoice(r.PathValue("number")); ok && i.CustomerID == c.ID {
			i.IssuedBy = ""
			a.writeInvoice(w, r, i)
			return
		}
	}
	a.s.writeJSON(w, http.StatusNotFound, map[string]string{"error": "no such invoice"})
}

func (a *businessAPI) myLogo(w http.ResponseWriter, r *http.Request) {
	c, _, _ := a.mine(identity(r))
	a.logo(w, c)
}

// at is the customer whose domain the browser asked for.
func (a *businessAPI) at(r *http.Request) (billing.Customer, bool) {
	if a.book == nil {
		return billing.Customer{}, false
	}
	host := r.Host
	if h, _, err := net.SplitHostPort(host); err == nil {
		host = h
	}
	return a.book.CustomerAt(host)
}

func (a *businessAPI) publicPortal(w http.ResponseWriter, r *http.Request) {
	c, ok := a.at(r)
	if !ok {
		a.s.writeJSON(w, http.StatusOK, map[string]any{"portal": nil})
		return
	}
	a.s.writeJSON(w, http.StatusOK, map[string]any{"portal": portalOf(c)})
}

func (a *businessAPI) publicLogo(w http.ResponseWriter, r *http.Request) {
	c, _ := a.at(r)
	a.logo(w, c)
}

func (a *businessAPI) logo(w http.ResponseWriter, c billing.Customer) {
	if c.Brand.Logo == "" {
		a.s.writeJSON(w, http.StatusNotFound, map[string]string{"error": "there is no logo"})
		return
	}
	raw, err := a.book.Logo(c)
	w.Header().Set("Cache-Control", "private, max-age=300")
	w.Header().Set("Content-Length", strconv.Itoa(len(raw)))
	a.file(w, raw, err, "image/png", "")
}

// ---- Metering -----------------------------------------------------------------------------

// statser has the traffic counters of the machines (*virt.Client).
type statser interface {
	DomainStats() ([]virt.DomainStats, error)
}

// samples are the machines of this host as they are now.
func (a *businessAPI) samples(ctx context.Context) ([]billing.Sample, error) {
	doms, err := a.s.backend.ListDomains()
	if err != nil {
		return nil, err
	}
	uuids := make([]string, len(doms))
	for i, d := range doms {
		uuids[i] = strings.ToLower(d.UUID)
	}
	disks := map[string]uint64{}
	if ds, ok := a.s.backend.(DiskSizer); ok && len(uuids) > 0 {
		if disks, err = ds.DiskBytes(uuids); err != nil {
			return nil, err // without it the disks would be free this minute
		}
	}
	sent, received, counted := map[string]uint64{}, map[string]uint64{}, map[string]bool{}
	if st, ok := a.s.backend.(statser); ok {
		if all, err := st.DomainStats(); err == nil {
			for _, x := range all {
				id := strings.ToLower(x.UUID)
				counted[id] = true
				for _, n := range x.Nets {
					sent[id] += n.TxBytes
					received[id] += n.RxBytes
				}
			}
		}
	}
	public := map[string]int{}
	if ad, ok := a.s.backend.(Addresser); ok {
		if all, err := ad.MachineAddresses(ctx); err == nil {
			for _, m := range all {
				for _, n := range m.NICs {
					for _, ip := range n.Addresses {
						if ip.Is4() && ip.IsGlobalUnicast() && !ip.IsPrivate() && !(ip.As4()[0] == 100 && ip.As4()[1]&0xc0 == 64) { // carriers' own network
							public[strings.ToLower(m.UUID)]++
						}
					}
				}
			}
		}
	}
	backups := a.backupMiB()
	out := make([]billing.Sample, 0, len(doms))
	for i, d := range doms {
		id := uuids[i]
		mem := d.MaxMemoryKiB
		if mem == 0 {
			mem = d.MemoryKiB
		}
		out = append(out, billing.Sample{Machine: id, Name: d.Name, Project: d.Project, Running: d.State == virt.StateRunning || d.State == virt.StateBlocked,
			VCPUs: d.VCPUs, MemoryMiB: int64(mem >> 10), DiskMiB: int64(disks[id] >> 20), Backup: backups[id], GPUs: d.GPUCount, Addresses: public[id], Sent: sent[id], Received: received[id], Traffic: counted[id]})
	}
	for id, mib := range backups { // of machines that are gone
		if k, ok := a.meter.Known(id); ok && !slices.Contains(uuids, id) {
			out = append(out, billing.Sample{Machine: id, Name: k.Name, Project: k.Project, Backup: mib})
		}
	}
	return out, nil
}

func (a *businessAPI) backupMiB() map[string]int64 {
	l, ok := a.s.backend.(interface {
		ListBackups(dir virt.BackupDir, uuid string) ([]virt.Backup, error)
	})
	if !ok || a.s.schedules == nil {
		return nil
	}
	if a.backups != nil && time.Since(a.backupsAt) < 10*time.Minute {
		return a.backups
	}
	all, err := l.ListBackups(virt.BackupDir(a.s.schedules.Settings().BackupDir), "")
	if err != nil {
		return a.backups
	}
	bytes := map[string]int64{}
	for _, b := range all {
		bytes[strings.ToLower(b.DomainUUID)] += int64(b.SizeBytes)
	}
	for id := range bytes {
		bytes[id] >>= 20
	}
	a.backups, a.backupsAt = bytes, time.Now()
	return bytes
}

// run meters every minute and tells the admins about budgets.
func (a *businessAPI) run(ctx context.Context) {
	if a.book == nil || a.meter == nil {
		return
	}
	t := time.NewTicker(time.Minute)
	defer t.Stop()
	for n := 0; ; n++ {
		if s, err := a.samples(ctx); err != nil {
			a.s.log.Debug("metering", "err", err) // this minute is not charged
		} else if err := a.meter.Tick(time.Now(), s); err != nil {
			a.s.log.Warn("metering", "err", err)
		}
		if n%10 == 1 {
			a.watchBudgets(ctx)
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

func (a *businessAPI) watchBudgets(ctx context.Context) {
	if len(a.book.Budgets()) == 0 {
		return
	}
	mo := billing.MonthOf(time.Now())
	rows, _ := a.rows(ctx, auth.Identity{Name: "system", Role: auth.Admin}, mo)
	passed, err := a.book.Warn(mo, a.book.Spending(mo, rows))
	if err != nil {
		a.s.log.Warn("budgets", "err", err)
		return
	}
	for _, p := range passed {
		msg := fmt.Sprintf("%d %% of the budget of project %s is used: %s of %s.", p.Percent, a.projectName(p.Project), p.Spent.Format(p.Currency), p.Amount.Format(p.Currency))
		if p.Stopped {
			msg += " New orders are refused until next month; machines keep running."
		}
		a.s.log.Info("budget", "project", p.Project, "percent", p.Percent)
		a.s.alerts.Notice("Budget of "+a.projectName(p.Project), msg)
	}
}

func (a *businessAPI) projectName(id string) string {
	if a.s.projects != nil {
		if p, ok := a.s.projects.Get(id); ok {
			return cmp.Or(p.Name, p.ID)
		}
	}
	return id
}

// mayOrder refuses a new machine for a project whose budget is used up, when its admin wanted
// that. What is there already is never touched.
func (a *businessAPI) mayOrder(w http.ResponseWriter, r *http.Request, projectID string) bool {
	if a == nil || a.book == nil || a.meter == nil {
		return true
	}
	if !slices.ContainsFunc(a.book.Budgets(), func(b billing.Budget) bool { return b.Project == projectID && b.StopOrders }) {
		return true
	}
	mo := billing.MonthOf(time.Now())
	rows, _ := a.rows(r.Context(), auth.Identity{Name: identity(r).Name, Role: auth.Admin}, mo)
	for _, s := range a.book.Spending(mo, rows) {
		if s.Project == projectID && s.Stopped {
			a.s.writeJSON(w, http.StatusConflict, map[string]string{"error": fmt.Sprintf("the budget of project %s for this month is used up (%s of %s); an admin can raise it", a.projectName(projectID), s.Spent.Format(s.Currency), s.Amount.Format(s.Currency))})
			return false
		}
	}
	return true
}
