package apps

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"strconv"
	"strings"
	"time"
)

// Guest runs a program in the machine through its agent.
type Guest func(ctx context.Context, argv []string) (code int, stdout string, err error)

// Fixed programs: only a checked name is put in, as an argument of its own.
const (
	activeScript  = `if command -v systemctl >/dev/null 2>&1; then exec systemctl is-active --quiet "$1"; else exec rc-service "$1" status >/dev/null 2>&1; fi`
	restartScript = `if command -v systemctl >/dev/null 2>&1; then exec systemctl restart "$1"; else exec rc-service "$1" restart; fi`
	beatScript    = `f="/run/virtomir/heartbeat/$1"; [ -e "$f" ] || { echo missing; exit 0; }; echo $(( $(date +%s) - $(stat -c %Y "$f") ))`
)

func sh(script, arg string) []string { return []string{"/bin/sh", "-c", script, "sh", arg} }

// Restart restarts a service inside a Linux machine.
func Restart(ctx context.Context, g Guest, service string) error {
	if !unitRE.MatchString(service) {
		return fmt.Errorf("%q is not the name of a service", service)
	}
	code, _, err := g(ctx, sh(restartScript, service))
	if err == nil && code != 0 {
		err = fmt.Errorf("restarting %s ended with code %d", service, code)
	}
	return err
}

// probeTimeout is for one check.
const probeTimeout = 8 * time.Second

// Probe runs one check. addrs are the machine's own addresses, as the host knows them: a check
// cannot be pointed anywhere else.
func Probe(ctx context.Context, c Check, addrs []netip.Addr, g Guest) Result {
	ctx, cancel := context.WithTimeout(ctx, probeTimeout)
	defer cancel()
	r := Result{Check: c.String()}
	switch c.Kind {
	case TCP, HTTP:
		if len(addrs) == 0 {
			r.Unknown, r.Note = true, "no address of this machine is known"
			return r
		}
		err := errors.New("no answer")
		for _, a := range addrs {
			if c.Kind == TCP {
				err = dial(ctx, a, c.Port)
			} else {
				err = fetch(ctx, a, c)
			}
			if err == nil {
				r.OK = true
				return r
			}
		}
		r.Note = err.Error()
	case Service:
		code, _, err := g(ctx, sh(activeScript, c.Name))
		switch {
		case err != nil:
			r.Unknown, r.Note = true, "the guest agent does not answer: "+err.Error()
		case code == 0:
			r.OK = true
		default:
			r.Note = "it is not running"
		}
	case Heartbeat:
		code, out, err := g(ctx, sh(beatScript, c.Name))
		age, perr := strconv.Atoi(strings.TrimSpace(out))
		switch {
		case err != nil || code != 0:
			r.Unknown, r.Note = true, "the guest agent does not answer"
		case strings.TrimSpace(out) == "missing":
			r.Note = "there has been no heartbeat since the machine started"
		case perr != nil:
			r.Unknown, r.Note = true, "the guest gave no age"
		case age > c.MaxAgeSec:
			r.Note = fmt.Sprintf("the last heartbeat is %d seconds old", age)
		default:
			r.OK = true
		}
	}
	return r
}

func dial(ctx context.Context, a netip.Addr, port int) error {
	d := net.Dialer{Timeout: 3 * time.Second}
	conn, err := d.DialContext(ctx, "tcp", netip.AddrPortFrom(a, uint16(port)).String())
	if err != nil {
		return errors.New("the port does not accept connections")
	}
	return conn.Close()
}

func fetch(ctx context.Context, a netip.Addr, c Check) error {
	scheme := "http"
	if c.TLS {
		scheme = "https"
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, scheme+"://"+netip.AddrPortFrom(a, uint16(c.Port)).String()+c.Path, nil)
	if err != nil {
		return err
	}
	req.Header.Set("User-Agent", "VirtoMir check")
	client := &http.Client{
		// Only whether it answers counts, and the address is an IP: no certificate would fit.
		Transport:     &http.Transport{Proxy: nil, DisableKeepAlives: true, TLSClientConfig: &tls.Config{InsecureSkipVerify: true}}, //nolint:gosec
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	resp, err := client.Do(req)
	if err != nil {
		return errors.New("it does not answer")
	}
	resp.Body.Close()
	if c.Status != 0 && resp.StatusCode != c.Status || c.Status == 0 && resp.StatusCode >= 400 {
		return fmt.Errorf("it answers with status %d", resp.StatusCode)
	}
	return nil
}
