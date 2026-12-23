package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/onurbaydas/virtomir/internal/atomicfile"
	"github.com/onurbaydas/virtomir/internal/webaddr"
)

// Is this host able to do its work? GET /readyz answers it for uptime checks and load
// balancers; the heartbeat tells an outside service once a minute, so a dead host is noticed
// even where nothing can reach it.

// readyFor is how long an answer is reused: /readyz needs no sign-in, so asking it often
// must not cost anything.
const readyFor = 2 * time.Second

// Readiness is the answer of /readyz. It says which part failed, never why: anyone may read it.
type Readiness struct {
	Ready  bool            `json:"ready"`
	Checks map[string]bool `json:"checks"`
}

type readyCache struct {
	mu  sync.Mutex
	at  time.Time
	res Readiness
}

func (s *Server) readyz(w http.ResponseWriter, _ *http.Request) {
	res := s.readiness()
	code := http.StatusOK
	if !res.Ready {
		code = http.StatusServiceUnavailable
	}
	w.Header().Set("Cache-Control", "no-store")
	s.writeJSON(w, code, res)
}

func (s *Server) readiness() Readiness {
	s.ready.mu.Lock()
	defer s.ready.mu.Unlock()
	if !s.ready.at.IsZero() && time.Since(s.ready.at) < readyFor {
		return s.ready.res
	}
	_, err := s.backend.HostInfo()
	checks := map[string]bool{"libvirt": err == nil}
	if s.stateDir != "" {
		err := writable(s.stateDir)
		if err != nil {
			s.log.Warn("the state directory is not writable", "err", err)
		}
		checks["state"] = err == nil
	}
	// Quorum matters only where high availability is on: without it a member works alone.
	if s.haMgr != nil {
		if st := s.haMgr.Status(); st.Clustered && len(st.Machines) > 0 {
			checks["quorum"] = st.Quorum.Quorate
		}
	}
	res := Readiness{Ready: true, Checks: checks}
	for _, ok := range checks {
		res.Ready = res.Ready && ok
	}
	s.ready.at, s.ready.res = time.Now(), res
	return res
}

// writable tries it: a full disk or one remounted read-only says yes to a permission check.
func writable(dir string) error {
	f, err := os.CreateTemp(dir, ".ready-*")
	if err != nil {
		return err
	}
	_, err = f.WriteString("ok")
	return errors.Join(err, f.Close(), os.Remove(f.Name()))
}

// heartbeatFile holds the heartbeat's settings in -state-dir.
const heartbeatFile = "heartbeat.json"

// Heartbeat is the settings and the outcome of the latest ping.
type Heartbeat struct {
	Enabled   bool       `json:"enabled"`
	URL       string     `json:"url"` // asked with GET every minute
	LastPing  *time.Time `json:"lastPing,omitempty"`
	LastError string     `json:"lastError,omitempty"`
}

func (h Heartbeat) validate() error {
	if !h.Enabled && h.URL == "" {
		return nil
	}
	u, err := url.Parse(h.URL)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" {
		return errors.New("the address must look like https://hc-ping.com/your-check")
	}
	return nil
}

type heartbeatState struct {
	mu     sync.Mutex
	loaded bool
	cfg    Heartbeat
}

func (s *Server) heartbeatRoutes(mux *routeMux) {
	mux.HandleFunc("GET /api/v1/heartbeat", s.getHeartbeat)
	mux.HandleFunc("PUT /api/v1/heartbeat", s.saveHeartbeat)
}

// heartbeatConfig reads the settings from disk the first time.
func (s *Server) heartbeatConfig() Heartbeat {
	s.heartbeat.mu.Lock()
	defer s.heartbeat.mu.Unlock()
	if !s.heartbeat.loaded {
		s.heartbeat.loaded = true
		if s.stateDir != "" {
			raw, err := os.ReadFile(filepath.Join(s.stateDir, heartbeatFile))
			if err == nil {
				err = json.Unmarshal(raw, &s.heartbeat.cfg)
			}
			if err != nil && !errors.Is(err, os.ErrNotExist) {
				s.log.Warn("heartbeat settings", "err", err)
			}
		}
	}
	return s.heartbeat.cfg
}

func (s *Server) getHeartbeat(w http.ResponseWriter, _ *http.Request) {
	s.writeJSON(w, http.StatusOK, s.heartbeatConfig())
}

// saveHeartbeat pings once before it saves, so a wrong address is refused right away.
func (s *Server) saveHeartbeat(w http.ResponseWriter, r *http.Request) {
	var h Heartbeat
	if !s.decode(w, r, &h) {
		return
	}
	h.LastPing, h.LastError = nil, ""
	if err := h.validate(); err != nil {
		s.writeJSON(w, http.StatusUnprocessableEntity, map[string]string{"error": err.Error()})
		return
	}
	if h.Enabled {
		if err := ping(r.Context(), h.URL); err != nil {
			s.writeJSON(w, http.StatusUnprocessableEntity, map[string]string{"error": "the first ping failed: " + err.Error()})
			return
		}
		now := time.Now()
		h.LastPing = &now
	}
	if s.stateDir != "" {
		raw, err := json.MarshalIndent(Heartbeat{Enabled: h.Enabled, URL: h.URL}, "", "  ")
		if err == nil {
			err = atomicfile.Write(filepath.Join(s.stateDir, heartbeatFile), raw, 0o600)
		}
		if err != nil {
			s.writeError(w, err)
			return
		}
	}
	s.heartbeat.mu.Lock()
	s.heartbeat.loaded, s.heartbeat.cfg = true, h
	s.heartbeat.mu.Unlock()
	s.writeJSON(w, http.StatusOK, h)
}

var pingClient = &http.Client{Timeout: 10 * time.Second}

// ping asks the address once. Its errors leave the address out: the path is the check's key.
func ping(ctx context.Context, target string) error {
	if err := webaddr.Full(target); err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
	if err != nil {
		return errors.New("not a usable address")
	}
	res, err := pingClient.Do(req)
	if err != nil {
		var ue *url.Error
		if errors.As(err, &ue) {
			err = ue.Err
		}
		return err
	}
	defer res.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(res.Body, 64<<10))
	if res.StatusCode >= 300 {
		return fmt.Errorf("the service answered %s", res.Status)
	}
	return nil
}

// RunHeartbeat pings once a minute until ctx ends.
func (s *Server) RunHeartbeat(ctx context.Context) {
	t := time.NewTicker(time.Minute)
	defer t.Stop()
	for {
		s.beat(ctx)
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// beat stays silent while the host is not ready: the service then reports it as down.
func (s *Server) beat(ctx context.Context) {
	h := s.heartbeatConfig()
	if !h.Enabled {
		return
	}
	var err error
	if s.readiness().Ready {
		err = ping(ctx, h.URL)
	} else {
		err = errors.New("not sent: this host is not ready (see /readyz)")
	}
	if ctx.Err() != nil {
		return
	}
	s.heartbeat.mu.Lock()
	defer s.heartbeat.mu.Unlock()
	if s.heartbeat.cfg.URL != h.URL {
		return // changed meanwhile
	}
	if err != nil {
		s.heartbeat.cfg.LastError = err.Error()
		return
	}
	now := time.Now()
	s.heartbeat.cfg.LastPing, s.heartbeat.cfg.LastError = &now, ""
}
