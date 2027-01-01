package billing

import (
	"bytes"
	"encoding/csv"
	"html/template"
	"strings"
)

// Languages an invoice can be printed in; the numbers are the same in all of them.
var labels = map[string]map[string]string{
	"en": {"invoice": "Invoice", "credit": "Credit note", "number": "Number", "issued": "Date", "due": "Due", "period": "Period", "to": "To", "taxId": "Tax number", "what": "Item", "project": "Project",
		"quantity": "Quantity", "unit": "Unit", "price": "Price", "amount": "Amount", "subtotal": "Subtotal", "discount": "Discount", "net": "Net", "tax": "Tax", "total": "Total", "corrects": "Corrects", "reason": "Reason",
		"machines": "What the machines used", "machine": "Machine", "from": "from",
		"unwatched": "Hours of this month that were not measured and are not charged", "utc": "Months, days and hours are UTC.",
		CPU: "Processor", Memory: "Memory", Disk: "Disk space", Backups: "Backup space", Out: "Traffic sent", In: "Traffic received", GPU: "GPU", Address: "Public addresses", Fee: "Monthly fee",
		"vCPU hour": "vCPU hour", "GiB hour": "GiB hour", "GiB month": "GiB month", "GiB": "GiB", "GPU hour": "GPU hour", "address month": "address month", "month": "month"},
	"tr": {"invoice": "Fatura dökümü", "credit": "Düzeltme dökümü", "number": "Numara", "issued": "Tarih", "due": "Son ödeme", "period": "Dönem", "to": "Alıcı", "taxId": "Vergi no", "what": "Kalem", "project": "Proje",
		"quantity": "Miktar", "unit": "Birim", "price": "Fiyat", "amount": "Tutar", "subtotal": "Ara toplam", "discount": "İndirim", "net": "Net", "tax": "Vergi", "total": "Toplam", "corrects": "Düzelttiği belge", "reason": "Sebep",
		"machines": "Makinelerin kullandıkları", "machine": "Makine", "from": "başlangıç",
		"unwatched": "Bu ayın ölçülmeyen ve ücretlendirilmeyen saatleri", "utc": "Aylar, günler ve saatler UTC'dir.",
		CPU: "İşlemci", Memory: "Bellek", Disk: "Disk alanı", Backups: "Yedek alanı", Out: "Giden trafik", In: "Gelen trafik", GPU: "GPU", Address: "Genel adresler", Fee: "Aylık ücret",
		"vCPU hour": "vCPU saat", "GiB hour": "GiB saat", "GiB month": "GiB ay", "GiB": "GiB", "GPU hour": "GPU saat", "address month": "adres ay", "month": "ay"},
}

