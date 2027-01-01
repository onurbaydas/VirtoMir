package compliance

import (
	"bytes"
	"encoding/csv"
	"strings"
)

// What an auditor asks, matched with what VirtoMir can show. The numbers and names were
// checked against PCI DSS v4.0.1 and the technical measures (table 4.1) of the Turkish data
// protection authority's "Kişisel Veri Güvenliği Rehberi"; the names of ISO/IEC 27001:2022
// Annex A against published lists. None of it says that somebody complies: a standard asks for
// more than settings of one host, and Yours names what is left.

// StatusYours marks a control VirtoMir has nothing to show for.
const StatusYours Status = "yours"

// Evidence is one thing looked at on this host.
type Evidence struct {
	ID     string `json:"id"`
	Title  string `json:"title"`
	Status Status `json:"status"`
	Detail string `json:"detail"`
}

// Control is one requirement.
type Control struct {
	Ref      string   `json:"ref,omitempty"`
	Title    string   `json:"title"`
	English  string   `json:"english,omitempty"` // when the official name is in another language
	Evidence []string `json:"evidence"`
	Yours    string   `json:"yours,omitempty"`
	Status   Status   `json:"status"`
}

type Framework struct {
	ID       string    `json:"id"`
	Name     string    `json:"name"`
	Scope    string    `json:"scope"`
	Controls []Control `json:"controls"`
}

// IDs of evidence that does not come from a host check.
const (
	EvSignIn     = "sign-in"
	EvSecond     = "second-factor"
	EvTLS        = "encrypted-access"
	EvLog        = "activity-log"
	EvApproval   = "second-person"
	EvBackup     = "machine-backups"
	EvRestore    = "restore-tests"
	EvEncryption = "disk-encryption"
	EvFirewall   = "machine-firewalls"
	EvAlerts     = "alerts"
	EvHA         = "restart-elsewhere"
)

const (
	evSSHRoot  = "cis-5.2.5-ssh-root-login"
	evSSHEmpty = "cis-5.2.11-ssh-empty-passwords"
	evSVirt    = "stig-svirt-mac-isolation"
	evHostFW   = "cis-3.5.1-host-firewall"
	evUpdates  = "cis-1.8-unattended-updates"
	evTime     = "cis-2.2.1-time-synchronization"
	evKptr     = "cis-1.5.1-kernel-kptr-restrict"
	evDmesg    = "cis-1.5.2-kernel-dmesg-restrict"
	evRPFilter = "cis-3.2.1-kernel-rp-filter"
	evServices = "cis-2.1-unneeded-services"
	evCores    = "cis-1.5.4-core-dumps-restricted"
)

// What stays with people.
const (
	yoursRoles    = "Who may do what has to be written down, and reviewed from time to time."
	yoursGuests   = "The systems inside the machines need the same; VirtoMir looks at the host."
	yoursLogs     = "Somebody has to read the logs, and they have to be kept as long as the rule asks."
	yoursBackup   = "Decide how long backups are kept, and keep a copy at another place."
	yoursKeys     = "Decide who holds the recovery key and where it is kept."
	yoursNetwork  = "The firewall at the edge of your network and a drawing of it."
	yoursChange   = "Changes outside VirtoMir, and a note of why each change was made."
	yoursTest     = "A penetration test by somebody independent."
	yoursIDS      = "An intrusion detection system; VirtoMir does not inspect traffic for attacks."
	yoursAV       = "Protection against malware inside the machines."
	yoursData     = "This is about the data in your applications, which VirtoMir does not see."
	yoursPlan     = "A written plan for an outage, and a practice run."
	yoursCard     = "How card numbers are stored is decided in your application and database."
	yoursAccounts = "Accounts of people who left have to be closed in Linux, LDAP or your sign-in provider."
)

