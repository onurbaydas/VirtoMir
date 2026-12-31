package api

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strconv"
	"time"

	"github.com/coder/websocket" // ISC

	"github.com/onurbaydas/virtomir/internal/activity"
	"github.com/onurbaydas/virtomir/internal/auth"
	"github.com/onurbaydas/virtomir/internal/engines"
)

// Application containers on the host's own engines: Docker, Podman and containerd (ADR-0083).
// System containers (LXC) are machines and live under /api/v1/domains.
//
// Reading is for viewers, starting, stopping and logs for operators. Creating, deleting and a
// shell are for admins: whoever can mount a host folder into a container is root on the host.
func (s *Server) containerRoutes(mux *routeMux) {
	mux.HandleFunc("GET /api/v1/engines", s.listEngines)
	mux.HandleFunc("POST /api/v1/engines/{engine}/start", s.startEngine)
	mux.HandleFunc("POST /api/v1/engines/{engine}/prune/{what}", s.pruneEngine)
	mux.HandleFunc("GET /api/v1/engines/images", s.listEngineImages)
	mux.HandleFunc("POST /api/v1/engines/{engine}/images", s.pullImage)
	mux.HandleFunc("DELETE /api/v1/engines/{engine}/images/{ref...}", s.removeImage)
	mux.HandleFunc("GET /api/v1/engines/volumes", s.listContainerVolumes)
	mux.HandleFunc("POST /api/v1/engines/{engine}/volumes", s.createContainerVolume)
	mux.HandleFunc("DELETE /api/v1/engines/{engine}/volumes/{name}", s.removeContainerVolume)
	mux.HandleFunc("GET /api/v1/engines/networks", s.listContainerNetworks)
	mux.HandleFunc("POST /api/v1/engines/{engine}/networks", s.createContainerNetwork)
	mux.HandleFunc("DELETE /api/v1/engines/{engine}/networks/{name}", s.removeContainerNetwork)

	mux.HandleFunc("GET /api/v1/containers", s.listContainers)
	mux.HandleFunc("GET /api/v1/containers/stats", s.containerStats)
	mux.HandleFunc("POST /api/v1/containers/{engine}", s.createAppContainer)
	mux.HandleFunc("GET /api/v1/containers/{engine}/{id}", s.getContainer)
	mux.HandleFunc("DELETE /api/v1/containers/{engine}/{id}", s.removeContainer)
	mux.HandleFunc("PUT /api/v1/containers/{engine}/{id}/settings", s.saveContainerSettings)
	mux.HandleFunc("POST /api/v1/containers/{engine}/{id}/actions/{action}", s.containerAction)
	mux.HandleFunc("GET /api/v1/containers/{engine}/{id}/logs", s.containerLogs)
	mux.HandleFunc("GET /api/v1/containers/{engine}/{id}/shell", s.containerShell)
}

// engineTimeout bounds one call: stopping a container waits 10 seconds for it by default.
const engineTimeout = 60 * time.Second

func (s *Server) engineOf(w http.ResponseWriter, r *http.Request) (engines.Engine, bool) {
	m, ok := s.enginesFor(w, r)
	if !ok {
		return nil, false
	}
	e, err := m.Engine(r.PathValue("engine"))
	if err != nil {
		s.writeError(w, err)
		return nil, false
	}
	return e, true
}

func (s *Server) listEngines(w http.ResponseWriter, r *http.Request) {
	m, ok := s.enginesFor(w, r)
	if !ok {
		return
	}
	s.writeJSON(w, http.StatusOK, map[string]any{"engines": m.Infos(r.Context())})
}

func (s *Server) startEngine(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), engineTimeout)
	defer cancel()
	m, ok := s.enginesFor(w, r)
	if !ok {
		return
	}
	if err := m.Start(ctx, r.PathValue("engine")); err != nil {
		s.writeError(w, err)
		return
	}
	s.writeJSON(w, http.StatusOK, map[string]any{"engines": m.Infos(ctx)})
}

func (s *Server) pruneEngine(w http.ResponseWriter, r *http.Request) {
	e, ok := s.engineOf(w, r)
	if !ok {
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 10*time.Minute)
	defer cancel()
	if r.PathValue("what") == "containers" {
		// Ceph's stopped daemons and Kubernetes pods must outlive a clean-up of the user's own.
		cs, err := e.Containers(ctx)
		if err != nil {
			s.writeError(w, err)
			return
		}
		if i := slices.IndexFunc(cs, func(c engines.Container) bool { return c.State != "running" && engines.Changeable(c) != nil }); i >= 0 {
			s.writeError(w, engines.Changeable(cs[i]))
			return
		}
	}
	freed, err := e.Prune(ctx, r.PathValue("what"))
	if err != nil {
		s.writeError(w, err)
		return
	}
	s.writeJSON(w, http.StatusOK, map[string]int64{"freedBytes": freed})
}

