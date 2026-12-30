package imports

// What internal/hypervisors uses of the sources here to manage the same platforms (ADR-0086):
// signing in, certificates, and the ways to reach a host. Importing stays in this package.

import (
	"context"
	"crypto/x509"
	"io"
	"net/http"
	"net/url"
)

// REST is a signed-in connection to a platform's JSON API.
type REST struct{ rest }

// NewREST talks to base; name is for messages, head signs each request in.
func NewREST(name, base, fingerprint string, head func(http.Header)) *REST {
	return &REST{rest{name: name, base: base, http: pinned(fingerprint), head: head}}
}

// Do sends body as JSON, or url.Values as a form, and reads the answer into into.
func (c *REST) Do(ctx context.Context, method, path string, body, into any) error {
	_, err := c.do(ctx, method, path, body, into)
	return err
}

// SetHead replaces what signs in.
func (c *REST) SetHead(head func(http.Header)) { c.head = head }

// HTTP is the client that trusts what this connection trusts.
func (c *REST) HTTP() *http.Client { return c.http }

// Base is the address every path is relative to.
func (c *REST) Base() string { return c.base }

// Close lets go of idle connections.
func (c *REST) Close() { c.http.CloseIdleConnections() }

// Pinned trusts a certificate an authority signed for the host, or the one with the fingerprint.
func Pinned(fingerprint string) *http.Client { return pinned(fingerprint) }

// HTTPSHost makes https://host[:port] of what was typed.
func HTTPSHost(address, port string) (string, error) { return httpsHost(address, port) }

// StatusOf is the HTTP status an error carries, or 0.
func StatusOf(err error) int { return statusOf(err) }

// CleanHTTP says what went wrong with a request without the address, which may carry a ticket.
func CleanHTTP(err error, host string) error { return cleanHTTP(err, host) }

// XAPI is a session with an XCP-ng or XenServer pool.
type XAPI struct{ x *xapi }

// DialXAPI signs in.
func DialXAPI(ctx context.Context, c Connection) (*XAPI, error) {
	s, err := dialXAPI(ctx, c)
	if err != nil {
		return nil, err
	}
	return &XAPI{s.(*xapi)}, nil
}

// Call calls a method; the session goes first by itself.
func (x *XAPI) Call(ctx context.Context, method string, into any, params ...any) error {
	return x.x.call(ctx, method, into, append([]any{x.x.session}, params...)...)
}

// Request is a request for one of the plain HTTP handlers, signed in through its address.
func (x *XAPI) Request(ctx context.Context, method, path string, q url.Values, body io.Reader) (*http.Request, error) {
	if q == nil {
		q = url.Values{}
	}
	q.Set("session_id", x.x.session)
	return http.NewRequestWithContext(ctx, method, x.x.base+path+"?"+q.Encode(), body)
}

// Do sends such a request; an answer that is no success is an error.
func (x *XAPI) Do(r *http.Request) (*http.Response, error) {
	res, err := x.x.http.Do(r)
	if err != nil {
		return nil, x.x.clean(err)
	}
	if res.StatusCode >= 300 {
		defer res.Body.Close()
		raw, _ := io.ReadAll(io.LimitReader(res.Body, 64<<10))
		return nil, sourcef("The host answered %s: %s", res.Status, plain(raw))
	}
	return res, nil
}

// Session is the session's reference.
func (x *XAPI) Session() string { return x.x.session }

// HTTP is the client that trusts the pool's certificate.
func (x *XAPI) HTTP() *http.Client { return x.x.http }

// Close signs out.
func (x *XAPI) Close() { x.x.close() }

// DialOVirt signs in to an engine; paths start with /api. It returns the function that leaves.
func DialOVirt(ctx context.Context, c Connection) (*REST, func(), error) {
	s, err := dialOVirt(ctx, c)
	if err != nil {
		return nil, nil, err
	}
	o := s.(*ovirt)
	return &REST{o.rest}, o.close, nil
}

// DialNutanix signs in to Prism; paths are those of its API v3.
func DialNutanix(ctx context.Context, c Connection) (*REST, func(), error) {
	s, err := dialNutanix(ctx, c)
	if err != nil {
		return nil, nil, err
	}
	n := s.(*nutanix)
	return &REST{n.rest}, n.close, nil
}

// Stack is a signed-in OpenStack project.
type Stack struct{ o *openstack }

// DialStack signs in with an application credential.
func DialStack(ctx context.Context, c Connection) (*Stack, error) {
	s, err := dialOpenStack(ctx, c)
	if err != nil {
		return nil, err
	}
	return &Stack{s.(*openstack)}, nil
}

// Do calls a service (compute, image, network, volume), with a new token when it is time.
func (s *Stack) Do(ctx context.Context, method, service, path string, body, into any) error {
	_, err := s.o.api(ctx, method, service, path, body, into)
	return err
}

// Has says whether the cloud has the service.
func (s *Stack) Has(service string) bool { return s.o.url[service] != "" }

// StackList reads a list to its end; id gives the marker of an entry.
func StackList[T any](ctx context.Context, s *Stack, service, path, key string, id func(T) string) ([]T, error) {
	return stackPages(ctx, s.o, service, path, key, id)
}

// Close lets go of idle connections.
func (s *Stack) Close() { s.o.close() }

// SSHCommand is the command line that runs command at user@host[:port] with root's key.
func SSHCommand(address, command string) []string { return sshTo(address)(command) }

// SSHOptions are the options and the destination; port is -p for ssh and -P for sftp and scp.
func SSHOptions(address, port string) (args []string, dest string) { return sshOptions(address, port) }

// CheckSSH refuses what is no user@host[:port].
func CheckSSH(address string) error { return checkSSH(address) }

// EncodedPowerShell is a command line for Windows that runs script.
func EncodedPowerShell(script string) string { return encodedPowerShell(script) }

// Explain turns what ssh complained about into a sentence.
func Explain(stderr string, err error) string { return explain(stderr, err) }

// MAC puts an address into its usual form, "" when it is none.
func MAC(s string) string { return macFrom(s) }

// Sign puts what signs in into h, for a request this connection does not send itself.
func (c *REST) Sign(h http.Header) {
	if c.head != nil {
		c.head(h)
	}
}

// Fingerprint is the SHA-256 of a certificate the way the UI shows it.
func Fingerprint(cert *x509.Certificate) string { return fingerprintOf(cert) }