var frameworks = []Framework{
	{ID: "kvkk", Name: "KVKK", Scope: "Kişisel Veri Güvenliği Rehberi, Tablo 4.1: teknik tedbirler", Controls: []Control{
		{Title: "Yetki Matrisi", English: "Authorisation matrix", Evidence: []string{EvSignIn}, Yours: yoursRoles},
		{Title: "Yetki Kontrol", English: "Authorisation control", Evidence: []string{EvSignIn, EvSecond, EvApproval}, Yours: yoursRoles},
		{Title: "Erişim Logları", English: "Access logs", Evidence: []string{EvLog}, Yours: yoursLogs},
		{Title: "Kullanıcı Hesap Yönetimi", English: "User account management", Evidence: []string{EvSignIn, EvSecond, evSSHEmpty}, Yours: yoursAccounts},
		{Title: "Ağ Güvenliği", English: "Network security", Evidence: []string{EvTLS, evHostFW, evRPFilter, evServices}, Yours: yoursNetwork},
		{Title: "Uygulama Güvenliği", English: "Application security", Evidence: []string{evUpdates}, Yours: yoursGuests},
		{Title: "Şifreleme", English: "Encryption", Evidence: []string{EvEncryption, EvTLS}, Yours: yoursGuests},
		{Title: "Sızma Testi", English: "Penetration test", Yours: yoursTest},
		{Title: "Saldırı Tespit ve Önleme Sistemleri", English: "Intrusion detection and prevention", Yours: yoursIDS},
		{Title: "Log Kayıtları", English: "Log records", Evidence: []string{EvLog, evTime}, Yours: yoursLogs},
		{Title: "Veri Maskeleme", English: "Data masking", Yours: yoursData},
		{Title: "Veri Kaybı Önleme Yazılımları", English: "Data loss prevention software", Yours: yoursData},
		{Title: "Yedekleme", English: "Backup", Evidence: []string{EvBackup, EvRestore}, Yours: yoursBackup},
		{Title: "Güvenlik Duvarları", English: "Firewalls", Evidence: []string{evHostFW, EvFirewall}, Yours: yoursNetwork},
		{Title: "Güncel Anti-Virüs Sistemleri", English: "Up-to-date antivirus", Yours: yoursAV},
		{Title: "Silme, Yok Etme veya Anonim Hale Getirme", English: "Deletion, destruction or anonymisation", Yours: yoursData},
		{Title: "Anahtar Yönetimi", English: "Key management", Evidence: []string{EvEncryption}, Yours: yoursKeys},
	}},
	{ID: "iso27001", Name: "ISO/IEC 27001:2022", Scope: "Annex A, the controls a virtualization host has a part in", Controls: []Control{
		{Ref: "A.5.3", Title: "Segregation of duties", Evidence: []string{EvApproval}, Yours: yoursRoles},
		{Ref: "A.5.18", Title: "Access rights", Evidence: []string{EvSignIn}, Yours: yoursRoles},
		{Ref: "A.5.30", Title: "ICT readiness for business continuity", Evidence: []string{EvRestore, EvHA}, Yours: yoursPlan},
		{Ref: "A.8.2", Title: "Privileged access rights", Evidence: []string{EvSecond, evSSHRoot}, Yours: yoursRoles},
		{Ref: "A.8.5", Title: "Secure authentication", Evidence: []string{EvSignIn, EvSecond, EvTLS, evSSHEmpty}, Yours: yoursGuests},
		{Ref: "A.8.7", Title: "Protection against malware", Yours: yoursAV},
		{Ref: "A.8.8", Title: "Management of technical vulnerabilities", Evidence: []string{evUpdates}, Yours: yoursGuests},
		{Ref: "A.8.9", Title: "Configuration management", Evidence: []string{evServices, evSVirt, evKptr, evDmesg, evCores}, Yours: yoursChange},
		{Ref: "A.8.13", Title: "Information backup", Evidence: []string{EvBackup, EvRestore}, Yours: yoursBackup},
		{Ref: "A.8.14", Title: "Redundancy of information processing facilities", Evidence: []string{EvHA}, Yours: yoursPlan},
		{Ref: "A.8.15", Title: "Logging", Evidence: []string{EvLog}, Yours: yoursLogs},
		{Ref: "A.8.16", Title: "Monitoring activities", Evidence: []string{EvAlerts}, Yours: yoursIDS},
		{Ref: "A.8.17", Title: "Clock synchronization", Evidence: []string{evTime}},
		{Ref: "A.8.20", Title: "Networks security", Evidence: []string{evHostFW, evRPFilter}, Yours: yoursNetwork},
		{Ref: "A.8.22", Title: "Segregation of networks", Evidence: []string{EvFirewall}, Yours: yoursNetwork},
		{Ref: "A.8.24", Title: "Use of cryptography", Evidence: []string{EvEncryption, EvTLS}, Yours: yoursKeys},
		{Ref: "A.8.32", Title: "Change management", Evidence: []string{EvLog, EvApproval}, Yours: yoursChange},
	}},
	{ID: "pci", Name: "PCI DSS v4.0.1", Scope: "The requirements a virtualization host has a part in", Controls: []Control{
		{Ref: "1.3.1", Title: "Inbound traffic to the cardholder data environment is restricted", Evidence: []string{evHostFW, EvFirewall}, Yours: yoursNetwork},
		{Ref: "2.2.4", Title: "Only necessary services are enabled", Evidence: []string{evServices}, Yours: yoursGuests},
		{Ref: "2.2.6", Title: "System security parameters prevent misuse", Evidence: []string{evSVirt, evKptr, evDmesg, evCores}, Yours: yoursGuests},
		{Ref: "2.2.7", Title: "Non-console administrative access is encrypted", Evidence: []string{EvTLS}, Yours: yoursGuests},
		{Ref: "3.5.1", Title: "Card numbers are unreadable wherever they are stored", Yours: yoursCard},
		{Ref: "5.2.1", Title: "An anti-malware solution is deployed", Yours: yoursAV},
		{Ref: "6.3.3", Title: "Security patches are installed", Evidence: []string{evUpdates}, Yours: yoursGuests},
		{Ref: "6.5.1", Title: "Changes follow a procedure", Evidence: []string{EvLog, EvApproval}, Yours: yoursChange},
		{Ref: "7.2.2", Title: "Access is assigned by job and with the least privilege", Evidence: []string{EvSignIn}, Yours: yoursRoles},
		{Ref: "8.2.1", Title: "Every user has a unique ID", Evidence: []string{EvSignIn}, Yours: yoursAccounts},
		{Ref: "8.4.1", Title: "Administrators sign in with a second factor", Evidence: []string{EvSecond}, Yours: yoursGuests},
		{Ref: "10.2.1", Title: "Audit logs are enabled", Evidence: []string{EvLog}, Yours: yoursGuests},
		{Ref: "10.3.4", Title: "Changes to audit logs are noticed", Evidence: []string{EvLog}, Yours: yoursGuests},
		{Ref: "10.4.1", Title: "Audit logs are reviewed daily", Yours: yoursLogs},
		{Ref: "10.6.1", Title: "Clocks are synchronized", Evidence: []string{evTime}, Yours: yoursGuests},
		{Ref: "11.5.1", Title: "Intrusions into the network are detected", Yours: yoursIDS},
	}},
}

