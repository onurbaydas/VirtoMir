// Package s3 is the little of S3 VirtoMir needs itself: signed requests (AWS Signature
// Version 4), uploading and downloading an object, buckets, and Object Lock, which keeps
// off-site copies from being deleted before their time (#85).
package s3

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/md5" //nolint:gosec // Content-MD5 is what S3 asks for on these calls
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/onurbaydas/virtomir/internal/webaddr"
)

// Client talks to one S3 endpoint.
type Client struct {
	Endpoint  string // https://s3.eu-central-1.amazonaws.com, https://minio.lan:9000
	Region    string // empty: read from an AWS endpoint, else us-east-1
	AccessKey string
	SecretKey string
	Token     string // a session token, for temporary credentials
	HTTP      *http.Client
	now       func() time.Time
}

const unsigned = "UNSIGNED-PAYLOAD"

func (c *Client) region() string {
	if c.Region != "" {
		return c.Region
	}
	u, err := url.Parse(c.Endpoint)
	if err == nil {
		// s3.<region>.amazonaws.com, s3-<region>.…, s3.<region>.wasabisys.com
		parts := strings.Split(u.Hostname(), ".")
		if len(parts) >= 4 && parts[0] == "s3" {
			return parts[1]
		}
	}
	return "us-east-1"
}

func mac(key []byte, s string) []byte {
	h := hmac.New(sha256.New, key)
	h.Write([]byte(s))
	return h.Sum(nil)
}

// escape is the encoding the signature wants: everything but unreserved characters.
func escape(s string, slash bool) string {
	var b strings.Builder
	for _, c := range []byte(s) {
		if c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || strings.IndexByte("-_.~", c) >= 0 || slash && c == '/' {
			b.WriteByte(c)
		} else {
			fmt.Fprintf(&b, "%%%02X", c)
		}
	}
	return b.String()
}

// Sign adds the signature headers for service ("s3", "ec2").
func (c *Client) Sign(req *http.Request, service, payloadHash string) {
	now := time.Now
	if c.now != nil {
		now = c.now
	}
	t := now().UTC()
	stamp, day := t.Format("20060102T150405Z"), t.Format("20060102")
	req.Header.Set("X-Amz-Date", stamp)
	if service == "s3" {
		req.Header.Set("X-Amz-Content-Sha256", payloadHash)
	}
	if c.Token != "" {
		req.Header.Set("X-Amz-Security-Token", c.Token)
	}
	signed := map[string]string{"host": req.URL.Host}
	for k, v := range req.Header {
		if k = strings.ToLower(k); strings.HasPrefix(k, "x-amz-") || k == "content-md5" || k == "content-type" {
			signed[k] = strings.TrimSpace(strings.Join(v, ","))
		}
	}
	names := slices.Sorted(maps.Keys(signed))
	var headers strings.Builder
	for _, n := range names {
		headers.WriteString(n + ":" + signed[n] + "\n")
	}
	q := req.URL.Query()
	var query []string
	for _, k := range slices.Sorted(maps.Keys(q)) {
		vs := slices.Clone(q[k])
		slices.Sort(vs)
		for _, v := range vs {
			query = append(query, escape(k, false)+"="+escape(v, false))
		}
	}
	req.URL.RawQuery = strings.Join(query, "&")
	path := escape(req.URL.Path, true)
	if path == "" {
		path = "/"
	}
	list := strings.Join(names, ";")
	canonical := strings.Join([]string{req.Method, path, req.URL.RawQuery, headers.String(), list, payloadHash}, "\n")
	scope := day + "/" + c.region() + "/" + service + "/aws4_request"
	sum := sha256.Sum256([]byte(canonical))
	key := mac(mac(mac(mac([]byte("AWS4"+c.SecretKey), day), c.region()), service), "aws4_request")
	sig := hex.EncodeToString(mac(key, "AWS4-HMAC-SHA256\n"+stamp+"\n"+scope+"\n"+hex.EncodeToString(sum[:])))
	req.Header.Set("Authorization", "AWS4-HMAC-SHA256 Credential="+c.AccessKey+"/"+scope+", SignedHeaders="+list+", Signature="+sig)
}

// Error is S3's refusal.
type Error struct {
	Status  int    `xml:"-"`
	Code    string `xml:"Code"`
	Message string `xml:"Message"`
}