var page = template.Must(template.New("").Parse(`<!DOCTYPE html>
<html lang="{{.Lang}}"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width"><title>{{.I.Number}}</title>
<style>
body{font:14px/1.45 system-ui,sans-serif;color:#1b1a18;background:#fff;max-width:820px;margin:32px auto;padding:0 20px}
h1{font-size:24px;margin:0 0 20px}h2{font-size:15px;margin:28px 0 6px}
.top{display:flex;justify-content:space-between;gap:32px;margin-bottom:24px}.top p{margin:0;white-space:pre-line}
dl{display:grid;grid-template-columns:max-content auto;gap:2px 14px;margin:0}dt{color:#555}dd{margin:0}
table{width:100%;border-collapse:collapse;margin:8px 0}th,td{padding:6px 8px;border-bottom:1px solid #ccc;text-align:left;vertical-align:top}
.n{text-align:right;font-variant-numeric:tabular-nums;white-space:nowrap}tfoot td{border:0}.sum td{font-weight:700;border-top:2px solid #1b1a18}
.small{font-size:12px;color:#555;white-space:pre-line}thead{display:table-header-group}tr{break-inside:avoid}
@media print{body{margin:0;max-width:none}}
</style></head><body>
<h1>{{index .L .I.Kind}} {{.I.Number}}</h1>
<div class="top"><div><strong>{{.I.Seller.Name}}</strong><p>{{.I.Seller.Address}}</p>{{with .I.Seller.TaxID}}<p>{{$.L.taxId}}: {{.}}</p>{{end}}{{with .I.Seller.Email}}<p>{{.}}</p>{{end}}</div>
<div><span class="small">{{.L.to}}</span><br><strong>{{.I.Customer.Name}}</strong><p>{{.I.Customer.Address}}</p>{{with .I.Customer.TaxID}}<p>{{$.L.taxId}}: {{.}}</p>{{end}}</div>
<dl><dt>{{.L.issued}}</dt><dd>{{.I.Issued.Format "2006-01-02"}}</dd>{{with .I.Due}}<dt>{{$.L.due}}</dt><dd>{{.}}</dd>{{end}}<dt>{{.L.period}}</dt><dd>{{.I.Period}}</dd>
{{with .I.Corrects}}<dt>{{$.L.corrects}}</dt><dd>{{.}}</dd>{{end}}{{with .I.Reason}}<dt>{{$.L.reason}}</dt><dd>{{.}}</dd>{{end}}</dl></div>
<table>{{if .Lines}}<thead><tr><th>{{.L.what}}</th><th>{{.L.project}}</th><th class="n">{{.L.quantity}}</th><th>{{.L.unit}}</th><th class="n">{{.L.price}}</th><th class="n">{{.L.amount}}</th></tr></thead>
<tbody>{{range .Lines}}<tr><td>{{.What}}</td><td>{{.Project}}</td><td class="n">{{.Quantity}}</td><td>{{.Unit}}</td><td class="n">{{.Price}}</td><td class="n">{{.Amount}}</td></tr>
{{end}}</tbody>{{end}}<tfoot>
{{range .Sums}}<tr{{if .Last}} class="sum"{{end}}><td colspan="5" class="n">{{.What}}</td><td class="n">{{.Amount}}</td></tr>
{{end}}</tfoot></table>
{{with .I.TaxNote}}<p>{{.}}</p>{{end}}
{{if .Machines}}<h2>{{.L.machines}}</h2><table><thead><tr><th>{{.L.machine}}</th><th>{{.L.project}}</th>{{range .Heads}}<th class="n">{{.}}</th>{{end}}</tr></thead>
<tbody>{{range .Machines}}<tr>{{range $i, $c := .}}<td{{if gt $i 1}} class="n"{{end}}>{{$c}}</td>{{end}}</tr>
{{end}}</tbody></table>{{end}}
<p class="small">{{if .I.Unwatched}}{{.L.unwatched}}: {{.I.Unwatched}}. {{end}}{{.L.utc}}
{{.I.Footer}}</p>
</body></html>
`))

type row struct {
	What, Project, Quantity, Unit, Price, Amount string
	Last                                         bool
}

func (i Invoice) label(l map[string]string, x Line) string {
	s := l[x.Metric]
	if x.From != "" {
		s += " (" + l["from"] + " " + x.From + ")"
	}
	return s
}

