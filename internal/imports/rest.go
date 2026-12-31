package imports

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/onurbaydas/virtomir/internal/virt"
)

// rest talks JSON with a platform's API.
type rest struct {
	name string // for messages
	base string
	http *http.Client
	head func(http.Header) // signs in
}

// answerError is a status that is no success.
type answerError struct {
	status int
	msg    string
}

func (e *answerError) Error() string        { return e.msg }
func (e *answerError) Is(target error) bool { return target == ErrSource }

func statusOf(err error) int {
	var a *answerError
	if errors.As(err, &a) {
		return a.status
	}
	return 0
}

// do sends body as JSON (or form values as a form) and reads the answer into into.
func (c *rest) do(ctx context.Context, method, path string, body, into any) (http.Header, error) {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	res, err := c.send(ctx, method, path, body, nil)
	if err != nil {
		return nil, err
	}
	defer res.Body.Close()
	if into != nil {
		if err := json.NewDecoder(io.LimitReader(res.Body, 256<<20)).Decode(into); err != nil && !errors.Is(err, io.EOF) {
			return nil, sourcef("%s does not answer as it should (%s %s): %v", c.name, method, trimQuery(path), err)
		}
	}
	return res.Header, nil
}

func trimQuery(p string) string { p, _, _ = strings.Cut(p, "?"); return p }

// send leaves the body to the caller; ctx has to live until it is read.
func (c *rest) send(ctx context.Context, method, path string, body any, extra http.Header) (*http.Response, error) {
	address := path
	if !strings.Contains(path, "://") {
		address = c.base + path
	}
	var in io.Reader
	kind := "application/json"
	switch b := body.(type) {
	case nil:
	case url.Values:
		in, kind = strings.NewReader(b.Encode()), "application/x-www-form-urlencoded"
	case Text:
		in, kind = strings.NewReader(string(b)), "text/plain"
	default:
		raw, err := json.Marshal(b)
		if err != nil {
			return nil, err
		}
		in = bytes.NewReader(raw)
	}
	req, err := http.NewRequestWithContext(ctx, method, address, in)
	if err != nil {
		return nil, sourcef("%s gave an address that cannot be used.", c.name)
	}
	req.Header.Set("Accept", "application/json")
	if in != nil {
		req.Header.Set("Content-Type", kind)
	}
	if c.head != nil {
		c.head(req.Header)
	}
	for k, v := range extra {
		req.Header[k] = v
	}
	res, err := c.http.Do(req)
	if err != nil {
		return nil, cleanHTTP(err, c.name)
	}
	if res.StatusCode >= 300 {
		defer res.Body.Close()
		raw, _ := io.ReadAll(io.LimitReader(res.Body, 64<<10))
		return nil, &answerError{res.StatusCode, fmt.Sprintf("%s answered %s: %s", c.name, res.Status, plain(raw))}
	}
	return res, nil
}

var tags = regexp.MustCompile(`(?s)<[^>]*>|\s+`)

// plain finds the sentence in an error's JSON or page.
func plain(raw []byte) string {
	var v any
	if json.Unmarshal(raw, &v) == nil {
		if s := sentence(v); s != "" {
			return s
		}
	}
	s := strings.TrimSpace(tags.ReplaceAllString(string(raw), " "))
	if len(s) > 400 {
		s = strings.ToValidUTF8(s[:400], "") + "…"
	}
	return s
}

func sentence(v any) string {
	switch v := v.(type) {
	case map[string]any:
		for _, k := range []string{"detail", "message", "error_description", "error", "fault", "message_list", "Message"} {
			if s := sentence(v[k]); s != "" {
				return s
			}
		}
		for _, x := range v {
			if m, ok := x.(map[string]any); ok {
				if s := sentence(m); s != "" {
					return s
				}
			}
		}
	case []any:
		for _, x := range v {
			if s := sentence(x); s != "" {
				return s
			}
		}
	case string:
		return v
	}
	return ""
}

// cleanHTTP keeps what is known as it is, and addresses (they may carry a ticket) out of the rest.
func cleanHTTP(err error, host string) error {
	var cert *UntrustedCert
	if errors.As(err, &cert) {
		return cert
	}
	var cv *tls.CertificateVerificationError
	if errors.As(err, &cv) && len(cv.UnverifiedCertificates) > 0 {
		return &UntrustedCert{fingerprintOf(cv.UnverifiedCertificates[0])}
	}
	var known *kindError
	if errors.As(err, &known) {
		return known
	}
	if errors.Is(err, context.Canceled) {
		return err
	}
	var u *url.Error
	if errors.As(err, &u) {
		err = u.Err
	}
	return sourcef("%s does not answer: %v", host, err)
}

// wait asks until check says it is done.
func wait(ctx context.Context, what string, limit time.Duration, check func() (bool, error)) error {
	for start := time.Now(); ; {
		ok, err := check()
		if ok || err != nil {
			return err
		}
		if time.Since(start) > limit {
			return sourcef("%s did not get ready within %s.", what, limit)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(pollEvery):
		}
	}
}

func decodeJSON(raw []byte, into any) error {
	if err := json.Unmarshal(raw, into); err != nil {
		return sourcef("The answer cannot be read: %v", err)
	}
	return nil
}

var pollEvery = 2 * time.Second // shorter in tests

// tidy runs what cleans up at the source, also after the copy was cancelled.
func tidy(ctx context.Context, f func(ctx context.Context)) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Minute)
	defer cancel()
	f(ctx)
}

// saveBody writes a download to a file of dir.
func saveBody(res *http.Response, dir, format string, report func(string)) (virt.ImportSource, error) {
	defer res.Body.Close()
	file := filepath.Join(dir, "disk."+format)
	f, err := os.OpenFile(file, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return virt.ImportSource{}, err
	}
	if res.ContentLength > 0 {
		err = writeSparse(f, res.Body, uint64(res.ContentLength), report)
	} else {
		var n int64
		if n, err = io.Copy(f, res.Body); err == nil && n == 0 {
			err = sourcef("The disk came without its contents.")
		}
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		_ = os.Remove(file)
		return virt.ImportSource{}, err
	}
	return virt.ImportSource{Path: file, Format: format, Done: func() { _ = os.Remove(file) }}, nil
}

// flag is a bool some APIs write as a string.
type flag bool

func (f *flag) UnmarshalJSON(b []byte) error {
	*f = strings.Trim(string(b), `"`) == "true"
	return nil
}

var hostPort = regexp.MustCompile(`^([A-Za-z0-9][A-Za-z0-9.-]*|\[[0-9A-Fa-f:]+\])(:\d{1,5})?$`)

// httpsHost makes https://host[:port] of what was typed, with a port when there is none.
func httpsHost(address, port string) (string, error) {
	h := strings.TrimPrefix(strings.TrimSpace(address), "https://")
	h, _, _ = strings.Cut(h, "/")
	if !hostPort.MatchString(h) {
		return "", invalidf("The address is a name or IP address, with :port when it is not the usual one.")
	}
	if i := strings.LastIndex(h, ":"); port != "" && (i < 0 || strings.HasSuffix(h, "]")) {
		h += ":" + port
	} else if i >= 0 && !strings.HasSuffix(h, "]") {
		if n, err := strconv.Atoi(h[i+1:]); err != nil || n < 1 || n > 65535 {
			return "", invalidf("%s is not a port.", h[i+1:])
		}
	}
	return "https://" + h, nil
}
