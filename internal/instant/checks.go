package instant

import (
	"context"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/onurbaydas/virtomir/internal/virt"
)

// Check asks one thing of a machine, from inside through its guest agent: a proof's network has
// no way in, not even for this host.
type Check struct {
	Kind string `json:"kind"`           // service, port or http
	Name string `json:"name,omitempty"` // service: its name in systemd, OpenRC or Windows
	Port int    `json:"port,omitempty"`
	TLS  bool   `json:"tls,omitempty"`
	Path string `json:"path,omitempty"` // http
	Text string `json:"text,omitempty"` // http: the page has to contain this
}

// CheckResult is how it went. Unknown: it could not be asked.
type CheckResult struct {
	Check
	OK      bool   `json:"ok"`
	Unknown bool   `json:"unknown,omitempty"`
	Detail  string `json:"detail,omitempty"`
}

var (
	serviceRE = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9@._:$-]{0,127}$`)
	pathRE    = regexp.MustCompile(`^/[A-Za-z0-9/._~%?&=+,:@-]{0,500}$`)
)

func (c *Check) check() error {
	switch c.Kind {
	case "service":
		if !serviceRE.MatchString(c.Name) {
			return inputf("%q is not the name of a service.", c.Name)
		}
		*c = Check{Kind: c.Kind, Name: c.Name}
	case "port", "http":
		if c.Port < 1 || c.Port > 65535 {
			return inputf("A port is 1 to 65535.")
		}
		if c.Kind == "port" {
			*c = Check{Kind: c.Kind, Port: c.Port}
			return nil
		}
		if c.Path == "" {
			c.Path = "/"
		}
		if !pathRE.MatchString(c.Path) {
			return inputf("The path looks like /health.")
		}
		if len(c.Text) > 200 {
			return inputf("The text is at most 200 characters.")
		}
		c.Name = ""
	default:
		return inputf("A check is a service, a port or http.")
	}
	return nil
}

func (c Check) String() string {
	switch c.Kind {
	case "service":
		return "service " + c.Name
	case "port":
		return "port " + strconv.Itoa(c.Port)
	}
	scheme := "http"
	if c.TLS {
		scheme = "https"
	}
	return fmt.Sprintf("%s on port %d%s", scheme, c.Port, c.Path)
}

const (
	shService = `if command -v systemctl >/dev/null 2>&1; then systemctl is-active -- "$1"; elif command -v rc-service >/dev/null 2>&1; then rc-service "$1" status; else echo "no service manager"; exit 77; fi`
	// The kernel's own table, so no tool has to be there: state 0A listens.
	shPort = `cat /proc/net/tcp /proc/net/tcp6 2>/dev/null | grep -qiE "^ *[0-9]+: [0-9A-F]+:$1 [0-9A-F]+:[0-9A-F]+ 0A "`
	// A server may listen on the machine's own address only.
	shHTTP = `if command -v curl >/dev/null 2>&1; then get() { curl -skL --max-time 10 -w '\n%{http_code}' "$1"; }; elif command -v wget >/dev/null 2>&1; then get() { wget -q -T 10 -t 1 --no-check-certificate -O - "$1" && printf '\n200'; }; else echo "neither curl nor wget"; exit 77; fi
for h in 127.0.0.1 $(hostname -I 2>/dev/null); do case "$h" in *:*) continue;; esac; if out=$(get "$1://$h:$2$3"); then printf '%s' "$out" | tail -c 200000; exit 0; fi; done; exit 1`
)

// argv is the command for it.
func (c Check) argv(windows bool) []string {
	sh := func(script string, args ...string) []string {
		return append([]string{"/bin/sh", "-c", script, "sh"}, args...)
	}
	// The values went through check(), so nothing in them ends the quotes.
	ps := func(script string) []string {
		return []string{"powershell.exe", "-NoProfile", "-NonInteractive", "-Command", script}
	}
	scheme := "http"
	if c.TLS {
		scheme = "https"
	}
	switch {
	case c.Kind == "service" && windows:
		return ps(`$s=(Get-Service -Name '` + c.Name + `' -ErrorAction Stop).Status; $s; if ($s -ne 'Running') { exit 1 }`)
	case c.Kind == "service":
		return sh(shService, c.Name)
	case c.Kind == "port" && windows:
		return ps(`if (-not (Get-NetTCPConnection -State Listen -LocalPort ` + strconv.Itoa(c.Port) + ` -ErrorAction SilentlyContinue)) { exit 1 }`)
	case c.Kind == "port":
		return sh(shPort, fmt.Sprintf("%04X", c.Port))
	case windows:
		return ps(`[Net.ServicePointManager]::ServerCertificateValidationCallback={$true}; $r=Invoke-WebRequest -UseBasicParsing -TimeoutSec 10 -Uri '` +
			fmt.Sprintf("%s://127.0.0.1:%d%s", scheme, c.Port, c.Path) + `'; $t=[string]$r.Content; $t.Substring(0,[Math]::Min(200000,$t.Length)); [string]$r.StatusCode`)
	}
	return sh(shHTTP, scheme, strconv.Itoa(c.Port), c.Path)
}

// judge reads what the command said.
func (c Check) judge(r virt.GuestExecResult) CheckResult {
	out := CheckResult{Check: c, OK: r.ExitCode == 0}
	text := strings.TrimSpace(r.Stdout)
	if r.ExitCode == 77 {
		out.Unknown, out.Detail = true, text
		return out
	}
	switch c.Kind {
	case "port":
		if !out.OK {
			out.Detail = "nothing listens there"
		}
	case "service":
		if !out.OK {
			out.Detail = short(text + " " + strings.TrimSpace(r.Stderr))
		}
	default:
		if !out.OK {
			out.Detail = "no answer"
			break
		}
		body, code := "", text
		if i := strings.LastIndexByte(text, '\n'); i >= 0 {
			body, code = text[:i], strings.TrimSpace(text[i+1:])
		}
		n, _ := strconv.Atoi(code)
		switch {
		case n < 200 || n >= 400:
			out.OK, out.Detail = false, "it answered "+short(code)
		case c.Text != "" && !strings.Contains(body, c.Text):
			out.OK, out.Detail = false, "the page does not contain the text"
		default:
			out.Detail = "it answered " + code
		}
	}
	return out
}

func short(s string) string {
	s = strings.TrimSpace(s)
	if r := []rune(s); len(r) > 200 {
		return string(r[:200]) + "…"
	}
	return s
}

// tryCheck asks until it is well or time is up: services need a while after the system.
func (s *Service) tryCheck(ctx context.Context, uuid string, windows bool, c Check, end time.Time) CheckResult {
	for {
		one, cancel := context.WithTimeout(ctx, 45*time.Second)
		r, err := s.o.Host.GuestExec(one, uuid, c.argv(windows))
		cancel()
		out := CheckResult{Check: c}
		if err != nil {
			// The agent's own settings forbid programs (the default on Red Hat systems).
			out.Unknown, out.Detail = strings.Contains(err.Error(), "does not allow this"), short(err.Error())
		} else {
			out = c.judge(r)
		}
		if out.OK || out.Unknown || !s.now().Before(end) || sleep(ctx, s.every) != nil {
			return out
		}
	}
}
