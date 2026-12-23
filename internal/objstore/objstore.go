// Package objstore gives projects S3 buckets (#63) on the object storage the admin named:
// Ceph's gateway (RGW), MinIO or any other S3 server. Where the server can be administered,
// each bucket gets a user and key of its own that reach nothing else, and a size limit.
package objstore

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base32"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/secure-io/sio-go"
	"golang.org/x/crypto/argon2"
	"golang.org/x/crypto/chacha20poly1305"

	"github.com/onurbaydas/virtomir/internal/s3"
	"github.com/onurbaydas/virtomir/internal/sharedstore"
	"github.com/onurbaydas/virtomir/internal/webaddr"
)

// ErrInvalid is a request that cannot work.
var ErrInvalid = errors.New("invalid")

func invalidf(format string, a ...any) error {
	return fmt.Errorf("%w: "+format, append([]any{ErrInvalid}, a...)...)
}

// Kinds of servers.
const (
	RGW   = "rgw"
	MinIO = "minio"
	Plain = "s3"
)

// Endpoint is the object storage buckets are made on; there is one.
type Endpoint struct {
	Kind      string `json:"kind"`
	URL       string `json:"url"`
	Region    string `json:"region,omitempty"`
	AccessKey string `json:"accessKey"`
	SecretKey string `json:"secretKey,omitempty"` // never shown
}

// Key and Label make it an item of a shared store.
func (Endpoint) Key() string   { return "endpoint" }
func (Endpoint) Label() string { return "endpoint" }

// Bucket belongs to a project. Without a key of its own, the server's keys are made there.
type Bucket struct {
	Name      string    `json:"name"`
	Project   string    `json:"project"`
	QuotaGiB  uint64    `json:"quotaGiB,omitempty"`
	Locked    bool      `json:"locked,omitempty"` // Object Lock is on
	User      string    `json:"user,omitempty"`
	AccessKey string    `json:"accessKey,omitempty"`
	SecretKey string    `json:"secretKey,omitempty"`
	Created   time.Time `json:"created"`
}

// Key and Label make it an item of a shared store.
func (b Bucket) Key() string   { return b.Name }
func (b Bucket) Label() string { return b.Name }

// Store is the endpoint and its buckets, the same on every member.
type Store struct {
	Endpoints *sharedstore.Store[Endpoint]
	Buckets   *sharedstore.Store[Bucket]
}

// Endpoint returns the storage, if one is set up.
func (s *Store) Endpoint() (Endpoint, bool) { return s.Endpoints.Get("endpoint") }

func (e Endpoint) client() *s3.Client {
	return &s3.Client{Endpoint: strings.TrimRight(e.URL, "/"), Region: e.Region, AccessKey: e.AccessKey, SecretKey: e.SecretKey,
		HTTP: &http.Client{Timeout: time.Minute}}
}

// Check signs in and, where the server can be administered, asks it for something only an
// administrator may.
func (e Endpoint) Check(ctx context.Context) error {
	u, err := url.Parse(e.URL)
	if err != nil || u.Host == "" || (u.Scheme != "https" && u.Scheme != "http") || u.User != nil {
		return invalidf("the address is like https://s3.example.com or http://10.0.0.5:9000")
	}
	if e.AccessKey == "" || e.SecretKey == "" {
		return invalidf("give the access key and its secret")
	}
	if _, err := e.client().Buckets(ctx); err != nil {
		return fmt.Errorf("the storage refused the sign-in: %w", err)
	}
	switch e.Kind {
	case Plain:
		return nil
	case RGW:
		var v any
		err = e.rgw(ctx, http.MethodGet, "user", url.Values{"list": {""}, "max-entries": {"1"}}, &v)
		if err != nil {
			err = fmt.Errorf("this key cannot manage users (radosgw-admin caps add --uid=… --caps=\"users=*;buckets=*\"): %w", err)
		}
	case MinIO:
		err = e.minio(ctx, http.MethodGet, "list-users", nil, nil)
		if err != nil {
			err = fmt.Errorf("this key cannot manage users; use MinIO's root key or one with the consoleAdmin policy: %w", err)
		}
	default:
		return invalidf("the kind is rgw, minio or s3")
	}
	return err
}

