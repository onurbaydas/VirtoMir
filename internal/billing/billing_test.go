package billing

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"image/png"
	"math/rand"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/onurbaydas/virtomir/internal/sharedstore"
)

func dec(s string) Dec {
	d, err := ParseDec(s)
	if err != nil {
		panic(err)
	}
	return d
}

func TestDecIsExact(t *testing.T) {
	for in, want := range map[string]string{"0.1": "0.1", "12": "12", "0.000001": "0.000001", "-3.50": "-3.5", "100.000000": "100", "0": "0"} {
		if got := dec(in).String(); got != want {
			t.Errorf("%s = %s, want %s", in, got, want)
		}
	}
	for _, bad := range []string{"", ".", "1.", ".5", "1e3", "1,5", "0.0000001", "NaN", "--1", "+1", "9999999999999"} {
		if _, err := ParseDec(bad); err == nil {
			t.Errorf("%q passed", bad)
		}
	}
	var d Dec
	if err := json.Unmarshal([]byte("0.07"), &d); err != nil || d != 70_000 { // a float would be 0.07000000000000001
		t.Errorf("number: %v %v", d, err)
	}
}

func TestRounding(t *testing.T) {
	for _, x := range []struct {
		price    string
		q, unit  int64
		currency string
		want     Minor
	}{
		{"0.005", 1, 1, "EUR", 1}, {"0.0049", 1, 1, "EUR", 0}, {"0.01", 1, 3, "EUR", 0}, {"0.01", 1, 2, "EUR", 1},
		{"1.5", 1, 1, "JPY", 2}, {"1", 1, 1, "KWD", 1000}, {"0.1", 3, 1, "EUR", 30}, {"0.012", 744 * 3600, 3600, "EUR", 893},
	} {
		if got, err := cost(dec(x.price), x.q, x.unit, x.currency); err != nil || got != x.want {
			t.Errorf("%+v = %d %v", x, got, err)
		}
	}
	if _, err := cost(dec("999999999999"), 1<<62, 1, "EUR"); err == nil {
		t.Error("an amount that does not fit was cut off")
	}
	if got, _ := percent(-250, dec("1")); got != -3 {
		t.Errorf("halves go away from zero: %d", got)
	}
}

func at(s string) time.Time {
	t, err := time.Parse("2006-01-02 15:04:05", s)
	if err != nil {
		panic(err)
	}
	return t
}

func TestMeterCountsWhatItSaw(t *testing.T) {
	dir := t.TempDir()
	m, err := OpenMeter(dir)
	if err != nil {
		t.Fatal(err)
	}
	on := Sample{Machine: "u1", Name: "web", Project: "shop", Running: true, VCPUs: 2, MemoryMiB: 1024, DiskMiB: 10240, GPUs: 1, Traffic: true, Sent: 1000, Received: 5}
	tick := func(when string, s Sample) {
		t.Helper()
		if err := m.Tick(at(when), []Sample{s}); err != nil {
			t.Fatal(err)
		}
	}
	tick("2026-11-30 23:59:00", on)
	on.Sent = 1500
	tick("2026-12-01 00:01:00", on) // over the end of the hour, the day and the month
	nov, _ := m.Rows("2026-11")
	december, _ := m.Rows("2026-12")
	if len(nov) != 1 || nov[0].CPU != 120 || nov[0].Memory != 61440 || nov[0].Seconds != 60 || nov[0].Out != 0 {
		t.Fatalf("november %+v", nov)
	}
	if len(december) != 1 || december[0].CPU != 120 || december[0].Out != 500 || december[0].GPU != 60 {
		t.Fatalf("december %+v", december)
	}

	// The daemon was off for an hour: not guessed. The machine started again: its counter too.
	if m, err = OpenMeter(dir); err != nil {
		t.Fatal(err)
	}
	on.Sent = 300
	tick("2026-12-01 01:10:00", on)
	on.Running = false
	tick("2026-12-01 01:11:00", on)
	december, _ = m.Rows("2026-12")
	if len(december) != 2 || december[1].Seconds != 60 || december[1].CPU != 0 || december[1].Disk != 614400 || december[1].Out != 300 {
		t.Fatalf("after the gap %+v", december)
	}
	// A clock that goes back charges nothing.
	tick("2026-12-01 01:05:00", on)
	if again, _ := m.Rows("2026-12"); again[1].Seconds != 60 {
		t.Fatalf("clock went back: %+v", again)
	}
	if k, ok := m.Known("u1"); !ok || k.Project != "shop" {
		t.Errorf("known %+v", k)
	}
}

