package imports

// CloudSession is what internal/clouds talks to a cloud with: the accounts and the ways to sign
// in are the ones machines are copied with.

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/onurbaydas/virtomir/internal/s3"
)

// The clouds whose machines are managed, but not copied from or to.
const (
	Hetzner      = "hetzner"
	DigitalOcean = "digitalocean"
	Vultr        = "vultr"
	Linode       = "linode"
	Scaleway     = "scaleway"
)

// CloudNames are the clouds in the order they are shown.
var CloudNames = []struct{ Kind, Name string }{
	{AWS, "Amazon Web Services"}, {Azure, "Microsoft Azure"}, {Google, "Google Cloud"}, {Oracle, "Oracle Cloud"},
	{Hetzner, "Hetzner Cloud"}, {DigitalOcean, "DigitalOcean"}, {Vultr, "Vultr"}, {Linode, "Akamai Cloud (Linode)"}, {Scaleway, "Scaleway"},
}

// CloudName is what the kind is called, or "".
func CloudName(kind string) string {
	for _, c := range CloudNames {
		if c.Kind == kind {
			return c.Name
		}
	}
	return ""
}

// Copies says whether machines can be copied from and to the cloud.
func (c Cloud) Copies() bool {
	return c.Kind == AWS || c.Kind == Azure || (c.Kind == Google || c.Kind == Oracle) && c.Bucket != ""
}

// Text is a body that is sent as it is.
type Text string

// CloudSession signs requests to one cloud in. Several goroutines may use it.
type CloudSession struct {
	c    Cloud
	http *http.Client
	mu   sync.Mutex // of the token
	az   *azureCloud
	gc   *googleCloud
	oc   *oracleCloud
}

// DialCloud makes a session; nothing is sent yet. t is nil outside of tests.
func DialCloud(c Cloud, t http.RoundTripper) (*CloudSession, error) {
	s := &CloudSession{c: c, http: cloudHTTP()}
	if t != nil {
		s.http.Transport = t
	}
	var err error
	switch c.Kind {
	case Azure:
		s.az = newAzure(c)
		s.az.http = s.http
	case Google:
		if s.gc, err = newGoogle(c); err == nil {
			s.gc.http = s.http
		}
	case Oracle:
		if s.oc, err = newOracle(c); err == nil {
			s.oc.http = s.http
		}
	}
	return s, err
}

// Close lets go of idle connections.
func (s *CloudSession) Close() { s.http.CloseIdleConnections() }

// Project is the Google project of the key.
func (s *CloudSession) Project() string {
	if s.gc != nil {
		return s.gc.project
	}
	return s.c.Project
}

func (s *CloudSession) token(ctx context.Context) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	switch {
	case s.az != nil:
		err := s.az.signIn(ctx)
		return s.az.token, err
	case s.gc != nil:
		err := s.gc.signIn(ctx)
		return s.gc.token, err
	}
	return strings.TrimSpace(s.c.Secret), nil
}

// again repeats a request a busy service refused. One that changes something is only sent again
// when the service said that it did not look at it: a machine made twice is paid twice.
func again(ctx context.Context, method string, f func() error) error {
	if method == http.MethodGet {
		return retry(ctx, f)
	}
	return retry(ctx, func() error {
		err := f()
		if err != nil && statusOf(err) != http.StatusTooManyRequests {
			return &final{err}
		}
		return err
	})
}

// final is an error retry gives up at.
type final struct{ error }

func (f *final) Unwrap() error { return f.error }

// JSON sends body and reads the answer into into; address is a whole one.
func (s *CloudSession) JSON(ctx context.Context, method, address string, body, into any) (http.Header, error) {
	var h http.Header
	err := again(ctx, method, func() error {
		ctx, cancel := context.WithTimeout(ctx, time.Minute)
		defer cancel()
		var res *http.Response
		if s.oc != nil {
			var raw []byte
			var err error
			if body != nil {
				if raw, err = json.Marshal(body); err != nil {
					return err
				}
			}
			if res, err = s.oc.send(ctx, method, address, raw, false); err != nil {
				return err
			}
		} else {
			tok, err := s.token(ctx)
			if err != nil {
				return err
			}
			head := http.Header{"Authorization": {"Bearer " + tok}}
			if s.c.Kind == Scaleway {
				head = http.Header{"X-Auth-Token": {tok}}
			}
			r := &rest{name: CloudName(s.c.Kind), http: s.http}
			if res, err = r.send(ctx, method, address, body, head); err != nil {
				return err
			}
		}
		defer res.Body.Close()
		h = res.Header
		b, err := io.ReadAll(io.LimitReader(res.Body, 256<<20))
		if err != nil {
			return sourcef("%s broke off: %v", CloudName(s.c.Kind), err)
		}
		if into != nil && len(bytes.TrimSpace(b)) > 0 {
			return decodeJSON(b, into)
		}
		return nil
	})
	var f *final
	if errors.As(err, &f) {
		err = f.error
	}
	return h, err
}

// Public asks an address that needs no account, like a price list.
func (s *CloudSession) Public(ctx context.Context, address string, into any) error {
	return retry(ctx, func() error {
		_, err := (&rest{name: CloudName(s.c.Kind), http: s.http}).do(ctx, http.MethodGet, address, nil, into)
		return err
	})
}

func (s *CloudSession) aws(region string) *awsCloud {
	c := s.c
	if region != "" {
		c.Region = region
	}
	a := newAWS(c)
	a.http = s.http
	return a
}