func (e *Error) Error() string {
	if e.Message == "" {
		return fmt.Sprintf("the storage answered %d %s", e.Status, e.Code)
	}
	return "the storage answered: " + e.Message
}

// Is code the reason err was refused?
func Is(err error, codes ...string) bool {
	var e *Error
	return errors.As(err, &e) && slices.Contains(codes, e.Code)
}

// Do sends one request; path-style addresses work with every S3 server. body may be nil;
// the caller closes the answer.
func (c *Client) Do(ctx context.Context, method, bucket, key string, q url.Values, header http.Header, body io.Reader, size int64) (*http.Response, error) {
	base := strings.TrimRight(c.Endpoint, "/")
	if webaddr.Base(base) != nil {
		return nil, fmt.Errorf("%q is not a storage address", c.Endpoint)
	}
	u, err := url.Parse(base)
	if err != nil {
		return nil, fmt.Errorf("%q is not a storage address", c.Endpoint)
	}
	u.Path = "/" + bucket
	if key != "" {
		u.Path += "/" + strings.TrimLeft(key, "/")
	}
	u.RawPath = escape(u.Path, true)
	u.RawQuery = q.Encode()
	hash := unsigned
	if b, ok := body.(*bytes.Reader); ok || body == nil {
		h := sha256.New()
		if ok {
			_, _ = b.WriteTo(h)
			_, _ = b.Seek(0, io.SeekStart)
		}
		hash = hex.EncodeToString(h.Sum(nil))
	}
	req, err := http.NewRequestWithContext(ctx, method, u.String(), body)
	if err != nil {
		return nil, err
	}
	if size >= 0 && body != nil {
		req.ContentLength = size
	}
	for k, v := range header {
		req.Header[k] = v
	}
	c.Sign(req, "s3", hash)
	client := c.HTTP
	if client == nil {
		client = http.DefaultClient
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode >= 300 {
		defer resp.Body.Close()
		raw, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
		e := &Error{Status: resp.StatusCode, Code: http.StatusText(resp.StatusCode)}
		_ = xml.Unmarshal(raw, e)
		return nil, e
	}
	return resp, nil
}

func (c *Client) call(ctx context.Context, method, bucket, key string, q url.Values, in []byte, out any) error {
	h := http.Header{}
	var body io.Reader
	if in != nil {
		sum := md5.Sum(in) //nolint:gosec // see the import
		h.Set("Content-Md5", base64.StdEncoding.EncodeToString(sum[:]))
		body = bytes.NewReader(in)
	}
	resp, err := c.Do(ctx, method, bucket, key, q, h, body, int64(len(in)))
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if out == nil {
		_, err = io.Copy(io.Discard, resp.Body)
		return err
	}
	return xml.NewDecoder(resp.Body).Decode(out)
}

// PutSmall stores a small object.
func (c *Client) PutSmall(ctx context.Context, bucket, key string, data []byte) error {
	return c.call(ctx, http.MethodPut, bucket, key, nil, data, nil)
}

// Get opens an object.
func (c *Client) Get(ctx context.Context, bucket, key string) (io.ReadCloser, int64, error) {
	resp, err := c.Do(ctx, http.MethodGet, bucket, key, nil, nil, nil, 0)
	if err != nil {
		return nil, 0, err
	}
	return resp.Body, resp.ContentLength, nil
}

// Delete removes an object.
func (c *Client) Delete(ctx context.Context, bucket, key string) error {
	return c.call(ctx, http.MethodDelete, bucket, key, nil, nil, nil)
}

// PartSize is how much of an object is sent, and held in memory, at a time.
const PartSize = 64 << 20

// Put uploads size bytes of r in parts, so objects of any size work (up to 640 GB).
func (c *Client) Put(ctx context.Context, bucket, key string, r io.Reader, size int64, report func(done int64)) error {
	var up struct {
		ID string `xml:"UploadId"`
	}
	if err := c.call(ctx, http.MethodPost, bucket, key, url.Values{"uploads": {""}}, []byte{}, &up); err != nil {
		return err
	}
	abort := func(err error) error {
		stop, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
		defer cancel()
		_ = c.call(stop, http.MethodDelete, bucket, key, url.Values{"uploadId": {up.ID}}, nil, nil)
		return err
	}
	type part struct {
		PartNumber int
		ETag       string
	}
	var parts []part
	buf := make([]byte, max(int64(PartSize), size/9000+1))
	for done, n := int64(0), 1; done < size || n == 1; n++ {
		got, err := io.ReadFull(r, buf[:min(int64(len(buf)), max(size-done, 0))])
		if err != nil && !(errors.Is(err, io.EOF) && size == 0) {
			return abort(fmt.Errorf("the source ended early: %w", err))
		}
		q := url.Values{"partNumber": {fmt.Sprint(n)}, "uploadId": {up.ID}}
		var resp *http.Response
		for try := 0; ; try++ {
			resp, err = c.Do(ctx, http.MethodPut, bucket, key, q, nil, bytes.NewReader(buf[:got]), int64(got))
			if err == nil || try == 4 || ctx.Err() != nil {
				break
			}
			select {
			case <-ctx.Done():
			case <-time.After(time.Duration(1<<try) * time.Second):
			}
		}
		if err != nil {
			return abort(err)
		}
		_ = resp.Body.Close()
		parts = append(parts, part{n, resp.Header.Get("ETag")})
		done += int64(got)
		if report != nil {
			report(done)
		}
	}
	in, err := xml.Marshal(struct {
		XMLName xml.Name `xml:"CompleteMultipartUpload"`
		Part    []part
	}{Part: parts})
	if err != nil {
		return abort(err)
	}
	var fin struct {
		XMLName xml.Name
		Code    string
		Message string
	}
	if err := c.call(ctx, http.MethodPost, bucket, key, url.Values{"uploadId": {up.ID}}, in, &fin); err != nil {
		return abort(err)
	}
	if fin.XMLName.Local == "Error" { // S3 may answer 200 and still fail
		return &Error{Status: 200, Code: fin.Code, Message: fin.Message}
	}
	return nil
}

// CreateBucket makes a bucket, with Object Lock when lock is set (it cannot be added later
// on every server).
func (c *Client) CreateBucket(ctx context.Context, bucket string, lock bool) error {
	h := http.Header{}
	if lock {
		h.Set("X-Amz-Bucket-Object-Lock-Enabled", "true")
	}
	var in []byte
	if r := c.region(); r != "us-east-1" {
		in = []byte(`<CreateBucketConfiguration xmlns="http://s3.amazonaws.com/doc/2006-03-01/"><LocationConstraint>` + r + `</LocationConstraint></CreateBucketConfiguration>`)
	}
	resp, err := c.Do(ctx, http.MethodPut, bucket, "", nil, h, bytes.NewReader(in), int64(len(in)))
	if err != nil {
		return err
	}
	return resp.Body.Close()
}

// DeleteBucket removes an empty bucket.
func (c *Client) DeleteBucket(ctx context.Context, bucket string) error {
	return c.call(ctx, http.MethodDelete, bucket, "", nil, nil, nil)
}

// Bucket is one bucket of the account.
type Bucket struct {
	Name    string    `xml:"Name" json:"name"`
	Created time.Time `xml:"CreationDate" json:"created"`
}

// Buckets lists the account's buckets.
func (c *Client) Buckets(ctx context.Context) ([]Bucket, error) {
	var a struct {
		Buckets []Bucket `xml:"Buckets>Bucket"`
	}
	err := c.call(ctx, http.MethodGet, "", "", nil, nil, &a)
	return a.Buckets, err
}

// Object is one stored object.
type Object struct {
	Key  string    `xml:"Key"`
	Size int64     `xml:"Size"`
	Time time.Time `xml:"LastModified"`
}

// List calls each for every object under prefix.
func (c *Client) List(ctx context.Context, bucket, prefix string, each func(Object) error) error {
	next := ""
	for {
		q := url.Values{"list-type": {"2"}, "prefix": {prefix}}
		if next != "" {
			q.Set("continuation-token", next)
		}
		var a struct {
			Contents              []Object
			IsTruncated           bool
			NextContinuationToken string
		}
		if err := c.call(ctx, http.MethodGet, bucket, "", q, nil, &a); err != nil {
			return err
		}
		for _, o := range a.Contents {
			if err := each(o); err != nil {
				return err
			}
		}
		if !a.IsTruncated || a.NextContinuationToken == "" {
			return nil
		}
		next = a.NextContinuationToken
	}
}

// LockEnabled reports whether the bucket keeps locked objects.
func (c *Client) LockEnabled(ctx context.Context, bucket string) (bool, error) {
	var a struct {
		ObjectLockEnabled string
	}
	err := c.call(ctx, http.MethodGet, bucket, "", url.Values{"object-lock": {""}}, nil, &a)
	if Is(err, "ObjectLockConfigurationNotFoundError", "NoSuchObjectLockConfiguration", "Not Found", "NotImplemented") {
		return false, nil
	}
	return a.ObjectLockEnabled == "Enabled", err
}

// Lock keeps every object under prefix that skip does not name from being deleted or
// overwritten until the given time. In compliance mode nobody can shorten that, not even the
// account's owner; in governance mode people with a special permission can.
func (c *Client) Lock(ctx context.Context, bucket, prefix string, until time.Time, compliance bool, skip func(key string) bool) (int, error) {
	mode := "GOVERNANCE"
	if compliance {
		mode = "COMPLIANCE"
	}
	in := []byte("<Retention><Mode>" + mode + "</Mode><RetainUntilDate>" + until.UTC().Format(time.RFC3339) + "</RetainUntilDate></Retention>")
	ctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	keys := make(chan string)
	var wg sync.WaitGroup
	for range 16 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for k := range keys {
				err := c.call(ctx, http.MethodPut, bucket, k, url.Values{"retention": {""}}, in, nil)
				if err != nil && !Is(err, "NoSuchKey") {
					cancel(fmt.Errorf("lock %s: %w", k, err))
				}
			}
		}()
	}
	n := 0
	err := c.List(ctx, bucket, prefix, func(o Object) error {
		if skip != nil && skip(o.Key) {
			return nil
		}
		select {
		case keys <- o.Key:
			n++
			return nil
		case <-ctx.Done():
			return context.Cause(ctx)
		}
	})
	close(keys)
	wg.Wait()
	if cause := context.Cause(ctx); cause != nil {
		return n, cause
	}
	return n, err
}