// writeCollected answers a list over all engines; errors names the engines that failed.
func writeCollected[T any](s *Server, w http.ResponseWriter, r *http.Request, key string, ask func(context.Context, engines.Engine) ([]T, error)) {
	m, ok := s.enginesFor(w, r)
	if !ok {
		return
	}
	all, errs := engines.Collect(r.Context(), m, ask)
	s.writeJSON(w, http.StatusOK, map[string]any{key: all, "errors": errs})
}

func (s *Server) listContainers(w http.ResponseWriter, r *http.Request) {
	writeCollected(s, w, r, "containers", func(ctx context.Context, e engines.Engine) ([]engines.Container, error) { return e.Containers(ctx) })
}

func (s *Server) containerStats(w http.ResponseWriter, r *http.Request) {
	writeCollected(s, w, r, "stats", func(ctx context.Context, e engines.Engine) ([]engines.Stats, error) { return e.Stats(ctx) })
}

func (s *Server) listEngineImages(w http.ResponseWriter, r *http.Request) {
	writeCollected(s, w, r, "images", func(ctx context.Context, e engines.Engine) ([]engines.Image, error) { return e.Images(ctx) })
}

func (s *Server) listContainerVolumes(w http.ResponseWriter, r *http.Request) {
	writeCollected(s, w, r, "volumes", func(ctx context.Context, e engines.Engine) ([]engines.Volume, error) { return e.Volumes(ctx) })
}

func (s *Server) listContainerNetworks(w http.ResponseWriter, r *http.Request) {
	writeCollected(s, w, r, "networks", func(ctx context.Context, e engines.Engine) ([]engines.Network, error) { return e.Networks(ctx) })
}

// engineChange runs one short change and answers 204.
func (s *Server) engineChange(w http.ResponseWriter, r *http.Request, change func(context.Context, engines.Engine) error) {
	e, ok := s.engineOf(w, r)
	if !ok {
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), engineTimeout)
	defer cancel()
	if err := change(ctx, e); err != nil {
		s.writeError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) pullImage(w http.ResponseWriter, r *http.Request) {
	e, ok := s.engineOf(w, r)
	if !ok {
		return
	}
	var body struct {
		Image string `json:"image"`
	}
	if !s.decode(w, r, &body) {
		return
	}
	ref, err := engines.NormalizeRef(body.Image)
	if err != nil {
		s.writeError(w, err)
		return
	}
	job := s.jobs.Start("image", "Download "+engines.ShortRef(ref), func(ctx context.Context, report func(string)) (string, error) {
		return ref, e.Pull(ctx, ref, report)
	})
	s.writeJSON(w, http.StatusAccepted, job)
}

func (s *Server) removeImage(w http.ResponseWriter, r *http.Request) {
	s.engineChange(w, r, func(ctx context.Context, e engines.Engine) error { return e.RemoveImage(ctx, r.PathValue("ref")) })
}

func (s *Server) createContainerVolume(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Name string `json:"name"`
	}
	if !s.decode(w, r, &body) {
		return
	}
	s.engineChange(w, r, func(ctx context.Context, e engines.Engine) error { return e.CreateVolume(ctx, body.Name) })
}

func (s *Server) removeContainerVolume(w http.ResponseWriter, r *http.Request) {
	s.engineChange(w, r, func(ctx context.Context, e engines.Engine) error { return e.RemoveVolume(ctx, r.PathValue("name")) })
}

func (s *Server) createContainerNetwork(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Name     string `json:"name"`
		Subnet   string `json:"subnet"`
		Internal bool   `json:"internal"`
	}
	if !s.decode(w, r, &body) {
		return
	}
	s.engineChange(w, r, func(ctx context.Context, e engines.Engine) error {
		return e.CreateNetwork(ctx, engines.Network{Name: body.Name, Subnet: body.Subnet, Internal: body.Internal})
	})
}

func (s *Server) removeContainerNetwork(w http.ResponseWriter, r *http.Request) {
	s.engineChange(w, r, func(ctx context.Context, e engines.Engine) error { return e.RemoveNetwork(ctx, r.PathValue("name")) })
}