func TestMeterSurvivesTornAndDoubledLines(t *testing.T) {
	dir := t.TempDir()
	m, _ := OpenMeter(dir)
	h := at("2026-12-01 00:00:00")
	r := Row{Hour: h, Project: "a", Machine: "u", Name: "n", Seconds: 10, Used: Used{CPU: 10}}
	if err := appendRows(m.file("2026-12"), []Row{r}); err != nil {
		t.Fatal(err)
	}
	f, _ := os.OpenFile(m.file("2026-12"), os.O_APPEND|os.O_WRONLY, 0)
	_, _ = f.WriteString(`{"hour":"2026-12-01T01:0`)
	_ = f.Close()
	r.CPU, r.Seconds = 3600, 3600
	if err := appendRows(m.file("2026-12"), []Row{r}); err != nil {
		t.Fatal(err)
	}
	rows, err := m.Rows("2026-12")
	if err != nil || len(rows) != 1 || rows[0].CPU != 3600 {
		t.Fatalf("%+v %v", rows, err)
	}
}

func month(mo Month, project, machine string, vcpus, memoryMiB, diskMiB int64) []Row {
	var out []Row
	for h := mo.Start(); h.Before(mo.End()); h = h.Add(time.Hour) {
		out = append(out, Row{Hour: h, Project: project, Machine: machine, Name: machine, Seconds: 3600, Used: Used{CPU: vcpus * 3600, Memory: memoryMiB * 3600, Disk: diskMiB * 3600}})
	}
	return out
}

func testBook(t *testing.T) (*Book, Customer, string) {
	t.Helper()
	dir := t.TempDir()
	b, err := OpenBook(dir)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := b.PutPriceList(PriceList{Name: "Standard", Currency: "EUR", Versions: []PriceVersion{
		{From: "2026-01-01", Prices: map[string]Dec{CPU: dec("0.01"), Memory: dec("0.004"), Disk: dec("0.08"), Fee: dec("5")}},
		{From: "2026-11-16", Prices: map[string]Dec{CPU: dec("0.02"), Memory: dec("0.004"), Disk: dec("0.08"), Fee: dec("5")}},
	}}); err != nil {
		t.Fatal(err)
	}
	if _, err := b.SetSettings(Settings{Seller: Party{Name: "Host & Co", Address: "Street 1\nTown"}, TaxName: "VAT", TaxRate: dec("19"), DueDays: 14}); err != nil {
		t.Fatal(err)
	}
	c, err := b.PutCustomer(Customer{Party: Party{Name: "=Shop <b>"}, Projects: []string{"shop"}, Discount: dec("10")})
	if err != nil {
		t.Fatal(err)
	}
	return b, c, dir
}