// Frameworks judges every control by its worst evidence. Evidence that is missing counts as an
// error, never as fine.
func Frameworks(ev []Evidence) []Framework {
	byID := map[string]Status{}
	for _, e := range ev {
		byID[e.ID] = e.Status
	}
	rank := map[Status]int{StatusPass: 0, StatusWarn: 1, StatusError: 2, StatusFail: 3}
	out := make([]Framework, len(frameworks))
	for i, f := range frameworks {
		out[i] = f
		out[i].Controls = make([]Control, len(f.Controls))
		for j, c := range f.Controls {
			c.Status = StatusYours
			if len(c.Evidence) > 0 {
				c.Status = StatusPass
			} else {
				c.Evidence = []string{}
			}
			for _, id := range c.Evidence {
				s, ok := byID[id]
				if _, known := rank[s]; !ok || !known {
					s = StatusError
				}
				if rank[s] > rank[c.Status] {
					c.Status = s
				}
			}
			out[i].Controls[j] = c
		}
	}
	return out
}

// FrameworkCSV is one line per control, for the folder an auditor gets.
func FrameworkCSV(f Framework, ev []Evidence, host, when string) []byte {
	byID := map[string]Evidence{}
	for _, e := range ev {
		byID[e.ID] = e
	}
	var b bytes.Buffer
	w := csv.NewWriter(&b)
	_ = w.Write([]string{"Standard", "Ref", "Control", "Status", "Evidence", "Left to you", "Host", "Looked at"})
	for _, c := range f.Controls {
		var lines []string
		for _, id := range c.Evidence {
			e := byID[id]
			lines = append(lines, safeCell(e.Title+" ["+string(e.Status)+"]: "+e.Detail))
		}
		title := c.Title
		if c.English != "" {
			title += " (" + c.English + ")"
		}
		_ = w.Write([]string{f.Name, c.Ref, title, string(c.Status), strings.Join(lines, "\n"), c.Yours, safeCell(host), when})
	}
	w.Flush()
	return b.Bytes()
}

// safeCell keeps a spreadsheet from taking a name for a formula.
func safeCell(s string) string {
	if s != "" && strings.ContainsRune("=+-@\t\r", rune(s[0])) {
		return "'" + s
	}
	return s
}