// sizeFor is hostSize for the server the request is about; another one's engine judges itself.
func (s *Server) sizeFor(r *http.Request) (memoryMiB int64, cpus int) {
	if id := r.URL.Query().Get("server"); id != "" && id != "host" {
		return 0, 0
	}
	return s.hostSize()
}

// hostSize is what limits are checked against; zeros when libvirt does not say.
func (s *Server) hostSize() (memoryMiB int64, cpus int) {
	if h, err := s.backend.HostInfo(); err == nil {
		return int64(h.MemoryKiB / 1024), int(h.CPUs)
	}
	return 0, 0
}

// createAppContainer downloads the image if it is not here yet, makes the container and starts
// it. A container that cannot start is removed again, so the next try can use its name.
func (s *Server) createAppContainer(w http.ResponseWriter, r *http.Request) {
	e, ok := s.engineOf(w, r)
	if !ok {
		return
	}
	var spec engines.Spec
	if !s.decode(w, r, &spec) {
		return
	}
	mem, cpus := s.sizeFor(r)
	if err := spec.Check(mem, cpus); err != nil {
		s.writeError(w, err)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), engineTimeout)
	defer cancel()
	if i := e.Info(ctx); i.State != "running" || i.ReadOnly {
		s.writeJSON(w, http.StatusConflict, map[string]string{"error": cmp.Or(i.Message, i.Name+" is not running on this host")})
		return
	}
	cs, err := e.Containers(ctx)
	if err != nil {
		s.writeError(w, err)
		return
	}
	if slices.ContainsFunc(cs, func(c engines.Container) bool { return c.Name == spec.Name }) {
		s.writeJSON(w, http.StatusConflict, map[string]string{"error": "a container is already named " + spec.Name})
		return
	}
	job := s.jobs.Start("container", "Create container "+spec.Name, func(ctx context.Context, report func(string)) (string, error) {
		images, err := e.Images(ctx)
		if err != nil {
			return "", err
		}
		short := engines.ShortRef(spec.Image)
		if !slices.ContainsFunc(images, func(i engines.Image) bool { return slices.Contains(i.Tags, short) }) {
			report("Downloading " + short + "…")
			if err := e.Pull(ctx, spec.Image, report); err != nil {
				return "", err
			}
		}
		report("Creating the container…")
		id, err := e.Create(ctx, spec)
		if err != nil {
			return "", err
		}
		report("Starting it…")
		if err := e.Action(ctx, id, "start"); err != nil {
			c, cancel := context.WithTimeout(context.WithoutCancel(ctx), engineTimeout)
			defer cancel()
			if rerr := e.Remove(c, id, true, false); rerr != nil {
				err = errors.Join(err, rerr)
			}
			return "", err
		}
		return id, nil
	})
	s.writeJSON(w, http.StatusAccepted, job)
}

func (s *Server) getContainer(w http.ResponseWriter, r *http.Request) {
	e, ok := s.engineOf(w, r)
	if !ok {
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), engineTimeout)
	defer cancel()
	d, err := e.Container(ctx, r.PathValue("id"))
	if err != nil {
		s.writeError(w, err)
		return
	}
	if identity(r).Role < auth.Admin {
		d.MaskEnv()
	}
	s.writeJSON(w, http.StatusOK, d)
}

// containerChange changes one container, unless another system owns it.
func (s *Server) containerChange(w http.ResponseWriter, r *http.Request, change func(context.Context, engines.Engine, engines.Detail) error) {
	s.engineChange(w, r, func(ctx context.Context, e engines.Engine) error {
		d, err := e.Container(ctx, r.PathValue("id"))
		if err != nil {
			return err
		}
		if err := engines.Changeable(d.Container); err != nil {
			return err
		}
		return change(ctx, e, d)
	})
}

func (s *Server) removeContainer(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	s.containerChange(w, r, func(ctx context.Context, e engines.Engine, d engines.Detail) error {
		return e.Remove(ctx, d.ID, q.Get("force") == "true", q.Get("volumes") == "true")
	})
}

func (s *Server) saveContainerSettings(w http.ResponseWriter, r *http.Request) {
	var set engines.Settings
	if !s.decode(w, r, &set) {
		return
	}
	mem, cpus := s.sizeFor(r)
	if err := set.Check(mem, cpus); err != nil {
		s.writeError(w, err)
		return
	}
	s.containerChange(w, r, func(ctx context.Context, e engines.Engine, d engines.Detail) error { return e.Update(ctx, d.ID, set) })
}