func TestInvoice(t *testing.T) {
	b, c, dir := testBook(t)
	rows := append(month("2026-11", "shop", "web", 2, 4096, 102400), month("2026-11", "other", "x", 99, 99, 99)...)
	now := at("2026-12-01 08:00:00")
	i, err := b.Issue(c, "2026-11", rows, 0, "onur", now)
	if err != nil {
		t.Fatal(err)
	}
	// Fee 5; CPU 2×360 h at 0.01 and 2×360 h at 0.02; memory 4×360 h twice at 0.004; disk 100 GiB for a whole month at 0.08, in two halves.
	if want := Minor(500 + 720 + 1440 + 576 + 576 + 400 + 400); i.Subtotal != want {
		t.Fatalf("subtotal %d, want %d: %+v", i.Subtotal, want, i.Lines)
	}
	if i.Discount != 461 || i.Net != 4151 || i.Tax != 789 || i.Total != 4940 || i.Number != "INV-2026-0001" || i.Due != "2026-12-15" {
		t.Fatalf("%+v", i)
	}
	if _, err := b.Issue(c, "2026-11", rows, 0, "onur", now); !errors.Is(err, sharedstore.ErrExists) {
		t.Errorf("the month was billed twice: %v", err)
	}
	if _, err := b.Issue(c, "2026-12", rows, 0, "onur", now); err == nil {
		t.Error("a month that is not over was billed")
	}

	// Part, then the rest: together they are the invoice exactly, tax included.
	c1, err := b.Credit(i.Number, 1000, "Downtime", "onur", now)
	if err != nil || c1.Net != -1000 || c1.Tax != -190 || c1.Number != "CN-2026-0001" {
		t.Fatalf("%+v %v", c1, err)
	}
	if _, err := b.Credit(i.Number, 4000, "Too much", "onur", now); err == nil {
		t.Error("more than the invoice was taken back")
	}
	c2, err := b.Credit(i.Number, 0, "Wrong customer", "onur", now)
	if err != nil || i.Total+c1.Total+c2.Total != 0 || i.Tax+c1.Tax+c2.Tax != 0 {
		t.Fatalf("%+v %v", c2, err)
	}
	if again, err := b.Issue(c, "2026-11", rows, 0, "onur", now.AddDate(1, 0, 0)); err != nil || again.Number != "INV-2027-0001" {
		t.Errorf("after it was taken back: %+v %v", again.Number, err)
	}

	// Prices on invoices do not change; later ones do.
	l := b.PriceLists()[0]
	l.Versions = append([]PriceVersion{}, l.Versions...)
	l.Versions[0] = PriceVersion{From: "2026-01-01", Prices: map[string]Dec{CPU: dec("0.5")}}
	if _, err := b.PutPriceList(l); err == nil {
		t.Error("a billed price was changed")
	}
	l = b.PriceLists()[0]
	l.Versions = append(l.Versions, PriceVersion{From: "2026-12-01", Prices: map[string]Dec{CPU: dec("0.5")}})
	if _, err := b.PutPriceList(l); err != nil {
		t.Error(err)
	}

	// The same after a restart.
	b2, err := OpenBook(dir)
	if err != nil || len(b2.Invoices("")) != 4 || b2.Check() != nil {
		t.Fatalf("read again: %v %v", err, b2.Check())
	}
	html, err := i.HTML("tr", map[string]string{"shop": "Shop <script>"})
	if err != nil || strings.Contains(string(html), "<script>") || strings.Contains(string(html), "<b>") || !strings.Contains(string(html), "49.40 EUR") {
		t.Errorf("html %v\n%s", err, html)
	}
	csv, _ := i.CSV()
	if !strings.Contains(string(csv), "'=Shop") || !strings.Contains(string(csv), "total,,,,,,49.40,EUR") {
		t.Errorf("csv\n%s", csv)
	}
}

func TestDocumentsCannotBeChangedUnnoticed(t *testing.T) {
	b, c, dir := testBook(t)
	now := at("2026-12-01 08:00:00")
	i, err := b.Issue(c, "2026-11", month("2026-11", "shop", "web", 1, 1024, 0), 0, "", now)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := b.Credit(i.Number, 100, "x", "", now); err != nil {
		t.Fatal(err)
	}
	last := filepath.Join(dir, "invoices", "CN-2026-0001.json")
	raw, _ := os.ReadFile(last)
	if err := os.Remove(last); err != nil {
		t.Fatal(err)
	}
	if b.Check() == nil {
		t.Error("a missing document was not noticed")
	}
	b2, _ := OpenBook(dir)
	if _, err := b2.Credit(i.Number, 100, "x", "", now); err == nil {
		t.Error("the number of a missing document was given again")
	}
	_ = os.WriteFile(last, bytes.Replace(raw, []byte(`"net": -100`), []byte(`"net": -101`), 1), 0o600)
	if b2, _ = OpenBook(dir); b2.Check() == nil {
		t.Error("a changed document was not noticed")
	}
}

func TestNumbersHaveNoGaps(t *testing.T) {
	b, c, _ := testBook(t)
	now := at("2027-06-01 08:00:00")
	rows := month("2026-02", "shop", "web", 1, 1024, 0)
	if _, err := b.Issue(c, "2026-02", rows, 0, "", now); err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	for range 20 {
		wg.Add(1)
		go func() { defer wg.Done(); _, _ = b.Credit("INV-2027-0001", 1, "x", "", now) }()
	}
	wg.Wait()
	for n, i := range b.Invoices("")[1:] {
		if want := fmt.Sprintf("CN-2027-%04d", n+1); i.Number != want {
			t.Errorf("%s, want %s", i.Number, want)
		}
	}
	if err := b.Check(); err != nil {
		t.Error(err)
	}
}

func TestDraftAddsUp(t *testing.T) {
	b, c, _ := testBook(t)
	r := rand.New(rand.NewSource(1))
	for range 200 {
		i, err := b.Draft(c, "2026-11", month("2026-11", "shop", "web", r.Int63n(64), r.Int63n(1<<20), r.Int63n(1<<24)))
		if err != nil {
			t.Fatal(err)
		}
		sum := Minor(0)
		for _, l := range i.Lines {
			sum += l.Amount
		}
		if sum != i.Subtotal || i.Subtotal-i.Discount != i.Net || i.Net+i.Tax != i.Total {
			t.Fatalf("%+v", i)
		}
	}
	if _, err := b.Draft(c, "2025-11", month("2025-11", "shop", "web", 1, 1, 1)); err == nil {
		t.Error("hours without a price were given away")
	}
}

