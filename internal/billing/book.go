package billing

import (
	"cmp"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/onurbaydas/virtomir/internal/atomicfile"
	"github.com/onurbaydas/virtomir/internal/sharedstore"
)

// Settings of all invoices.
type Settings struct {
	Seller Party `json:"seller"`
	// Series and CreditSeries begin the numbers: INV-2026-0001.
	Series       string `json:"series"`
	CreditSeries string `json:"creditSeries"`
	TaxName      string `json:"taxName"` // VAT, KDV …
	TaxRate      Dec    `json:"taxRate"` // percent
	DueDays      int    `json:"dueDays"`
	Footer       string `json:"footer,omitempty"` // bank account and the like
	// PriceList is what customers without one of their own pay.
	PriceList string `json:"priceList,omitempty"`
}

var seriesRE = regexp.MustCompile(`^[A-Z][A-Z0-9]{0,9}$`)

// Tidy checks the settings.
func (s Settings) Tidy() (Settings, error) {
	var err error
	if s.Seller, err = s.Seller.Tidy(); err != nil {
		return s, err
	}
	s.Series, s.CreditSeries = cmp.Or(s.Series, "INV"), cmp.Or(s.CreditSeries, "CN")
	if !seriesRE.MatchString(s.Series) || !seriesRE.MatchString(s.CreditSeries) || s.Series == s.CreditSeries {
		return s, invalidf("invoices and credit notes need two different series of 1 to 10 capital letters and digits")
	}
	if s.TaxRate < 0 || s.TaxRate > 100*1e6 {
		return s, invalidf("the tax is between 0 and 100 percent")
	}
	if s.DueDays < 0 || s.DueDays > 365 {
		return s, invalidf("an invoice is due within 0 to 365 days")
	}
	s.TaxName, s.Footer = strings.TrimSpace(s.TaxName), strings.TrimSpace(s.Footer)
	if err := text("name of the tax", s.TaxName, 0, 20); err != nil {
		return s, err
	}
	return s, text("footer", s.Footer, 0, 1000)
}

// Budget of a project for a month, in the currency of its customer's price list.
type Budget struct {
	Project string `json:"project"`
	Amount  Minor  `json:"amount"`
	// StopOrders refuses new machines once it is used up. What runs goes on.
	StopOrders bool `json:"stopOrders"`
	// Month and Warned: the highest share somebody was told about.
	Month  Month `json:"month,omitempty"`
	Warned int   `json:"warned,omitempty"`
}

// Kinds of documents.
const (
	KindInvoice = "invoice"
	KindCredit  = "credit"
)

// Invoice is issued once and never changed. A credit note is one with amounts below zero.
type Invoice struct {
	Number     string    `json:"number"`
	Kind       string    `json:"kind"`
	Issued     time.Time `json:"issued"`
	IssuedBy   string    `json:"issuedBy,omitempty"`
	Due        string    `json:"due,omitempty"`
	Period     Month     `json:"period"`
	CustomerID string    `json:"customerId"`
	Customer   Party     `json:"customer"`
	Seller     Party     `json:"seller"`
	PriceList  string    `json:"priceList,omitempty"`
	Currency   string    `json:"currency"`
	Digits     int       `json:"digits"`
	Lines      []Line    `json:"lines"`
	Machines   []Total   `json:"machines,omitempty"`
	Subtotal   Minor     `json:"subtotal"`
	// DiscountRate and TaxRate are percent.
	DiscountRate Dec    `json:"discountRate"`
	Discount     Minor  `json:"discount"`
	Net          Minor  `json:"net"`
	TaxName      string `json:"taxName,omitempty"`
	TaxRate      Dec    `json:"taxRate"`
	Tax          Minor  `json:"tax"`
	TaxNote      string `json:"taxNote,omitempty"`
	Total        Minor  `json:"total"`
	Footer       string `json:"footer,omitempty"`
	// Unwatched: hours of the month in which VirtoMir did not run; they are not charged.
	Unwatched int `json:"unwatched,omitempty"`
	// Corrects and Reason: of a credit note.
	Corrects string `json:"corrects,omitempty"`
	Reason   string `json:"reason,omitempty"`
	// Before is the checksum of the document issued before this one, Sum the one of this: a
	// document that was changed or taken away later shows.
	Before string `json:"before,omitempty"`
	Sum    string `json:"sum,omitempty"`
}

