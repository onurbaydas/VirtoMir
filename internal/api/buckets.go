package api

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"time"

	"github.com/onurbaydas/virtomir/internal/auth"
	"github.com/onurbaydas/virtomir/internal/objstore"
	"github.com/onurbaydas/virtomir/internal/project"
	"github.com/onurbaydas/virtomir/internal/sharedstore"
)

// S3 buckets for projects (#63), on the object storage the admin named once for all members.

func (s *Server) bucketRoutes(mux *routeMux) {
	mux.HandleFunc("GET /api/v1/s3/endpoint", s.getEndpoint)
	mux.HandleFunc("PUT /api/v1/s3/endpoint", s.putEndpoint)
	mux.HandleFunc("DELETE /api/v1/s3/endpoint", s.deleteEndpoint)
	mux.HandleFunc("GET /api/v1/s3/buckets", s.listBuckets)
	mux.HandleFunc("POST /api/v1/s3/buckets", s.createBucket)
	mux.HandleFunc("PUT /api/v1/s3/buckets/{name}", s.updateBucket)
	mux.HandleFunc("DELETE /api/v1/s3/buckets/{name}", s.deleteBucket)
	mux.HandleFunc("GET /api/v1/s3/buckets/{name}/key", s.bucketKey)
	mux.HandleFunc("GET /api/v1/s3/buckets/{name}/usage", s.bucketUsage)
	mux.HandleFunc("PUT /api/v1/cluster/peer/s3", s.peerBuckets)
}

// EndpointView is the object storage without its secret.
type EndpointView struct {
	objstore.Endpoint
	Set bool `json:"set"`
}

// BucketView is a bucket without its secret.
type BucketView struct {
	objstore.Bucket
	URL    string `json:"url"`
	HasKey bool   `json:"hasKey"`
}

type sharedBuckets struct {
	Endpoints *sharedstore.Shared[objstore.Endpoint] `json:"endpoints"`
	Buckets   *sharedstore.Shared[objstore.Bucket]   `json:"buckets"`
}

func (s *Server) noBuckets(w http.ResponseWriter) bool {
	return s.absent(w, s.buckets == nil, "S3 buckets")
}

func (s *Server) sharedBuckets() sharedBuckets {
	if s.buckets == nil {
		return sharedBuckets{}
	}
	return sharedBuckets{sharedOf(s.buckets.Endpoints), sharedOf(s.buckets.Buckets)}
}

func (s *Server) adoptBuckets(from string, b sharedBuckets) {
	if s.buckets != nil {
		adoptShared(s, "object storage", from, s.buckets.Endpoints, b.Endpoints)
		adoptShared(s, "S3 buckets", from, s.buckets.Buckets, b.Buckets)
	}
}