func (s *Server) containerAction(w http.ResponseWriter, r *http.Request) {
	s.containerChange(w, r, func(ctx context.Context, e engines.Engine, d engines.Detail) error {
		return e.Action(ctx, d.ID, r.PathValue("action"))
	})
}

// containerLogs: GET …/logs?tail=500&follow=true&timestamps=true as plain text.
func (s *Server) containerLogs(w http.ResponseWriter, r *http.Request) {
	e, ok := s.engineOf(w, r)
	if !ok {
		return
	}
	q := r.URL.Query()
	o := engines.LogOptions{Tail: 500, Follow: q.Get("follow") == "true" && s.canFollow(r), Timestamps: q.Get("timestamps") == "true"}
	if n, err := strconv.Atoi(q.Get("tail")); err == nil && n > 0 {
		o.Tail = min(n, 10000)
	}
	ctx, cancel := context.WithCancel(r.Context())
	defer cancel()
	if o.Follow {
		go s.watchSession(ctx, cancel, r)
	}
	out := &textStream{w: w}
	if err := e.Logs(ctx, r.PathValue("id"), o, out); err != nil && !out.begun {
		s.writeError(w, err)
		return
	}
	out.begin() // an empty log is an empty 200
}

// textStream sends text as it comes; the status is decided by the first byte.
type textStream struct {
	w     http.ResponseWriter
	begun bool
}

func (t *textStream) begin() {
	if t.begun {
		return
	}
	t.begun = true
	t.w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	t.w.Header().Set("Cache-Control", "no-store")
	t.w.Header().Set("X-Accel-Buffering", "no")
	t.w.WriteHeader(http.StatusOK)
}

func (t *textStream) Write(p []byte) (int, error) {
	t.begin()
	n, err := t.w.Write(p)
	if err == nil {
		_ = http.NewResponseController(t.w).Flush()
	}
	return n, err
}

// containerShell bridges a WebSocket (xterm.js) to a shell in the container: binary messages
// are what is typed and printed, a text message {"cols":80,"rows":24} is the window's size.
func (s *Server) containerShell(w http.ResponseWriter, r *http.Request) {
	e, ok := s.engineOf(w, r)
	if !ok {
		return
	}
	s.serveTerminal(w, r, func(ctx context.Context) (engines.Terminal, error) { return e.Shell(ctx, r.PathValue("id")) })
}

// serveTerminal connects a browser to a terminal: binary messages are its bytes, a text
// message is the new size of the window.
func (s *Server) serveTerminal(w http.ResponseWriter, r *http.Request, open func(context.Context) (engines.Terminal, error)) {
	id := identity(r)
	ws, err := websocket.Accept(w, r, nil)
	if err != nil {
		return // Accept has answered (e.g. cross-origin refused)
	}
	defer ws.CloseNow()
	ws.SetReadLimit(consoleReadLimit)
	s.record(activity.Entry{User: id.Name, Token: id.Token, Remote: r.RemoteAddr, Method: "GET", Path: r.URL.Path, Status: http.StatusSwitchingProtocols})

	ctx, cancel := context.WithCancel(r.Context())
	defer cancel()
	go s.watchSession(ctx, cancel, r)
	term, err := open(ctx)
	if err != nil {
		msg := err.Error()
		if len(msg) > 120 { // a close reason holds 123 bytes
			msg = msg[:120]
		}
		_ = ws.Close(websocket.StatusTryAgainLater, msg)
		return
	}
	defer term.Close()

	go func() {
		defer cancel()
		for {
			kind, msg, err := ws.Read(ctx)
			if err != nil {
				return
			}
			if kind == websocket.MessageText {
				var size struct{ Cols, Rows int }
				if json.Unmarshal(msg, &size) == nil && size.Cols > 0 && size.Rows > 0 && size.Cols <= 1000 && size.Rows <= 1000 {
					_ = term.Resize(size.Cols, size.Rows)
				}
				continue
			}
			if _, err := term.Write(msg); err != nil {
				return
			}
		}
	}()
	// Closing the terminal is what ends a Read that waits for output.
	go func() { <-ctx.Done(); _ = term.Close() }()
	buf := make([]byte, 32<<10)
	for {
		n, err := term.Read(buf)
		if n > 0 && ws.Write(ctx, websocket.MessageBinary, buf[:n]) != nil {
			return
		}
		if err != nil {
			_ = ws.Close(websocket.StatusNormalClosure, "the session ended")
			return
		}
	}
}