var bucketRE = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{1,61}[a-z0-9]$`)

func randomKey(n int) string {
	b := make([]byte, n)
	_, _ = rand.Read(b)
	return base32.StdEncoding.WithPadding(base32.NoPadding).EncodeToString(b)
}

// Create makes a bucket with a key of its own.
func (s *Store) Create(ctx context.Context, b Bucket) (Bucket, error) {
	e, ok := s.Endpoint()
	switch {
	case !ok:
		return b, invalidf("set up the object storage first")
	case !bucketRE.MatchString(b.Name):
		return b, invalidf("a bucket's name is 3 to 63 lower-case letters, digits and dashes")
	case b.Project == "":
		return b, invalidf("choose the project the bucket is for")
	case b.QuotaGiB > 0 && e.Kind == Plain:
		return b, invalidf("this server has no size limits VirtoMir can set")
	}
	if _, ok := s.Buckets.Get(b.Name); ok {
		return b, fmt.Errorf("%w: a bucket %s exists already", sharedstore.ErrExists, b.Name)
	}
	b.Created, b.User, b.AccessKey, b.SecretKey = time.Now().UTC(), "", "", ""
	var undo []func()
	fail := func(err error) (Bucket, error) {
		for i := len(undo) - 1; i >= 0; i-- {
			undo[i]()
		}
		return b, err
	}
	owner := e
	if e.Kind == RGW { // the bucket belongs to the user who makes it
		b.User = "virtomir-" + b.Name
		var u struct {
			Keys []struct {
				Access string `json:"access_key"`
				Secret string `json:"secret_key"`
			} `json:"keys"`
		}
		if err := e.rgw(ctx, http.MethodPut, "user", url.Values{"uid": {b.User}, "display-name": {"VirtoMir " + b.Name}, "max-buckets": {"1"}}, &u); err != nil {
			return fail(fmt.Errorf("make the bucket's user: %w", err))
		}
		undo = append(undo, func() {
			_ = e.rgw(context.WithoutCancel(ctx), http.MethodDelete, "user", url.Values{"uid": {b.User}}, nil)
		})
		if len(u.Keys) == 0 {
			return fail(errors.New("the storage made a user without a key"))
		}
		b.AccessKey, b.SecretKey = u.Keys[0].Access, u.Keys[0].Secret
		owner.AccessKey, owner.SecretKey = b.AccessKey, b.SecretKey
	}
	c := owner.client()
	if err := c.CreateBucket(ctx, b.Name, b.Locked); err != nil {
		return fail(err)
	}
	undo = append(undo, func() { _ = c.DeleteBucket(context.WithoutCancel(ctx), b.Name) })
	if e.Kind == MinIO {
		b.User, b.SecretKey = randomKey(12), randomKey(25)
		b.AccessKey = b.User
		if err := e.minioUser(ctx, b); err != nil {
			undo = append(undo, func() { e.dropMinioUser(context.WithoutCancel(ctx), b) })
			return fail(err)
		}
		undo = append(undo, func() { e.dropMinioUser(context.WithoutCancel(ctx), b) })
	}
	if err := e.quota(ctx, b); err != nil {
		return fail(fmt.Errorf("limit the bucket's size: %w", err))
	}
	if err := s.Buckets.Create(b); err != nil {
		return fail(err)
	}
	return b, nil
}

// SetQuota changes a bucket's size limit (0 = none).
func (s *Store) SetQuota(ctx context.Context, name string, gib uint64) (Bucket, error) {
	b, ok := s.Buckets.Get(name)
	e, set := s.Endpoint()
	if !ok || !set {
		return b, fmt.Errorf("%w: no bucket %s", sharedstore.ErrNotFound, name)
	}
	if e.Kind == Plain {
		return b, invalidf("this server has no size limits VirtoMir can set")
	}
	b.QuotaGiB = gib
	if err := e.quota(ctx, b); err != nil {
		return b, err
	}
	return b, s.Buckets.Update(b)
}

// Delete removes an empty bucket with its user; the server refuses one with objects.
func (s *Store) Delete(ctx context.Context, name string) error {
	b, ok := s.Buckets.Get(name)
	e, set := s.Endpoint()
	if !ok || !set {
		return fmt.Errorf("%w: no bucket %s", sharedstore.ErrNotFound, name)
	}
	owner := e
	if e.Kind == RGW && b.AccessKey != "" {
		owner.AccessKey, owner.SecretKey = b.AccessKey, b.SecretKey
	}
	if err := owner.client().DeleteBucket(ctx, name); err != nil && !s3.Is(err, "NoSuchBucket") {
		if s3.Is(err, "BucketNotEmpty") {
			return invalidf("%s still has objects in it; delete those first", name)
		}
		return err
	}
	switch {
	case b.User == "":
	case e.Kind == RGW:
		if err := e.rgw(ctx, http.MethodDelete, "user", url.Values{"uid": {b.User}}, nil); err != nil && !s3.Is(err, "NoSuchUser") {
			return err
		}
	case e.Kind == MinIO:
		e.dropMinioUser(ctx, b)
	}
	return s.Buckets.Delete(name)
}

// Usage is what a bucket holds, counted by listing it (at most max objects).
func (s *Store) Usage(ctx context.Context, b Bucket, max int) (bytes, objects int64, more bool, err error) {
	e, ok := s.Endpoint()
	if !ok {
		return 0, 0, false, invalidf("set up the object storage first")
	}
	if e.Kind == RGW && b.AccessKey != "" {
		e.AccessKey, e.SecretKey = b.AccessKey, b.SecretKey
	}
	enough := errors.New("enough")
	err = e.client().List(ctx, b.Name, "", func(o s3.Object) error {
		if objects >= int64(max) {
			return enough
		}
		bytes += o.Size
		objects++
		return nil
	})
	if errors.Is(err, enough) {
		return bytes, objects, true, nil
	}
	return bytes, objects, false, err
}

func (e Endpoint) quota(ctx context.Context, b Bucket) error {
	switch e.Kind {
	case RGW:
		q := url.Values{"quota": {""}, "uid": {b.User}, "quota-type": {"user"}, "enabled": {strconv.FormatBool(b.QuotaGiB > 0)}, "max-objects": {"-1"}}
		if b.QuotaGiB > 0 {
			q.Set("max-size-kb", strconv.FormatUint(b.QuotaGiB<<20, 10))
		}
		return e.rgw(ctx, http.MethodPut, "user", q, nil)
	case MinIO:
		if b.QuotaGiB == 0 && time.Since(b.Created) < time.Minute {
			return nil // a new bucket has none
		}
		body, _ := json.Marshal(map[string]any{"quota": b.QuotaGiB << 30, "quotatype": "hard"})
		return e.minio(ctx, http.MethodPut, "set-bucket-quota", url.Values{"bucket": {b.Name}}, body)
	}
	return nil
}

// rgw calls the gateway's admin API, which takes the same signatures as S3.
func (e Endpoint) rgw(ctx context.Context, method, what string, q url.Values, out any) error {
	q.Set("format", "json")
	return e.admin(ctx, method, "/admin/"+what, q, nil, out)
}

func (e Endpoint) admin(ctx context.Context, method, path string, q url.Values, body []byte, out any) error {
	base := strings.TrimRight(e.URL, "/")
	if err := webaddr.Base(base); err != nil {
		return err
	}
	u, err := url.Parse(base + path)
	if err != nil {
		return err
	}
	u.RawQuery = q.Encode()
	req, err := http.NewRequestWithContext(ctx, method, u.String(), bytes.NewReader(body))
	if err != nil {
		return err
	}
	if len(body) > 0 {
		req.Header.Set("Content-Type", "application/octet-stream") // MinIO insists
	}
	sum := sha256.Sum256(body)
	c := e.client()
	c.Sign(req, "s3", hex.EncodeToString(sum[:]))
	resp, err := c.HTTP.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return err
	}
	if resp.StatusCode >= 300 {
		x := &s3.Error{Status: resp.StatusCode, Code: http.StatusText(resp.StatusCode)}
		_ = json.Unmarshal(raw, x)
		return x
	}
	if out == nil || len(bytes.TrimSpace(raw)) == 0 {
		return nil
	}
	return json.Unmarshal(raw, out)
}

// minioSealed encrypts the body, for the calls that take secrets.
func (e Endpoint) minioSealed(ctx context.Context, method, what string, q url.Values, body []byte) error {
	sealed, err := sealMinio(e.SecretKey, body)
	if err != nil {
		return err
	}
	return e.minio(ctx, method, what, q, sealed)
}

func (e Endpoint) minio(ctx context.Context, method, what string, q url.Values, body []byte) error {
	return e.admin(ctx, method, "/minio/admin/v3/"+what, q, body, nil)
}

func (e Endpoint) minioUser(ctx context.Context, b Bucket) error {
	user, _ := json.Marshal(map[string]string{"secretKey": b.SecretKey, "status": "enabled"})
	if err := e.minioSealed(ctx, http.MethodPut, "add-user", url.Values{"accessKey": {b.User}}, user); err != nil {
		return fmt.Errorf("make the bucket's user: %w", err)
	}
	policy, _ := json.Marshal(map[string]any{"Version": "2012-10-17", "Statement": []map[string]any{
		{"Effect": "Allow", "Action": []string{"s3:*"}, "Resource": []string{"arn:aws:s3:::" + b.Name, "arn:aws:s3:::" + b.Name + "/*"}},
		{"Effect": "Deny", "Action": []string{"s3:DeleteBucket", "s3:ForceDeleteBucket"}, "Resource": []string{"arn:aws:s3:::" + b.Name}},
	}})
	if err := e.minio(ctx, http.MethodPut, "add-canned-policy", url.Values{"name": {"virtomir-" + b.Name}}, policy); err != nil {
		return fmt.Errorf("make the bucket's policy: %w", err)
	}
	attach, _ := json.Marshal(map[string]any{"policies": []string{"virtomir-" + b.Name}, "user": b.User})
	if err := e.minioSealed(ctx, http.MethodPost, "idp/builtin/policy/attach", nil, attach); err != nil {
		return fmt.Errorf("give the user its bucket: %w", err)
	}
	return nil
}

func (e Endpoint) dropMinioUser(ctx context.Context, b Bucket) {
	_ = e.minio(ctx, http.MethodDelete, "remove-user", url.Values{"accessKey": {b.User}}, nil)
	_ = e.minio(ctx, http.MethodDelete, "remove-canned-policy", url.Values{"name": {"virtomir-" + b.Name}}, nil)
}

// sealMinio encrypts a request body as MinIO's admin API takes secrets: a key made from the
// admin's own secret (Argon2id), then ChaCha20-Poly1305 in fragments:
// salt (32) | 0x01 | nonce (8) | ciphertext.
func sealMinio(secret string, data []byte) ([]byte, error) {
	salt := make([]byte, 32)
	if _, err := rand.Read(salt); err != nil {
		return nil, err
	}
	aead, err := chacha20poly1305.New(argon2.IDKey([]byte(secret), salt, 1, 64*1024, 4, 32))
	if err != nil {
		return nil, err
	}
	stream := sio.NewStream(aead, sio.BufSize)
	nonce := make([]byte, stream.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return nil, err
	}
	var out bytes.Buffer
	out.Write(salt)
	out.WriteByte(1)
	out.Write(nonce)
	w := stream.EncryptWriter(&out, nonce, nil)
	if _, err := w.Write(data); err != nil {
		return nil, err
	}
	if err := w.Close(); err != nil {
		return nil, err
	}
	return out.Bytes(), nil
}
