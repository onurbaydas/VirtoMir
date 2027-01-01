package hypervisors

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"

	"github.com/coder/websocket" // ISC

	"github.com/onurbaydas/virtomir/internal/engines"
	"github.com/onurbaydas/virtomir/internal/webaddr"
)

// Kube speaks to one Kubernetes cluster, for internal/away.
type Kube struct{ c *kubeClient }

// ParseKube reads a kubeconfig that has everything inside.
func ParseKube(raw string) (*Kube, error) {
	c, err := parseKubeconfig([]byte(raw), nil)
	if err != nil {
		return nil, err
	}
	return &Kube{c}, nil
}

// KubeAt is a cluster whose address, certificate authority (base64) and token are known.
func KubeAt(server, ca, token string) (*Kube, error) {
	u, err := url.Parse(server)
	if err != nil || u.Scheme != "https" || webaddr.Base(server) != nil {
		return nil, invalidf("the cluster has no https address yet")
	}
	pem, err := base64.StdEncoding.DecodeString(ca)
	conf := &tls.Config{MinVersion: tls.VersionTLS12, RootCAs: x509.NewCertPool()}
	if err != nil || !conf.RootCAs.AppendCertsFromPEM(pem) {
		return nil, invalidf("the certificate authority of the cluster is not readable")
	}
	c := &kubeClient{server: strings.TrimRight(server, "/"), token: token}
	c.dialWith(conf)
	return &Kube{c}, nil
}

// Address of the cluster.
func (k *Kube) Address() string { return strings.TrimPrefix(k.c.server, "https://") }

// Close lets go of idle connections.
func (k *Kube) Close() { k.c.http.CloseIdleConnections(); k.c.ws.CloseIdleConnections() }

// Call asks the API; the errors are this package's.
func (k *Kube) Call(ctx context.Context, method, path string, in, out any) error {
	return k.c.call(ctx, method, path, in, out)
}

// Patch changes an object; how is "merge", "strategic-merge" or "apply".
func (k *Kube) Patch(ctx context.Context, path, how string, in, out any) error {
	kind := "application/" + how + "-patch+json"
	if how == "apply" {
		kind = "application/apply-patch+yaml" // JSON is YAML
	}
	return k.c.callAs(ctx, http.MethodPatch, path, kind, in, out)
}

// Text streams an answer that is not JSON, like a log.
func (k *Kube) Text(ctx context.Context, path string, w io.Writer) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, k.c.server+path, nil)
	if err != nil {
		return err
	}
	if k.c.token != "" {
		req.Header.Set("Authorization", "Bearer "+k.c.token)
	}
	res, err := k.c.ws.Do(req)
	if err != nil {
		return fmt.Errorf("the Kubernetes cluster does not answer: %w", err)
	}
	defer res.Body.Close()
	if res.StatusCode >= 300 {
		raw, _ := io.ReadAll(io.LimitReader(res.Body, 64<<10))
		var s struct{ Message string }
		if json.Unmarshal(raw, &s) != nil || s.Message == "" {
			s.Message = res.Status
		}
		return kubeError{res.StatusCode, s.Message}
	}
	_, err = io.Copy(w, res.Body)
	return err
}

// Exec runs a command of a pod in a terminal.
func (k *Kube) Exec(ctx context.Context, path string) (engines.Terminal, error) {
	hdr := http.Header{}
	if k.c.token != "" {
		hdr.Set("Authorization", "Bearer "+k.c.token)
	}
	ws, res, err := websocket.Dial(ctx, k.c.server+path, &websocket.DialOptions{HTTPClient: k.c.ws, HTTPHeader: hdr, Subprotocols: []string{"v4.channel.k8s.io"}})
	if err != nil {
		if res != nil && res.StatusCode >= 300 {
			return nil, refusedf("the cluster does not open a shell: %s", res.Status)
		}
		return nil, fmt.Errorf("open the shell: %w", err)
	}
	ws.SetReadLimit(-1)
	return &podTerminal{ws: ws, ctx: ctx}, nil
}

// podTerminal: the first byte of every message says what it is of: 0 typed, 1 and 2 printed,
// 3 how it ended, 4 the window's size.
type podTerminal struct {
	ws   *websocket.Conn
	ctx  context.Context
	rest []byte
}

func (t *podTerminal) Read(p []byte) (int, error) {
	for len(t.rest) == 0 {
		_, m, err := t.ws.Read(t.ctx)
		if err != nil {
			if websocket.CloseStatus(err) == websocket.StatusNormalClosure {
				err = io.EOF
			}
			return 0, err
		}
		if len(m) < 2 {
			continue
		}
		switch m[0] {
		case 1, 2:
			t.rest = m[1:]
		case 3:
			var s struct{ Status, Message string }
			if json.Unmarshal(m[1:], &s) == nil && s.Status != "Success" && s.Message != "" {
				t.rest = []byte("\r\n" + s.Message + "\r\n")
			}
		}
	}
	n := copy(p, t.rest)
	t.rest = t.rest[n:]
	return n, nil
}

func (t *podTerminal) Write(p []byte) (int, error) {
	if err := t.ws.Write(t.ctx, websocket.MessageBinary, bytes.Join([][]byte{{0}, p}, nil)); err != nil {
		return 0, err
	}
	return len(p), nil
}

func (t *podTerminal) Resize(cols, rows int) error {
	raw, _ := json.Marshal(map[string]int{"Width": cols, "Height": rows})
	return t.ws.Write(t.ctx, websocket.MessageBinary, append([]byte{4}, raw...))
}

func (t *podTerminal) Close() error { return t.ws.Close(websocket.StatusNormalClosure, "") }

// Unauthorized: the cluster does not know who asks.
func Unauthorized(err error) bool {
	var k kubeError
	return errors.As(err, &k) && k.code == http.StatusUnauthorized
}
