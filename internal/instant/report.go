package instant

import (
	"encoding/base64"
	"html/template"
	"io"
	"time"
)

// WriteReport writes a proof as one HTML page that needs nothing else: to print or to file.
func (s *Service) WriteReport(w io.Writer, id string) error {
	p, err := s.Proof(id)
	if err != nil {
		return err
	}
	type guest struct {
		ProvenGuest
		Picture template.URL
	}
	page := struct {
		Proof
		Guests []guest
	}{Proof: p}
	for i, g := range p.Machines {
		x := guest{ProvenGuest: g}
		if raw, err := s.Screen(id, i); err == nil {
			x.Picture = template.URL("data:image/png;base64," + base64.StdEncoding.EncodeToString(raw))
		}
		page.Guests = append(page.Guests, x)
	}
	return reportPage.Execute(w, page)
}

var reportPage = template.Must(template.New("proof").Funcs(template.FuncMap{
	"when": func(t time.Time) string { return t.Local().Format("2 Jan 2006 15:04 MST") },
	"mark": func(c CheckResult) string {
		switch {
		case c.Unknown:
			return "not checked"
		case c.OK:
			return "ok"
		}
		return "failed"
	},
}).Parse(`<!DOCTYPE html>
<html lang="en"><head><meta charset="utf-8"><title>Backup proof {{.Name}}, {{when .Started}}</title>
<style>body{font:14px/1.5 system-ui,sans-serif;max-width:860px;margin:32px auto;padding:0 16px;color:#1b1f24}h1{font-size:22px}h2{font-size:17px;margin:28px 0 4px}
table{border-collapse:collapse;margin:8px 0}td,th{border:1px solid #c9d1d9;padding:4px 10px;text-align:left}img{max-width:100%;border:1px solid #c9d1d9;margin-top:8px}
.passed{color:#1a7f37}.failed{color:#cf222e}.unclear{color:#9a6700}section{break-inside:avoid}</style></head><body>
<h1>Backup proof: {{.Name}}</h1>
<p>Result: <strong class="{{.Result}}">{{.Result}}</strong>. Started {{when .Started}}, finished {{when .Finished}}, by {{.By}}.
Each backup was started as a machine of its own in networks that lead nowhere, asked through its guest agent, and deleted again.</p>
{{range .Guests}}<section><h2>{{.Name}}: <span class="{{.Result}}">{{.Result}}</span></h2>
<p>{{.Reason}}.{{if .Backup}} Backup of {{when .BackupTime}} ({{.Backup}}).{{end}}{{if .OS}} {{.OS}}.{{end}}</p>
{{if .Checks}}<table><tr><th>Check</th><th>Result</th><th></th></tr>{{range .Checks}}<tr><td>{{.String}}</td><td>{{mark .}}</td><td>{{.Detail}}</td></tr>{{end}}</table>{{end}}
{{if .Picture}}<img alt="The screen of {{.Name}}" src="{{.Picture}}">{{end}}</section>{{end}}
</body></html>
`))