// ClusterToken is how an EKS cluster is signed in to: a signed question to AWS, "who am I",
// which the cluster asks itself. It is good for 15 minutes.
func (c *Client) ClusterToken(cluster, domain string) string {
	now := time.Now
	if c.now != nil {
		now = c.now
	}
	t := now().UTC()
	stamp, day := t.Format("20060102T150405Z"), t.Format("20060102")
	host := "sts." + c.region() + "." + domain
	scope := day + "/" + c.region() + "/sts/aws4_request"
	q := [][2]string{{"Action", "GetCallerIdentity"}, {"Version", "2011-06-15"}, {"X-Amz-Algorithm", "AWS4-HMAC-SHA256"}, {"X-Amz-Credential", c.AccessKey + "/" + scope},
		{"X-Amz-Date", stamp}, {"X-Amz-Expires", "60"}}
	if c.Token != "" {
		q = append(q, [2]string{"X-Amz-Security-Token", c.Token})
	}
	q = append(q, [2]string{"X-Amz-SignedHeaders", "host;x-k8s-aws-id"}) // in the order of their names
	parts := make([]string, len(q))
	for i, p := range q {
		parts[i] = escape(p[0], false) + "=" + escape(p[1], false)
	}
	query := strings.Join(parts, "&")
	empty := sha256.Sum256(nil)
	canonical := "GET\n/\n" + query + "\nhost:" + host + "\nx-k8s-aws-id:" + cluster + "\n\nhost;x-k8s-aws-id\n" + hex.EncodeToString(empty[:])
	sum := sha256.Sum256([]byte(canonical))
	key := mac(mac(mac(mac([]byte("AWS4"+c.SecretKey), day), c.region()), "sts"), "aws4_request")
	sig := hex.EncodeToString(mac(key, "AWS4-HMAC-SHA256\n"+stamp+"\n"+scope+"\n"+hex.EncodeToString(sum[:])))
	return "k8s-aws-v1." + base64.RawURLEncoding.EncodeToString([]byte("https://"+host+"/?"+query+"&X-Amz-Signature="+sig))
}