// EC2 calls an action in a region ("": the account's); its answer is XML.
func (s *CloudSession) EC2(ctx context.Context, region, action string, params url.Values, into any) error {
	a := s.aws(region)
	form := url.Values{"Action": {action}, "Version": {"2016-11-15"}}
	for k, v := range params {
		form[k] = v
	}
	method := http.MethodPost
	if strings.HasPrefix(action, "Describe") || strings.HasPrefix(action, "Get") {
		method = http.MethodGet // may be repeated
	}
	err := again(ctx, method, func() error {
		raw, err := s.post(ctx, a.sign, "ec2", a.host("ec2")+"/", http.Header{"Content-Type": {"application/x-www-form-urlencoded; charset=utf-8"}}, []byte(form.Encode()))
		if err != nil {
			return err
		}
		if into != nil {
			if err := xml.Unmarshal(raw, into); err != nil {
				return sourcef("The answer of AWS to %s cannot be read: %v", action, err)
			}
		}
		return nil
	})
	var f *final
	if errors.As(err, &f) {
		err = f.error
	}
	return err
}

// AWSPrices asks the price list, which is in a few regions only.
func (s *CloudSession) AWSPrices(ctx context.Context, body, into any) error {
	raw, err := json.Marshal(body)
	if err != nil {
		return err
	}
	a := s.aws("us-east-1")
	return retry(ctx, func() error {
		b, err := s.post(ctx, a.sign, "pricing", "https://api.pricing.us-east-1.amazonaws.com/", http.Header{"Content-Type": {"application/x-amz-json-1.1"}, "X-Amz-Target": {"AWSPriceListService.GetProducts"}}, raw)
		if err != nil {
			return err
		}
		return decodeJSON(b, into)
	})
}

// AWS calls one of the services that speak JSON ("ecs", "eks", "ecr") in a region: target names
// the action where the service has one address for all, path where each has its own.
func (s *CloudSession) AWS(ctx context.Context, region, service, method, path, target string, body, into any) error {
	a := s.aws(region)
	host := service
	if service == "ecr" {
		host = "api.ecr"
	}
	raw := []byte{}
	if body != nil {
		var err error
		if raw, err = json.Marshal(body); err != nil {
			return err
		}
	}
	name := target[strings.LastIndex(target, ".")+1:]
	repeat := method // a question may be asked again
	if strings.HasPrefix(name, "Describe") || strings.HasPrefix(name, "List") || strings.HasPrefix(name, "Get") {
		repeat = http.MethodGet
	}
	err := again(ctx, repeat, func() error {
		ctx, cancel := context.WithTimeout(ctx, time.Minute)
		defer cancel()
		req, err := http.NewRequestWithContext(ctx, method, a.host(host)+path, bytes.NewReader(raw))
		if err != nil {
			return err
		}
		if target != "" {
			req.Header.Set("Content-Type", "application/x-amz-json-1.1")
			req.Header.Set("X-Amz-Target", target)
		}
		a.sign.Sign(req, service, fmt.Sprintf("%x", sha256.Sum256(raw)))
		res, err := s.http.Do(req)
		if err != nil {
			return cleanHTTP(err, "AWS")
		}
		defer res.Body.Close()
		b, err := io.ReadAll(io.LimitReader(res.Body, 64<<20))
		if err != nil {
			return sourcef("AWS broke off: %v", err)
		}
		if res.StatusCode >= 300 {
			var e struct {
				Type    string `json:"__type"`
				Message string `json:"message"`
			}
			if json.Unmarshal(b, &e) != nil || e.Message == "" {
				e.Message = plain(b)
			}
			status := res.StatusCode
			kind := e.Type[strings.LastIndex(e.Type, "#")+1:]
			if strings.Contains(kind, "Throttling") {
				status = http.StatusTooManyRequests
			}
			return &answerError{status, strings.TrimSpace("AWS: " + kind + " " + e.Message)}
		}
		if into != nil && len(b) > 0 {
			return decodeJSON(b, into)
		}
		return nil
	})
	var f *final
	if errors.As(err, &f) {
		err = f.error
	}
	return err
}

// ClusterToken signs in to an EKS cluster.
func (s *CloudSession) ClusterToken(region, cluster string) string {
	a := s.aws(region)
	return a.sign.ClusterToken(cluster, a.domain)
}

// Token is what the other services of Google take.
func (s *CloudSession) Token(ctx context.Context) (string, error) { return s.token(ctx) }

func (s *CloudSession) post(ctx context.Context, sign *s3.Client, service, address string, head http.Header, body []byte) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, address, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	for k, v := range head {
		req.Header[k] = v
	}
	sign.Sign(req, service, fmt.Sprintf("%x", sha256.Sum256(body)))
	res, err := s.http.Do(req)
	if err != nil {
		return nil, cleanHTTP(err, "AWS")
	}
	defer res.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(res.Body, 256<<20))
	if err != nil {
		return nil, sourcef("AWS broke off: %v", err)
	}
	if res.StatusCode == http.StatusOK {
		return raw, nil
	}
	var e struct {
		Code    string `xml:"Errors>Error>Code"`
		Message string `xml:"Errors>Error>Message"`
	}
	if xml.Unmarshal(raw, &e) != nil {
		e.Message = plain(raw)
	}
	status := res.StatusCode
	switch {
	case e.Code == "RequestLimitExceeded" || strings.Contains(string(raw), "Throttling"):
		status = http.StatusTooManyRequests
	case strings.HasSuffix(e.Code, ".NotFound") || strings.HasSuffix(e.Code, ".Malformed"):
		status = http.StatusNotFound
	}
	return nil, &answerError{status, strings.TrimSpace("AWS: " + e.Code + " " + e.Message)}
}

// Invalidf is an error about what somebody chose.
func Invalidf(format string, a ...any) error { return invalidf(format, a...) }

// Sourcef is an error about what the other side answered.
func Sourcef(format string, a ...any) error { return sourcef(format, a...) }