// HTML is the invoice for printing, in "en" or "tr". names has the projects' names.
func (i Invoice) HTML(lang string, names map[string]string) ([]byte, error) {
	l, ok := labels[lang]
	if !ok {
		lang, l = "en", labels["en"]
	}
	name := func(p string) string {
		if n := names[p]; n != "" {
			return n
		}
		return p
	}
	money := func(m Minor) string { return point(int64(m), i.Digits) }
	d := struct {
		Lang     string
		L        map[string]string
		I        Invoice
		Lines    []row
		Sums     []row
		Heads    []string
		Machines [][]string
	}{Lang: lang, L: l, I: i}
	for _, x := range i.Lines {
		d.Lines = append(d.Lines, row{What: i.label(l, x), Project: name(x.Project), Quantity: x.Quantity, Unit: l[x.Unit], Price: x.Price.String(), Amount: money(x.Amount)})
	}
	if i.Discount != 0 {
		d.Sums = append(d.Sums, row{What: l["subtotal"], Amount: money(i.Subtotal)}, row{What: l["discount"] + " " + i.DiscountRate.String() + " %", Amount: money(-i.Discount)})
	}
	tax := i.TaxName
	if tax == "" {
		tax = l["tax"]
	}
	d.Sums = append(d.Sums, row{What: l["net"], Amount: money(i.Net)}, row{What: tax + " " + i.TaxRate.String() + " %", Amount: money(i.Tax)}, row{What: l["total"], Amount: i.Total.Format(i.Currency), Last: true})
	var shown []string
	for _, m := range Metrics {
		for _, x := range i.Machines {
			if x.of(m) != 0 {
				shown = append(shown, m)
				d.Heads = append(d.Heads, l[m]+", "+l[Units[m]])
				break
			}
		}
	}
	for _, x := range i.Machines {
		cells := []string{x.Name, name(x.Project)}
		for _, m := range shown {
			cells = append(cells, amount(x.of(m), unit(m, i.Period)))
		}
		d.Machines = append(d.Machines, cells)
	}
	var b bytes.Buffer
	err := page.Execute(&b, d)
	return b.Bytes(), err
}

// cell keeps a spreadsheet from taking a name for a formula.
func cell(s string) string {
	if s != "" && strings.ContainsAny(s[:1], "=+-@\t\r") {
		return "'" + s
	}
	return s
}

// CSV has a row for each line and each sum.
func (i Invoice) CSV() ([]byte, error) {
	var b bytes.Buffer
	w := csv.NewWriter(&b)
	money := func(m Minor) string { return point(int64(m), i.Digits) }
	out := func(kind string, x Line, quantity, price, amount string) {
		_ = w.Write([]string{i.Number, i.Kind, i.Issued.Format(day), string(i.Period), cell(i.Customer.Name), kind, cell(x.Project), x.Unit, x.From, quantity, price, amount, i.Currency})
	}
	_ = w.Write([]string{"number", "kind", "issued", "period", "customer", "item", "project", "unit", "price from", "quantity", "price", "amount", "currency"})
	for _, x := range i.Lines {
		out(x.Metric, x, x.Quantity, x.Price.String(), money(x.Amount))
	}
	out("subtotal", Line{}, "", "", money(i.Subtotal))
	out("discount", Line{}, i.DiscountRate.String(), "", money(-i.Discount))
	out("net", Line{}, "", "", money(i.Net))
	out("tax", Line{}, i.TaxRate.String(), "", money(i.Tax))
	out("total", Line{}, "", "", money(i.Total))
	w.Flush()
	return b.Bytes(), w.Error()
}

// UsageCSV has the hours of machines as they were measured, in priced units.
func UsageCSV(mo Month, rows []Row) ([]byte, error) {
	var b bytes.Buffer
	w := csv.NewWriter(&b)
	head := []string{"hour", "project", "machine", "name", "seconds watched"}
	for _, m := range Metrics {
		if m != Fee {
			head = append(head, m+" ("+Units[m]+")")
		}
	}
	_ = w.Write(head)
	for _, r := range rows {
		c := []string{r.Hour.UTC().Format("2006-01-02T15:04Z"), cell(r.Project), cell(r.Machine), cell(r.Name), point(r.Seconds, 0)}
		for _, m := range Metrics {
			if m != Fee {
				c = append(c, amount(r.of(m), unit(m, mo)))
			}
		}
		_ = w.Write(c)
	}
	w.Flush()
	return b.Bytes(), w.Error()
}

// Unwatched counts the hours of a month until now in which nothing was measured at all. A
// month in which the metering began counts from its first hour.
func Unwatched(mo Month, rows []Row) int {
	seen := map[int64]bool{}
	var first, last int64
	for _, r := range rows {
		h := r.Hour.Unix() / 3600
		if len(seen) == 0 || h < first {
			first = h
		}
		last = max(last, h)
		seen[h] = true
	}
	if len(seen) == 0 {
		return 0
	}
	return int(last-first) + 1 - len(seen)
}