func TestBudget(t *testing.T) {
	b, _, _ := testBook(t)
	if err := b.SetBudget(Budget{Project: "shop", Amount: 1000, StopOrders: true}); err != nil {
		t.Fatal(err)
	}
	warned := func(vcpuHours int64) (steps []int, stopped bool) {
		s := b.Spending("2026-12", []Row{{Hour: at("2026-12-01 00:00:00"), Project: "shop", Machine: "u", Used: Used{CPU: vcpuHours * 3600}}})
		w, err := b.Warn("2026-12", s)
		if err != nil {
			t.Fatal(err)
		}
		for _, x := range w {
			steps = append(steps, x.Warned)
		}
		return steps, s[0].Stopped
	}
	for _, x := range []struct {
		hours   int64
		want    string
		stopped bool
	}{{200, "[]", false}, {260, "[50]", false}, {270, "[]", false}, {499, "[80]", false}, {500, "[100]", true}, {900, "[]", true}} {
		if got, stopped := warned(x.hours); fmt.Sprint(got) != x.want || stopped != x.stopped {
			t.Errorf("%d h: %v %v", x.hours, got, stopped)
		}
	}
}

func TestMonthly(t *testing.T) {
	b, _, _ := testBook(t)
	got, err := b.PriceLists()[0].Monthly(Shape{VCPUs: 2, MemoryMiB: 4096, DiskGiB: 100}, at("2026-11-20 00:00:00"))
	if err != nil || got != 2880+1152+800 {
		t.Errorf("%d %v", got, err)
	}
}

func TestCustomers(t *testing.T) {
	b, c, _ := testBook(t)
	if _, err := b.PutCustomer(Customer{Party: Party{Name: "B"}, Projects: []string{"shop"}}); err == nil {
		t.Error("a project has two customers")
	}
	for _, bad := range []Brand{{Domain: "a b"}, {Domain: "localhost"}, {Accent: "red"}, {Accent: "#12"}, {Domain: "x.com/evil"}} {
		if _, err := b.PutCustomer(Customer{Party: Party{Name: "B"}, Brand: bad}); err == nil {
			t.Errorf("%+v passed", bad)
		}
	}
	c.Brand.Domain = "Cloud.Shop.example."
	if c, _ = b.PutCustomer(c); c.Brand.Domain != "cloud.shop.example" {
		t.Errorf("%+v", c.Brand)
	}
	if x, ok := b.CustomerAt("CLOUD.shop.example"); !ok || x.ID != c.ID {
		t.Error("the portal's domain was not found")
	}
	if _, ok := b.CustomerAt(""); ok {
		t.Error("no domain is somebody's")
	}
}

func TestAccentsCanBeRead(t *testing.T) {
	for v := 0; v < 1<<24; v += 40503 {
		c := fmt.Sprintf("#%06x", v)
		a := ForThemes(c)
		if a.Light == "" || a.Dark == "" || !fits(a.Light, surfaces[0]) || !fits(a.Dark, surfaces[1]) {
			t.Fatalf("%s: %+v", c, a)
		}
	}
	if a := ForThemes("#2343b8"); a.Light != "#2343b8" {
		t.Errorf("a colour that can be read was changed: %+v", a)
	}
}

func TestLogo(t *testing.T) {
	b, c, _ := testBook(t)
	var buf bytes.Buffer
	_ = png.Encode(&buf, image.NewRGBA(image.Rect(0, 0, 32, 32)))
	raw := append(buf.Bytes(), "<script>alert(1)</script>"...)
	c, err := b.SetLogo(c.ID, raw)
	if err != nil {
		t.Fatal(err)
	}
	got, err := b.Logo(c)
	if err != nil || bytes.Contains(got, []byte("script")) {
		t.Errorf("what was behind the picture is still there: %v", err)
	}
	for _, bad := range []string{"<svg xmlns='http://www.w3.org/2000/svg'/>", "GIF89a", ""} {
		if _, err := b.SetLogo(c.ID, []byte(bad)); err == nil {
			t.Errorf("%q passed", bad)
		}
	}
	var wide bytes.Buffer
	_ = png.Encode(&wide, image.NewGray(image.Rect(0, 0, 2000, 16)))
	if _, err := CleanLogo(wide.Bytes()); err == nil {
		t.Error("a huge picture passed")
	}
	if c, err = b.SetLogo(c.ID, nil); err != nil || c.Brand.Logo != "" {
		t.Errorf("%+v %v", c, err)
	}
}