func (i Invoice) sum() string {
	i.Sum = ""
	raw, _ := json.Marshal(i)
	h := sha256.Sum256(raw)
	return hex.EncodeToString(h[:])
}

type bookData struct {
	Settings  Settings    `json:"settings"`
	Prices    []PriceList `json:"prices"`
	Customers []Customer  `json:"customers"`
	Budgets   []Budget    `json:"budgets"`
	// Issued is how many documents there are: fewer files than that means some are missing.
	Issued int `json:"issued"`
}

// Book is everything about customers' money but the metering: settings and customers in one
// file, every document in one of its own.
type Book struct {
	dir string
	mu  sync.Mutex
	d   bookData
	// inv are the documents in the order they were issued.
	inv []Invoice
}

// OpenBook reads the book in dir. Documents that cannot be read stop the issuing of new ones.
func OpenBook(dir string) (*Book, error) {
	b := &Book{dir: dir}
	if err := os.MkdirAll(filepath.Join(dir, "invoices"), 0o750); err != nil {
		return b, err
	}
	raw, err := os.ReadFile(b.file())
	switch {
	case errors.Is(err, fs.ErrNotExist):
	case err != nil:
		return b, err
	default:
		if err := json.Unmarshal(raw, &b.d); err != nil {
			b.d = bookData{}
			return b, atomicfile.Quarantine(b.file(), err)
		}
	}
	b.inv, err = readInvoices(filepath.Join(dir, "invoices"))
	return b, err
}

func (b *Book) file() string { return filepath.Join(b.dir, "book.json") }

func readInvoices(dir string) ([]Invoice, error) {
	names, err := filepath.Glob(filepath.Join(dir, "*.json"))
	if err != nil {
		return nil, err
	}
	out := []Invoice{}
	for _, n := range names {
		raw, err := os.ReadFile(n)
		if err != nil {
			return nil, err
		}
		var i Invoice
		if err := json.Unmarshal(raw, &i); err != nil || i.Number+".json" != filepath.Base(n) {
			return nil, fmt.Errorf("the invoice %s cannot be read; put it back from a backup before new ones are issued", n)
		}
		out = append(out, i)
	}
	return ordered(out), nil
}

// ordered follows the chain of checksums; documents outside of it come last.
func ordered(in []Invoice) []Invoice {
	next := map[string][]Invoice{}
	for _, i := range in {
		next[i.Before] = append(next[i.Before], i)
	}
	out, used := make([]Invoice, 0, len(in)), map[string]bool{}
	for at := ""; ; {
		n := next[at]
		if len(n) == 0 || used[n[0].Number] {
			break
		}
		out, used[n[0].Number], at = append(out, n[0]), true, n[0].Sum
	}
	for _, i := range in {
		if !used[i.Number] {
			out = append(out, i)
		}
	}
	return out
}

func (b *Book) change(f func(d *bookData) error) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.changeLocked(f)
}

func (b *Book) changeLocked(f func(d *bookData) error) error {
	next := b.d
	next.Prices, next.Customers, next.Budgets = slices.Clone(b.d.Prices), slices.Clone(b.d.Customers), slices.Clone(b.d.Budgets)
	if err := f(&next); err != nil {
		return err
	}
	raw, err := json.MarshalIndent(next, "", "  ")
	if err != nil {
		return err
	}
	if err := atomicfile.Write(b.file(), raw, 0o600); err != nil {
		return err
	}
	b.d = next
	return nil
}

// Settings as they are.
func (b *Book) Settings() Settings { b.mu.Lock(); defer b.mu.Unlock(); return b.d.Settings }

