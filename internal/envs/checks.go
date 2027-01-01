package envs

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"strings"
	"time"
)

// Output is what a program inside a machine left behind.
type Output struct {
	Code   int    `json:"code"`
	Stdout string `json:"stdout"`
	Stderr string `json:"stderr,omitempty"`
}

// place is where checks look: the copy inside its namespace, or the real machine.
type place struct {
	// exec runs a program in the machine through its guest agent.
	exec func(ctx context.Context, argv []string, in string) (Output, error)
	dial dialFunc
	// address of the machine; asked again on every try, as it may appear late.
	address func() string
	pause   time.Duration // between two tries
}

// Words names a check for people.
func (c Check) Words() string {
	switch c.Kind {
	case "agent":
		return "the system answers"
	case "port":
		return fmt.Sprintf("port %d answers", c.Port)
	case "http":
		return fmt.Sprintf("http on port %d%s", c.Port, orStr(c.Path, "/"))
	case "service":
		return "service " + c.Service + " runs"
	}
	return "own script"
}

func (c Check) timeout() time.Duration {
	if c.TimeoutSec > 0 {
		return time.Duration(c.TimeoutSec) * time.Second
	}
	if c.Kind == "agent" {
		return 5 * time.Minute
	}
	return 2 * time.Minute
}

// run tries a check until it passes or its time is over.
func (c Check) run(ctx context.Context, machine string, p place) CheckResult {
	res := CheckResult{Machine: machine, Check: c.Words()}
	began := time.Now()
	ctx, cancel := context.WithTimeout(ctx, c.timeout())
	defer cancel()
	for {
		detail, err := c.once(ctx, p)
		if err == nil {
			res.OK, res.Detail = true, detail
			break
		}
		if ctx.Err() == nil || res.Detail == "" { // the reason, not "deadline exceeded"
			res.Detail = err.Error()
		}
		select {
		case <-ctx.Done():
		case <-time.After(orDur(p.pause, 3*time.Second)):
			continue
		}
		break
	}
	res.Detail = cut(res.Detail, 2000)
	res.Ms = time.Since(began).Milliseconds()
	return res
}

func orDur(a, b time.Duration) time.Duration {
	if a == 0 {
		return b
	}
	return a
}

func cut(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return strings.ToValidUTF8(s[:n], "") + "…"
}

func (c Check) once(ctx context.Context, p place) (string, error) {
	switch c.Kind {
	case "agent":
		out, err := p.exec(ctx, []string{"/bin/sh", "-c", "exit 0"}, "")
		if err != nil {
			return "", err
		}
		if out.Code != 0 {
			return "", fmt.Errorf("ended with %d", out.Code)
		}
		return "", nil
	case "service":
		if !serviceRE.MatchString(c.Service) {
			return "", invalidf("%q is not the name of a service", c.Service)
		}
		out, err := p.exec(ctx, []string{"systemctl", "is-active", "--", c.Service}, "")
		if err != nil {
			return "", err
		}
		if s := strings.TrimSpace(out.Stdout); out.Code != 0 {
			return "", errors.New(orStr(s, "not active"))
		}
		return "active", nil
	case "script":
		out, err := p.exec(ctx, []string{"/bin/sh", "-s"}, c.Script)
		if err != nil {
			return "", err
		}
		text := strings.TrimSpace(out.Stdout + "\n" + out.Stderr)
		if out.Code != 0 {
			return "", fmt.Errorf("ended with %d: %s", out.Code, text)
		}
		return text, nil
	}
	a, err := netip.ParseAddr(p.address())
	if err != nil {
		return "", errors.New("the machine has no known address yet")
	}
	to := netip.AddrPortFrom(a, uint16(c.Port)).String()
	if c.Kind == "port" {
		conn, err := p.dial(ctx, "tcp", to)
		if err != nil {
			return "", err
		}
		return "", conn.Close()
	}
	return c.http(ctx, p, to)
}

func (c Check) http(ctx context.Context, p place, to string) (string, error) {
	scheme := "http"
	if c.Port == 443 || c.Port == 8443 {
		scheme = "https"
	}
	cl := &http.Client{
		Transport: &http.Transport{
			DialContext:       func(ctx context.Context, network, _ string) (net.Conn, error) { return p.dial(ctx, network, to) },
			TLSClientConfig:   &tls.Config{InsecureSkipVerify: true}, // whether it answers, not who it is
			DisableKeepAlives: true,
		},
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		Timeout:       20 * time.Second,
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, scheme+"://"+to+orStr(c.Path, "/"), nil)
	if err != nil {
		return "", err
	}
	res, err := cl.Do(req)
	if err != nil {
		return "", err
	}
	defer res.Body.Close()
	_, _ = io.CopyN(io.Discard, res.Body, 64<<10)
	if c.Status != 0 && res.StatusCode != c.Status || c.Status == 0 && res.StatusCode >= 500 {
		return "", fmt.Errorf("answers %s", res.Status)
	}
	return res.Status, nil
}