// peerBuckets takes over the lists of a member that has just changed them.
func (s *Server) peerBuckets(w http.ResponseWriter, r *http.Request) {
	if s.notPeer(w, r) || s.noBuckets(w) {
		return
	}
	var b sharedBuckets
	if !s.decode(w, r, &b) {
		return
	}
	s.adoptBuckets("another member", b)
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) sendBuckets(ctx context.Context) {
	if s.cluster == nil || !s.cluster.Clustered() {
		return
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancel()
	members, _ := s.cluster.Members()
	for _, n := range members {
		if n.ID == s.cluster.SelfID() {
			continue
		}
		if err := s.peer(n).Call(ctx, http.MethodPut, "/api/v1/cluster/peer/s3", s.sharedBuckets(), nil); err != nil {
			s.log.Warn("S3 buckets not copied to a member; it takes them over later", "member", n.Name, "err", err)
		}
	}
}

func (s *Server) getEndpoint(w http.ResponseWriter, _ *http.Request) {
	if s.noBuckets(w) {
		return
	}
	e, ok := s.buckets.Endpoint()
	e.SecretKey = ""
	s.writeJSON(w, http.StatusOK, EndpointView{e, ok})
}

func (s *Server) putEndpoint(w http.ResponseWriter, r *http.Request) {
	var e objstore.Endpoint
	if s.noBuckets(w) || !s.decode(w, r, &e) {
		return
	}
	old, had := s.buckets.Endpoint()
	if e.SecretKey == "" && had && e.AccessKey == old.AccessKey && e.URL == old.URL {
		e.SecretKey = old.SecretKey // unchanged; never sent to another address
	}
	if had && (e.URL != old.URL || e.Kind != old.Kind) && len(s.buckets.Buckets.List()) > 0 {
		s.writeError(w, fmt.Errorf("%w: there are buckets on %s; delete them before another storage takes over", objstore.ErrInvalid, old.URL))
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
	defer cancel()
	if err := e.Check(ctx); err != nil {
		s.writeJSON(w, http.StatusUnprocessableEntity, map[string]string{"error": err.Error()})
		return
	}
	save := s.buckets.Endpoints.Create
	if had {
		save = s.buckets.Endpoints.Update
	}
	if err := save(e); err != nil {
		s.writeError(w, err)
		return
	}
	s.sendBuckets(r.Context())
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) deleteEndpoint(w http.ResponseWriter, r *http.Request) {
	if s.noBuckets(w) {
		return
	}
	if len(s.buckets.Buckets.List()) > 0 {
		s.writeJSON(w, http.StatusConflict, map[string]string{"error": "there are still buckets on it"})
		return
	}
	if err := s.buckets.Endpoints.Delete("endpoint"); err != nil {
		s.writeError(w, err)
		return
	}
	s.sendBuckets(r.Context())
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) bucketView(b objstore.Bucket) BucketView {
	e, _ := s.buckets.Endpoint()
	v := BucketView{Bucket: b, URL: e.URL, HasKey: b.SecretKey != ""}
	v.AccessKey, v.SecretKey = "", ""
	return v
}

// listBuckets shows admins every bucket and others those of their projects.
func (s *Server) listBuckets(w http.ResponseWriter, r *http.Request) {
	if s.noBuckets(w) {
		return
	}
	id := identity(r)
	var mine []project.Project
	if s.projects != nil {
		mine = s.projects.ProjectsFor(id.Name, s.groupsOf(id.Name))
	}
	out := []BucketView{}
	for _, b := range s.buckets.Buckets.List() {
		if id.Role >= auth.Admin || slices.ContainsFunc(mine, func(p project.Project) bool { return p.ID == b.Project }) {
			out = append(out, s.bucketView(b))
		}
	}
	e, set := s.buckets.Endpoint()
	s.writeJSON(w, http.StatusOK, map[string]any{"buckets": out, "set": set, "kind": e.Kind})
}

func (s *Server) createBucket(w http.ResponseWriter, r *http.Request) {
	var b objstore.Bucket
	if s.noBuckets(w) || !s.decode(w, r, &b) {
		return
	}
	if s.projects == nil {
		s.absent(w, true, "projects")
		return
	}
	if _, ok := s.projects.Get(b.Project); !ok && b.Project != "" {
		s.writeError(w, fmt.Errorf("%w: no project %s", objstore.ErrInvalid, b.Project))
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), time.Minute)
	defer cancel()
	b, err := s.buckets.Create(ctx, b)
	if err != nil {
		s.writeError(w, err)
		return
	}
	s.sendBuckets(r.Context())
	s.writeJSON(w, http.StatusCreated, s.bucketView(b))
}

func (s *Server) updateBucket(w http.ResponseWriter, r *http.Request) {
	var body struct {
		QuotaGiB uint64 `json:"quotaGiB"`
	}
	if s.noBuckets(w) || !s.decode(w, r, &body) {
		return
	}
	b, err := s.buckets.SetQuota(r.Context(), r.PathValue("name"), body.QuotaGiB)
	if err != nil {
		s.writeError(w, err)
		return
	}
	s.sendBuckets(r.Context())
	s.writeJSON(w, http.StatusOK, s.bucketView(b))
}

func (s *Server) deleteBucket(w http.ResponseWriter, r *http.Request) {
	if s.noBuckets(w) {
		return
	}
	if err := s.buckets.Delete(r.Context(), r.PathValue("name")); err != nil {
		s.writeError(w, err)
		return
	}
	s.sendBuckets(r.Context())
	w.WriteHeader(http.StatusNoContent)
}

// myBucket is a bucket the caller may use: admins, and the operators of its project.
func (s *Server) myBucket(w http.ResponseWriter, r *http.Request) (objstore.Bucket, bool) {
	if s.noBuckets(w) {
		return objstore.Bucket{}, false
	}
	id := identity(r)
	b, ok := s.buckets.Buckets.Get(r.PathValue("name"))
	if !ok || id.Role < auth.Admin && (s.projects == nil || id.Scope != nil || !s.projectOperator(b.Project, id.Name, id.Role)) {
		s.writeJSON(w, http.StatusNotFound, map[string]string{"error": "no bucket " + r.PathValue("name")})
		return b, false
	}
	return b, true
}

func (s *Server) bucketKey(w http.ResponseWriter, r *http.Request) {
	b, ok := s.myBucket(w, r)
	if !ok {
		return
	}
	if b.SecretKey == "" {
		s.writeJSON(w, http.StatusConflict, map[string]string{"error": "VirtoMir cannot make keys on this server; make one there"})
		return
	}
	e, _ := s.buckets.Endpoint()
	w.Header().Set("Cache-Control", "no-store")
	s.writeJSON(w, http.StatusOK, map[string]string{"endpoint": e.URL, "region": e.Region, "bucket": b.Name, "accessKey": b.AccessKey, "secretKey": b.SecretKey})
}

func (s *Server) bucketUsage(w http.ResponseWriter, r *http.Request) {
	b, ok := s.myBucket(w, r)
	if !ok {
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 20*time.Second)
	defer cancel()
	size, n, more, err := s.buckets.Usage(ctx, b, 100_000)
	if err != nil {
		s.writeError(w, err)
		return
	}
	s.writeJSON(w, http.StatusOK, map[string]any{"bytes": size, "objects": n, "more": more})
}