// SetSettings changes them for the next invoices.
func (b *Book) SetSettings(s Settings) (Settings, error) {
	s, err := s.Tidy()
	if err != nil {
		return s, err
	}
	err = b.change(func(d *bookData) error {
		if s.PriceList == "" {
			s.PriceList = d.Settings.PriceList
		}
		if s.PriceList != "" && find(d.Prices, s.PriceList) < 0 {
			return invalidf("choose the price list from the list")
		}
		d.Settings = s
		return nil
	})
	return s, err
}

func (l PriceList) id() string { return l.ID }
func (c Customer) id() string  { return c.ID }
func (g Budget) id() string    { return g.Project }

func find[T interface{ id() string }](xs []T, id string) int {
	return slices.IndexFunc(xs, func(x T) bool { return x.id() == id })
}

func gone(what, id string) error {
	return fmt.Errorf("%w: no %s %s", sharedstore.ErrNotFound, what, id)
}

// PriceLists by name.
func (b *Book) PriceLists() []PriceList {
	b.mu.Lock()
	defer b.mu.Unlock()
	return append([]PriceList{}, b.d.Prices...)
}

// PutPriceList adds one (without an ID) or changes it. Prices an invoice was made with stay as
// they are: a change of price is a new version.
func (b *Book) PutPriceList(l PriceList) (PriceList, error) {
	l, err := l.Tidy()
	if err != nil {
		return l, err
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	err = b.changeLocked(func(d *bookData) error {
		if slices.ContainsFunc(d.Prices, func(o PriceList) bool { return o.ID != l.ID && strings.EqualFold(o.Name, l.Name) }) {
			return fmt.Errorf("%w: another price list has this name", sharedstore.ErrExists)
		}
		if l.ID == "" {
			l.ID = newID()
			d.Prices = append(d.Prices, l)
			if d.Settings.PriceList == "" {
				d.Settings.PriceList = l.ID
			}
		} else {
			i := find(d.Prices, l.ID)
			if i < 0 {
				return gone("price list", l.ID)
			}
			if err := b.billedWith(d.Prices[i], l); err != nil {
				return err
			}
			d.Prices[i] = l
		}
		slices.SortFunc(d.Prices, func(x, y PriceList) int { return strings.Compare(x.Name, y.Name) })
		return nil
	})
	return l, err
}

// billedWith refuses changes to what already stands on invoices.
func (b *Book) billedWith(old, l PriceList) error {
	last := Month("")
	for _, i := range b.inv {
		if i.PriceList == old.ID {
			last = max(last, i.Period)
		}
	}
	if last == "" {
		return nil
	}
	if l.Currency != old.Currency {
		return invalidf("there are invoices in %s with these prices; make a new price list for %s", old.Currency, l.Currency)
	}
	end := last.End().Format(day)
	billed := func(l PriceList) string {
		vs := slices.Clone(l.Versions)
		vs = slices.DeleteFunc(vs, func(v PriceVersion) bool { return v.From >= end })
		for i := range vs { // no price and 0 are the same
			p := map[string]Dec{}
			for k, x := range vs[i].Prices {
				if x != 0 {
					p[k] = x
				}
			}
			vs[i].Prices = p
		}
		raw, _ := json.Marshal(vs)
		return string(raw)
	}
	if billed(old) != billed(l) {
		return invalidf("prices up to %s are on invoices and stay as they are; add a set of prices that begins later", last)
	}
	return nil
}

// DeletePriceList removes one nobody uses.
func (b *Book) DeletePriceList(id string) error {
	return b.change(func(d *bookData) error {
		i := find(d.Prices, id)
		if i < 0 {
			return gone("price list", id)
		}
		if d.Settings.PriceList == id || slices.ContainsFunc(d.Customers, func(c Customer) bool { return c.PriceList == id }) {
			return fmt.Errorf("%w: customers use this price list; give them another one first", sharedstore.ErrExists)
		}
		d.Prices = slices.Delete(d.Prices, i, i+1)
		return nil
	})
}

// Customers by name.
func (b *Book) Customers() []Customer {
	b.mu.Lock()
	defer b.mu.Unlock()
	return append([]Customer{}, b.d.Customers...)
}

// Customer by ID.
func (b *Book) Customer(id string) (Customer, bool) {
	return b.pick(func(c Customer) bool { return c.ID == id })
}

// CustomerOf a project.
func (b *Book) CustomerOf(project string) (Customer, bool) {
	return b.pick(func(c Customer) bool { return project != "" && slices.Contains(c.Projects, project) })
}

// CustomerAt finds the customer whose portal a domain is.
func (b *Book) CustomerAt(domain string) (Customer, bool) {
	domain = strings.Trim(strings.ToLower(domain), ".")
	return b.pick(func(c Customer) bool { return domain != "" && c.Brand.Domain == domain })
}

func (b *Book) pick(is func(Customer) bool) (Customer, bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if i := slices.IndexFunc(b.d.Customers, is); i >= 0 {
		return b.d.Customers[i], true
	}
	return Customer{}, false
}

// PutCustomer adds one (without an ID) or changes it.
func (b *Book) PutCustomer(c Customer) (Customer, error) {
	c, err := c.Tidy()
	if err != nil {
		return c, err
	}
	err = b.change(func(d *bookData) error {
		if c.PriceList != "" && find(d.Prices, c.PriceList) < 0 {
			return invalidf("choose the price list from the list")
		}
		for _, o := range d.Customers {
			if o.ID == c.ID {
				continue
			}
			if strings.EqualFold(o.Name, c.Name) {
				return fmt.Errorf("%w: another customer has this name", sharedstore.ErrExists)
			}
			if c.Brand.Domain != "" && o.Brand.Domain == c.Brand.Domain {
				return fmt.Errorf("%w: %s is the domain of %s", sharedstore.ErrExists, c.Brand.Domain, o.Name)
			}
			for _, p := range c.Projects {
				if slices.Contains(o.Projects, p) {
					return fmt.Errorf("%w: the project %s belongs to %s", sharedstore.ErrExists, p, o.Name)
				}
			}
		}
		if c.ID == "" {
			c.ID, c.Brand.Logo = newID(), ""
			d.Customers = append(d.Customers, c)
		} else {
			i := find(d.Customers, c.ID)
			if i < 0 {
				return gone("customer", c.ID)
			}
			c.Brand.Logo = d.Customers[i].Brand.Logo
			d.Customers[i] = c
		}
		slices.SortFunc(d.Customers, func(x, y Customer) int { return strings.Compare(x.Name, y.Name) })
		return nil
	})
	return c, err
}

// DeleteCustomer removes one. Their projects, machines and invoices stay.
func (b *Book) DeleteCustomer(id string) error {
	err := b.change(func(d *bookData) error {
		i := find(d.Customers, id)
		if i < 0 {
			return gone("customer", id)
		}
		d.Customers = slices.Delete(d.Customers, i, i+1)
		return nil
	})
	if err == nil {
		_ = os.Remove(b.logo(id))
	}
	return err
}

func (b *Book) logo(id string) string { return filepath.Join(b.dir, "logo-"+id+".png") }

// SetLogo keeps a customer's logo; nil removes it.
func (b *Book) SetLogo(id string, raw []byte) (Customer, error) {
	sum := ""
	if raw != nil {
		var err error
		if raw, err = CleanLogo(raw); err != nil {
			return Customer{}, err
		}
		h := sha256.Sum256(raw)
		sum = hex.EncodeToString(h[:8])
	}
	var c Customer
	err := b.change(func(d *bookData) error {
		i := find(d.Customers, id)
		if i < 0 {
			return gone("customer", id)
		}
		if raw != nil {
			if err := atomicfile.Write(b.logo(d.Customers[i].ID), raw, 0o600); err != nil {
				return err
			}
		}
		d.Customers[i].Brand.Logo = sum
		c = d.Customers[i]
		return nil
	})
	if err == nil && raw == nil {
		_ = os.Remove(b.logo(c.ID))
	}
	return c, err
}

// Logo of a customer.
func (b *Book) Logo(c Customer) ([]byte, error) {
	if c.Brand.Logo == "" {
		return nil, gone("logo of", c.Name)
	}
	return os.ReadFile(b.logo(c.ID))
}

// PricesFor a project: its customer's price list, or the usual one.
func (b *Book) PricesFor(project string) (PriceList, bool) {
	c, _ := b.CustomerOf(project)
	return b.pricesOf(c)
}

func (b *Book) pricesOf(c Customer) (PriceList, bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if i := find(b.d.Prices, cmp.Or(c.PriceList, b.d.Settings.PriceList)); i >= 0 {
		return b.d.Prices[i], true
	}
	return PriceList{}, false
}

// ---- Budgets ------------------------------------------------------------------------------

// Budgets by project.
func (b *Book) Budgets() []Budget {
	b.mu.Lock()
	defer b.mu.Unlock()
	return append([]Budget{}, b.d.Budgets...)
}

// SetBudget of a project; an amount of 0 removes it.
func (b *Book) SetBudget(g Budget) error {
	if g.Project == "" || g.Amount < 0 {
		return invalidf("a budget is for a project and not negative")
	}
	return b.change(func(d *bookData) error {
		d.Budgets = slices.DeleteFunc(d.Budgets, func(o Budget) bool { return o.Project == g.Project })
		if g.Amount > 0 {
			g.Month, g.Warned = "", 0
			d.Budgets = append(d.Budgets, g)
			slices.SortFunc(d.Budgets, func(x, y Budget) int { return strings.Compare(x.Project, y.Project) })
		}
		return nil
	})
}

// Spent is a project's month so far next to its budget.
type Spent struct {
	Budget
	Currency string `json:"currency"`
	Digits   int    `json:"digits"`
	Spent    Minor  `json:"spent"`
	Percent  int64  `json:"percent"`
	Stopped  bool   `json:"stopped"` // new orders are refused
	Error    string `json:"error,omitempty"`
}

// Spending of the projects that have a budget, before discount and tax.
func (b *Book) Spending(mo Month, rows []Row) []Spent {
	out := []Spent{}
	for _, g := range b.Budgets() {
		x := Spent{Budget: g}
		l, ok := b.PricesFor(g.Project)
		if !ok {
			x.Error = "there is no price list"
			out = append(out, x)
			continue
		}
		x.Currency, x.Digits = l.Currency, currencies[l.Currency]
		_, total, err := l.Charge(mo, slices.DeleteFunc(slices.Clone(rows), func(r Row) bool { return r.Project != g.Project }), false)
		if err != nil {
			x.Error = err.Error()
			out = append(out, x)
			continue
		}
		x.Spent = total
		if total/100 >= g.Amount { // a thousandfold and more: do not overflow
			x.Percent = int64(total / g.Amount * 100)
		} else {
			x.Percent = int64(total * 100 / g.Amount)
		}
		x.Stopped = g.StopOrders && total >= g.Amount
		out = append(out, x)
	}
	return out
}

// steps of a budget that somebody is told about, in percent.
var steps = []int{50, 80, 100}

// Warn returns the budgets that passed a step since the last call, each step once a month.
func (b *Book) Warn(mo Month, spent []Spent) ([]Spent, error) {
	out := []Spent{}
	for _, s := range spent {
		now := 0
		for _, p := range steps {
			if s.Percent >= int64(p) {
				now = p
			}
		}
		if s.Month != mo && now > 0 || s.Month == mo && now > s.Warned {
			s.Month, s.Warned = mo, now
			out = append(out, s)
		}
	}
	if len(out) == 0 {
		return out, nil
	}
	return out, b.change(func(d *bookData) error {
		for _, s := range out {
			if i := find(d.Budgets, s.Project); i >= 0 {
				d.Budgets[i].Month, d.Budgets[i].Warned = mo, s.Warned
			}
		}
		return nil
	})
}

// ---- Invoices -----------------------------------------------------------------------------

// Invoices in the order they were issued; "" is every customer's.
func (b *Book) Invoices(customer string) []Invoice {
	b.mu.Lock()
	defer b.mu.Unlock()
	out := []Invoice{}
	for _, i := range b.inv {
		if customer == "" || i.CustomerID == customer {
			out = append(out, i)
		}
	}
	return out
}

// Invoice by number.
func (b *Book) Invoice(number string) (Invoice, bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if i := slices.IndexFunc(b.inv, func(i Invoice) bool { return i.Number == number }); i >= 0 {
		return b.inv[i], true
	}
	return Invoice{}, false
}

// Draft is what a customer's invoice for a month would be; rows are of all projects.
func (b *Book) Draft(c Customer, mo Month, rows []Row) (Invoice, error) {
	st := b.Settings()
	l, ok := b.pricesOf(c)
	if !ok {
		return Invoice{}, invalidf("make a price list first")
	}
	rows = slices.DeleteFunc(slices.Clone(rows), func(r Row) bool { return !slices.Contains(c.Projects, r.Project) })
	i := Invoice{Kind: KindInvoice, Period: mo, CustomerID: c.ID, Customer: c.Party, Seller: st.Seller, PriceList: l.ID, Currency: l.Currency, Digits: currencies[l.Currency],
		DiscountRate: c.Discount, TaxName: st.TaxName, TaxRate: st.TaxRate, Footer: st.Footer, Machines: Totals(rows)}
	if c.TaxFree {
		i.TaxRate, i.TaxNote = 0, c.TaxNote
	}
	var err error
	if i.Lines, i.Subtotal, err = l.Charge(mo, rows, true); err != nil {
		return i, err
	}
	if i.Discount, err = percent(i.Subtotal, c.Discount); err != nil {
		return i, err
	}
	i.Net = i.Subtotal - i.Discount
	if i.Tax, err = percent(i.Net, i.TaxRate); err != nil {
		return i, err
	}
	i.Total, err = add(i.Net, i.Tax)
	return i, err
}

// Issue makes the invoice of a month that is over. A month is billed once, unless its invoice
// was taken back in full.
func (b *Book) Issue(c Customer, mo Month, rows []Row, unwatched int, by string, now time.Time) (Invoice, error) {
	if now.Before(mo.End()) {
		return Invoice{}, invalidf("%s is not over yet", mo)
	}
	i, err := b.Draft(c, mo, rows)
	if err != nil {
		return i, err
	}
	if i.Seller.Name == "" {
		return i, invalidf("say first who sends the invoices")
	}
	if len(i.Lines) == 0 {
		return i, invalidf("there is nothing to charge %s for in %s", c.Name, mo)
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	for _, o := range b.inv {
		if o.Kind == KindInvoice && o.CustomerID == c.ID && o.Period == mo && b.openLocked(o) != 0 {
			return i, fmt.Errorf("%w: %s has the invoice %s for %s; correct it with a credit note", sharedstore.ErrExists, c.Name, o.Number, mo)
		}
	}
	i.Unwatched, i.IssuedBy, i.Issued = unwatched, by, now.UTC().Truncate(time.Second)
	i.Due = i.Issued.AddDate(0, 0, b.d.Settings.DueDays).Format(day)
	return b.issueLocked(i, b.d.Settings.Series)
}

// openLocked is what of an invoice's net amount was not taken back.
func (b *Book) openLocked(i Invoice) Minor {
	left := i.Net
	for _, o := range b.inv {
		if o.Corrects == i.Number {
			left += o.Net
		}
	}
	return left
}

// Open is what of an invoice's net amount can still be taken back.
func (b *Book) Open(i Invoice) Minor { b.mu.Lock(); defer b.mu.Unlock(); return b.openLocked(i) }

// Credit takes back net of an invoice, or with 0 all that is left of it.
func (b *Book) Credit(number string, net Minor, reason, by string, now time.Time) (Invoice, error) {
	reason = strings.TrimSpace(reason)
	if err := text("reason", reason, 1, 300); err != nil {
		return Invoice{}, err
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	k := slices.IndexFunc(b.inv, func(i Invoice) bool { return i.Number == number && i.Kind == KindInvoice })
	if k < 0 {
		return Invoice{}, gone("invoice", number)
	}
	of := b.inv[k]
	left, tax := b.openLocked(of), of.Tax
	for _, o := range b.inv {
		if o.Corrects == number {
			tax += o.Tax
		}
	}
	if left <= 0 {
		return Invoice{}, invalidf("nothing is left of %s to take back", number)
	}
	if net == 0 {
		net = left
	}
	if net < 0 || net > left {
		return Invoice{}, invalidf("at most %s of %s can be taken back", left.Format(of.Currency), number)
	}
	if net < left { // the last part takes what is left of the tax, so nothing is lost to rounding
		part, err := percent(net, of.TaxRate)
		if err != nil {
			return Invoice{}, err
		}
		tax = min(tax, part)
	}
	i := Invoice{Kind: KindCredit, Issued: now.UTC().Truncate(time.Second), IssuedBy: by, Period: of.Period, CustomerID: of.CustomerID, Customer: of.Customer, Seller: of.Seller, PriceList: of.PriceList,
		Currency: of.Currency, Digits: of.Digits, Lines: []Line{}, Subtotal: -net, Net: -net, TaxName: of.TaxName, TaxRate: of.TaxRate, Tax: -tax, TaxNote: of.TaxNote, Total: -(net + tax), Footer: of.Footer, Corrects: number, Reason: reason}
	return b.issueLocked(i, b.d.Settings.CreditSeries)
}

// issueLocked gives the document its number and writes it. The number is the last one of the
// series and year plus one, and it exists only together with its file: no gaps, none twice.
func (b *Book) issueLocked(i Invoice, series string) (Invoice, error) {
	if err := check(b.inv, b.d.Issued); err != nil {
		return i, fmt.Errorf("nothing is issued until this is cleared up: %w", err)
	}
	if n := len(b.inv); n > 0 {
		i.Before = b.inv[n-1].Sum
		if i.Issued.Before(b.inv[n-1].Issued) {
			return i, invalidf("the clock of this host is behind the last invoice (%s); set it right first", b.inv[n-1].Issued.Format(time.RFC3339))
		}
	}
	prefix, n := fmt.Sprintf("%s-%04d-", series, i.Issued.Year()), 0
	for _, o := range b.inv {
		if rest, ok := strings.CutPrefix(o.Number, prefix); ok {
			var x int
			if _, err := fmt.Sscanf(rest, "%d", &x); err == nil {
				n = max(n, x)
			}
		}
	}
	i.Number = fmt.Sprintf("%s%04d", prefix, n+1)
	i.Sum = i.sum()
	path := filepath.Join(b.dir, "invoices", i.Number+".json")
	if _, err := os.Lstat(path); !errors.Is(err, fs.ErrNotExist) {
		return i, fmt.Errorf("the file %s is there already; start VirtoMir again", path)
	}
	raw, err := json.MarshalIndent(i, "", "  ")
	if err != nil {
		return i, err
	}
	if err := atomicfile.Write(path, raw, 0o400); err != nil {
		return i, err
	}
	b.inv = append(b.inv, i)
	// The document is out. Should this fail, the count is one behind until the next one.
	_ = b.changeLocked(func(d *bookData) error { d.Issued = len(b.inv); return nil })
	return i, nil
}

// Check reads every document again and says what was changed or taken away since it was issued.
func (b *Book) Check() error {
	b.mu.Lock()
	defer b.mu.Unlock()
	now, err := readInvoices(filepath.Join(b.dir, "invoices"))
	if err != nil {
		return err
	}
	return check(now, max(b.d.Issued, len(b.inv)))
}

func check(inv []Invoice, issued int) error {
	before := ""
	last := map[string]int{}
	for _, i := range inv {
		if i.sum() != i.Sum {
			return fmt.Errorf("%s was changed after it was issued", i.Number)
		}
		if i.Before != before {
			return fmt.Errorf("a document before %s is missing", i.Number)
		}
		before = i.Sum
		cut := strings.LastIndexByte(i.Number, '-')
		var n int
		if _, err := fmt.Sscanf(i.Number[cut+1:], "%d", &n); err != nil || n != last[i.Number[:cut]]+1 {
			return fmt.Errorf("the number %s does not follow the one before", i.Number)
		}
		last[i.Number[:cut]] = n
	}
	if len(inv) < issued {
		return fmt.Errorf("%d of %d documents are missing", issued-len(inv), issued)
	}
	return nil
}
