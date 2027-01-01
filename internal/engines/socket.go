package engines

import (
	"bufio"
	"bytes"
	"cmp"
	"context"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

// socketEngine speaks the Docker Engine API over a UNIX socket (Docker, and Podman's
// compatible service). Paths carry no version: the engine answers with its newest.
type socketEngine struct {
	m         *Manager
	id, name  string
	socket    string
	installed func() bool
	http      *http.Client

	mu   sync.Mutex
	prev map[string]cpuSample
}

type cpuSample struct {
	at    time.Time
	total uint64
}

func newSocketEngine(m *Manager, id, name, socket string, installed func() bool) *socketEngine {
	return &socketEngine{m: m, id: id, name: name, socket: socket, installed: installed, prev: map[string]cpuSample{},
		http: &http.Client{Transport: &http.Transport{
			DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
				return m.dial(ctx, socket)
			},
			DisableKeepAlives: m != nil && m.OneCall, MaxIdleConns: 8, IdleConnTimeout: 30 * time.Second,
		}}}
}

// do sends a request; the caller closes the body. Statuses of 400 and up become errors with
// the engine's own message.
func (e *socketEngine) do(ctx context.Context, method, path string, q url.Values, in any) (*http.Response, error) {
	return e.doWith(ctx, method, path, q, in, nil)
}

func (e *socketEngine) doWith(ctx context.Context, method, path string, q url.Values, in any, head http.Header) (*http.Response, error) {
	var body io.Reader
	if in != nil {
		raw, err := json.Marshal(in)
		if err != nil {
			return nil, err
		}
		body = bytes.NewReader(raw)
	}
	u := "http://engine" + path
	if len(q) > 0 {
		u += "?" + q.Encode()
	}
	req, err := http.NewRequestWithContext(ctx, method, u, body)
	if err != nil {
		return nil, err
	}
	if in != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	for k, v := range head {
		req.Header[k] = v
	}
	resp, err := e.http.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return nil, fmt.Errorf("%s did not answer in time: %w", e.name, ctx.Err())
		}
		if e.m != nil && e.m.Only != "" { // why is what there is to put right
			var u *url.Error
			if errors.As(err, &u) {
				err = u.Err
			}
			return nil, fmt.Errorf("%w: %s cannot be reached: %w", ErrBusy, e.name, err)
		}
		return nil, fmt.Errorf("%w: %s is not running", ErrBusy, e.name)
	}
	if resp.StatusCode >= 400 {
		defer resp.Body.Close()
		return nil, answerError(resp)
	}
	return resp, nil
}

func answerError(resp *http.Response) error {
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	var e struct {
		Message string `json:"message"`
	}
	if json.Unmarshal(raw, &e) != nil || e.Message == "" {
		e.Message = cmp.Or(strings.TrimSpace(string(raw)), resp.Status)
	}
	switch resp.StatusCode {
	case http.StatusNotFound:
		return fmt.Errorf("%w: %s", ErrNotFound, e.Message)
	case http.StatusBadRequest:
		return fmt.Errorf("%w: %s", ErrInvalid, e.Message)
	}
	// What is left of an engine's refusals (port taken, volume in use, no such binary in the
	// image) is about the request, not about VirtoMir: a 409 with its words.
	return fmt.Errorf("%w: %s", ErrBusy, e.Message)
}

func (e *socketEngine) call(ctx context.Context, method, path string, q url.Values, in, out any) error {
	resp, err := e.do(ctx, method, path, q, in)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if out == nil {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 1<<20))
		return nil
	}
	if err := json.NewDecoder(resp.Body).Decode(out); err != nil {
		return fmt.Errorf("%s answered something unexpected: %w", e.name, err)
	}
	return nil
}

func (e *socketEngine) Info(ctx context.Context) Info {
	info := Info{ID: e.id, Name: e.name, State: "missing"}
	var v struct {
		Version    string
		Components []struct{ Name string }
	}
	if err := e.call(ctx, http.MethodGet, "/version", nil, nil, &v); err != nil {
		if e.installed() {
			info.State = "stopped"
		}
		if e.m != nil && e.m.Only != "" {
			info.Message = strings.TrimPrefix(err.Error(), ErrBusy.Error()+": ")
		}
		return info
	}
	isPodman := slices.ContainsFunc(v.Components, func(c struct{ Name string }) bool { return strings.Contains(c.Name, "Podman") })
	if e.id == Docker && isPodman {
		return info // the podman-docker package answers on Docker's socket: Podman is listed once
	}
	info.State, info.Version = "running", v.Version
	return info
}

func (e *socketEngine) Containers(ctx context.Context) ([]Container, error) {
	var rows []struct {
		ID      string `json:"Id"`
		Names   []string
		Image   string
		State   string
		Status  string
		Created int64
		Ports   []struct {
			IP          string
			PrivatePort int
			PublicPort  int
			Type        string
		}
		Labels map[string]string
	}
	if err := e.call(ctx, http.MethodGet, "/containers/json", url.Values{"all": {"true"}}, nil, &rows); err != nil {
		return nil, err
	}
	out := make([]Container, 0, len(rows))
	for _, r := range rows {
		c := Container{Engine: e.id, ID: r.ID, Image: ShortRef(r.Image), State: state(r.State), Created: time.Unix(r.Created, 0).UTC(), Ports: []Port{}}
		if len(r.Names) > 0 {
			c.Name = strings.TrimPrefix(r.Names[0], "/")
		}
		// "Up 2 hours (healthy)", "Exited (137) 3 minutes ago"
		for _, h := range []string{"unhealthy", "healthy", "health: starting"} {
			if strings.Contains(r.Status, "("+h+")") {
				c.Health = strings.TrimPrefix(h, "health: ")
				break
			}
		}
		if rest, ok := strings.CutPrefix(r.Status, "Exited ("); ok {
			code, _, _ := strings.Cut(rest, ")")
			c.ExitCode, _ = strconv.Atoi(code)
		}
		c.Stack, c.Service = composeOf(r.Labels)
		c.ManagedBy = managedBy(r.Labels, c.Name)
		for _, p := range r.Ports {
			c.Ports = append(c.Ports, Port{HostIP: p.IP, HostPort: p.PublicPort, ContainerPort: p.PrivatePort, Protocol: cmp.Or(p.Type, "tcp")})
		}
		c.Ports = tidyPorts(c.Ports)
		out = append(out, c)
	}
	return out, nil
}

func (e *socketEngine) inspect(ctx context.Context, id string) (inspect, error) {
	var i inspect
	if err := checkID(id); err != nil {
		return i, err
	}
	return i, e.call(ctx, http.MethodGet, "/containers/"+url.PathEscape(id)+"/json", nil, nil, &i)
}

func (e *socketEngine) Container(ctx context.Context, id string) (Detail, error) {
	i, err := e.inspect(ctx, id)
	if err != nil {
		return Detail{}, err
	}
	return i.detail(e.id), nil
}

func (e *socketEngine) Create(ctx context.Context, s Spec) (string, error) {
	exposed, bindings := map[string]any{}, map[string][]map[string]string{}
	for _, p := range s.Ports {
		k := fmt.Sprintf("%d/%s", p.ContainerPort, p.Protocol)
		exposed[k] = struct{}{}
		bindings[k] = append(bindings[k], map[string]string{"HostIp": p.HostIP, "HostPort": strconv.Itoa(p.HostPort)})
	}
	mounts := []map[string]any{}
	for _, m := range s.Mounts {
		mounts = append(mounts, map[string]any{"Type": m.Type, "Source": m.Source, "Target": m.Target, "ReadOnly": m.ReadOnly})
	}
	hc := map[string]any{"PortBindings": bindings, "Mounts": mounts, "RestartPolicy": map[string]string{"Name": s.Restart}}
	if s.MemoryMiB > 0 {
		hc["Memory"] = s.MemoryMiB << 20
	}
	if s.CPUs > 0 {
		hc["NanoCpus"] = int64(s.CPUs * 1e9)
	}
	if s.Network != "" {
		hc["NetworkMode"] = s.Network
	}
	if len(s.Devices) > 0 {
		ds := []map[string]string{}
		for _, d := range s.Devices {
			ds = append(ds, map[string]string{"PathOnHost": d, "PathInContainer": d, "CgroupPermissions": "rw"})
		}
		hc["Devices"] = ds
	}
	if o := s.securityOpts(); len(o) > 0 {
		hc["SecurityOpt"] = o
	}
	if s.Confined {
		hc["PidsLimit"] = confinedPIDs
	}
	body := map[string]any{"Image": s.Image, "Env": append([]string{}, s.Env...), "ExposedPorts": exposed, "HostConfig": hc}
	if len(s.Command) > 0 {
		body["Cmd"] = s.Command
	}
	if len(s.Labels) > 0 {
		body["Labels"] = s.Labels
	}
	var res struct {
		ID string `json:"Id"`
	}
	err := e.call(ctx, http.MethodPost, "/containers/create", url.Values{"name": {s.Name}}, body, &res)
	return res.ID, err
}

func (e *socketEngine) Action(ctx context.Context, id, action string) error {
	if err := checkID(id); err != nil {
		return err
	}
	if !slices.Contains(Actions, action) {
		return fmt.Errorf("%w: unknown action %q", ErrInvalid, action)
	}
	return e.call(ctx, http.MethodPost, "/containers/"+url.PathEscape(id)+"/"+action, nil, nil, nil)
}

func (e *socketEngine) Update(ctx context.Context, id string, s Settings) error {
	d, err := e.Container(ctx, id)
	if err != nil {
		return err
	}
	if err := liftsLimit(d.Settings, s); err != nil {
		return err
	}
	body := map[string]any{"RestartPolicy": map[string]string{"Name": s.Restart}}
	if s.MemoryMiB > 0 {
		body["Memory"], body["MemorySwap"] = s.MemoryMiB<<20, s.MemoryMiB<<21
	}
	if s.CPUs > 0 {
		body["NanoCpus"] = int64(s.CPUs * 1e9)
	}
	path := "/containers/" + url.PathEscape(id) + "/update"
	err = e.call(ctx, http.MethodPost, path, nil, body, nil)
	if e.id != Podman || !errors.Is(err, ErrNotFound) {
		return err
	}
	// The container exists, so the call does not. Podman before 5 has only its own update,
	// which forgets the limits at the next start: say so instead of pretending they are kept.
	return fmt.Errorf("%w: this version of Podman does not keep changed settings; update Podman to 5 or later, or create the container again", ErrBusy)
}

// liftsLimit refuses to take a limit away: no engine can do that on an existing container.
func liftsLimit(now, want Settings) error {
	if (want.MemoryMiB == 0 && now.MemoryMiB > 0) || (want.CPUs == 0 && now.CPUs > 0) {
		return fmt.Errorf("%w: a limit can be changed but not lifted; raise it, or create the container again without one", ErrBusy)
	}
	return nil
}

func (e *socketEngine) Remove(ctx context.Context, id string, force, volumes bool) error {
	if err := checkID(id); err != nil {
		return err
	}
	q := url.Values{"force": {strconv.FormatBool(force)}, "v": {strconv.FormatBool(volumes)}}
	return e.call(ctx, http.MethodDelete, "/containers/"+url.PathEscape(id), q, nil, nil)
}

func (e *socketEngine) Logs(ctx context.Context, id string, o LogOptions, w io.Writer) error {
	i, err := e.inspect(ctx, id)
	if err != nil {
		return err
	}
	q := url.Values{"stdout": {"true"}, "stderr": {"true"}, "tail": {strconv.Itoa(o.Tail)}, "follow": {strconv.FormatBool(o.Follow)}, "timestamps": {strconv.FormatBool(o.Timestamps)}}
	resp, err := e.do(ctx, http.MethodGet, "/containers/"+url.PathEscape(id)+"/logs", q, nil)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if i.Config.Tty {
		_, err = io.Copy(w, resp.Body)
	} else {
		err = demux(w, resp.Body)
	}
	if ctx.Err() != nil {
		return nil
	}
	return err
}

// demux unpacks the engine's framing of standard output and error (1 byte stream, 3 unused,
// 4 bytes length) into one text.
func demux(w io.Writer, r io.Reader) error {
	var h [8]byte
	for {
		if _, err := io.ReadFull(r, h[:]); err != nil {
			if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
				return nil
			}
			return err
		}
		if _, err := io.CopyN(w, r, int64(binary.BigEndian.Uint32(h[4:]))); err != nil {
			if errors.Is(err, io.EOF) {
				return nil
			}
			return err
		}
	}
}

// shellCmd starts bash where the image has it, else sh.
var shellCmd = []string{"/bin/sh", "-c", "command -v bash >/dev/null 2>&1 && exec bash || exec sh"}

func (e *socketEngine) Shell(ctx context.Context, id string) (Terminal, error) {
	if err := checkID(id); err != nil {
		return nil, err
	}
	if e.m != nil && e.m.OneCall { // no connection to turn into a terminal: the engine's own command line has one
		return e.m.term(ctx, append([]string{e.id, "exec", "--interactive", "--tty", "--env=TERM=xterm-256color", id}, shellCmd...))
	}
	var ex struct {
		ID string `json:"Id"`
	}
	err := e.call(ctx, http.MethodPost, "/containers/"+url.PathEscape(id)+"/exec", nil, map[string]any{
		"AttachStdin": true, "AttachStdout": true, "AttachStderr": true, "Tty": true, "Cmd": shellCmd, "Env": []string{"TERM=xterm-256color"}}, &ex)
	if err != nil {
		return nil, err
	}
	// The start call turns its connection into the terminal, so it gets one of its own.
	conn, err := e.m.dial(ctx, e.socket)
	if err != nil {
		return nil, fmt.Errorf("%w: %s is not running", ErrBusy, e.name)
	}
	req, _ := http.NewRequest(http.MethodPost, "http://engine/exec/"+url.PathEscape(ex.ID)+"/start", strings.NewReader(`{"Detach":false,"Tty":true}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Connection", "Upgrade")
	req.Header.Set("Upgrade", "tcp")
	_ = conn.SetDeadline(time.Now().Add(15 * time.Second))
	if err := req.Write(conn); err != nil {
		conn.Close()
		return nil, err
	}
	br := bufio.NewReader(conn)
	resp, err := http.ReadResponse(br, req)
	if err != nil {
		conn.Close()
		return nil, err
	}
	if resp.StatusCode >= 400 {
		defer conn.Close()
		return nil, answerError(resp)
	}
	_ = conn.SetDeadline(time.Time{})
	return &socketTerminal{Conn: conn, r: br, e: e, exec: ex.ID}, nil
}

type socketTerminal struct {
	net.Conn
	r    *bufio.Reader
	e    *socketEngine
	exec string
}

func (t *socketTerminal) Read(p []byte) (int, error) { return t.r.Read(p) }

func (t *socketTerminal) Resize(cols, rows int) error {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	return t.e.call(ctx, http.MethodPost, "/exec/"+url.PathEscape(t.exec)+"/resize", url.Values{"h": {strconv.Itoa(rows)}, "w": {strconv.Itoa(cols)}}, nil, nil)
}

type rawStats struct {
	Read     time.Time `json:"read"`
	CPUStats struct {
		CPUUsage struct {
			TotalUsage uint64 `json:"total_usage"`
		} `json:"cpu_usage"`
	} `json:"cpu_stats"`
	MemoryStats struct {
		Usage uint64            `json:"usage"`
		Limit uint64            `json:"limit"`
		Stats map[string]uint64 `json:"stats"`
	} `json:"memory_stats"`
	PidsStats struct {
		Current uint64 `json:"current"`
	} `json:"pids_stats"`
	Networks map[string]struct {
		RxBytes uint64 `json:"rx_bytes"`
		TxBytes uint64 `json:"tx_bytes"`
	} `json:"networks"`
}

// Stats samples every running container. The CPU share is measured between two calls, so the
// first one has none.
func (e *socketEngine) Stats(ctx context.Context) ([]Stats, error) {
	cs, err := e.Containers(ctx)
	if err != nil {
		return nil, err
	}
	cs = slices.DeleteFunc(cs, func(c Container) bool { return c.State != "running" })
	out := make([]*Stats, len(cs))
	var wg sync.WaitGroup
	slots := make(chan struct{}, 8)
	for i, c := range cs {
		wg.Go(func() {
			slots <- struct{}{}
			defer func() { <-slots }()
			var r rawStats
			// A container that stopped meanwhile just has no row.
			if e.call(ctx, http.MethodGet, "/containers/"+url.PathEscape(c.ID)+"/stats", url.Values{"stream": {"false"}, "one-shot": {"true"}}, nil, &r) != nil {
				return
			}
			out[i] = e.sample(c.ID, r)
		})
	}
	wg.Wait()
	e.mu.Lock()
	for id := range e.prev { // containers that are gone
		if !slices.ContainsFunc(cs, func(c Container) bool { return c.ID == id }) {
			delete(e.prev, id)
		}
	}
	e.mu.Unlock()
	res := []Stats{}
	for _, s := range out {
		if s != nil {
			res = append(res, *s)
		}
	}
	return res, nil
}

func (e *socketEngine) sample(id string, r rawStats) *Stats {
	s := &Stats{Engine: e.id, ID: id, MemoryBytes: r.MemoryStats.Usage, MemoryLimit: r.MemoryStats.Limit, PIDs: r.PidsStats.Current}
	// Like docker stats: the page cache the kernel can drop is not use.
	if cache := r.MemoryStats.Stats["inactive_file"]; cache < s.MemoryBytes {
		s.MemoryBytes -= cache
	}
	for _, n := range r.Networks {
		s.RxBytes += n.RxBytes
		s.TxBytes += n.TxBytes
	}
	if r.Read.IsZero() {
		r.Read = time.Now()
	}
	now := cpuSample{at: r.Read, total: r.CPUStats.CPUUsage.TotalUsage}
	e.mu.Lock()
	prev, ok := e.prev[id]
	if !ok || now.at.After(prev.at) {
		e.prev[id] = now
	}
	e.mu.Unlock()
	if dt := now.at.Sub(prev.at); ok && dt > 0 && now.total >= prev.total {
		p := float64(now.total-prev.total) / float64(dt.Nanoseconds()) * 100
		s.CPUPercent = &p
	}
	return s
}

// users maps what a container uses to the containers' names.
func (e *socketEngine) users(ctx context.Context, key string) (map[string][]string, error) {
	var rows []struct {
		Names   []string
		ImageID string
		Mounts  []struct{ Type, Name string }
	}
	if err := e.call(ctx, http.MethodGet, "/containers/json", url.Values{"all": {"true"}}, nil, &rows); err != nil {
		return nil, err
	}
	out := map[string][]string{}
	for _, r := range rows {
		name := ""
		if len(r.Names) > 0 {
			name = strings.TrimPrefix(r.Names[0], "/")
		}
		if key == "image" {
			id := strings.TrimPrefix(r.ImageID, "sha256:")
			out[id] = append(out[id], name)
			continue
		}
		for _, m := range r.Mounts {
			if m.Name != "" && !slices.Contains(out[m.Name], name) {
				out[m.Name] = append(out[m.Name], name)
			}
		}
	}
	return out, nil
}

func (e *socketEngine) Images(ctx context.Context) ([]Image, error) {
	var rows []struct {
		ID       string `json:"Id"`
		RepoTags []string
		Size     int64
		Created  int64
	}
	if err := e.call(ctx, http.MethodGet, "/images/json", nil, nil, &rows); err != nil {
		return nil, err
	}
	used, err := e.users(ctx, "image")
	if err != nil {
		return nil, err
	}
	out := make([]Image, 0, len(rows))
	for _, r := range rows {
		id := strings.TrimPrefix(r.ID, "sha256:")
		i := Image{Engine: e.id, ID: id, Tags: []string{}, SizeBytes: r.Size, Created: time.Unix(r.Created, 0).UTC(), UsedBy: append([]string{}, used[id]...)}
		for _, t := range r.RepoTags {
			if t != "<none>:<none>" {
				i.Tags = append(i.Tags, ShortRef(t))
			}
		}
		out = append(out, i)
	}
	return out, nil
}

// Pull downloads an image, reporting the layers as they arrive.
func (e *socketEngine) Pull(ctx context.Context, ref string, report func(string)) error {
	ref, err := NormalizeRef(ref)
	if err != nil {
		return err
	}
	var head http.Header
	if e.m != nil && e.m.Login != nil {
		if user, secret := e.m.Login(ctx, ref); user != "" {
			host, _, _ := strings.Cut(ref, "/")
			raw, _ := json.Marshal(map[string]string{"username": user, "password": secret, "serveraddress": host})
			head = http.Header{"X-Registry-Auth": {base64.URLEncoding.EncodeToString(raw)}}
		}
	}
	resp, err := e.doWith(ctx, http.MethodPost, "/images/create", url.Values{"fromImage": {ref}}, nil, head)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	return pullProgress(resp.Body, report)
}

func pullProgress(r io.Reader, report func(string)) error {
	layers := map[string][2]int64{} // layer → done, size
	dec := json.NewDecoder(r)
	last := ""
	for {
		var m struct {
			ID, Status, Error string
			ProgressDetail    struct{ Current, Total int64 }
		}
		if err := dec.Decode(&m); err != nil {
			if errors.Is(err, io.EOF) {
				return nil
			}
			return fmt.Errorf("the download stopped: %w", err)
		}
		if m.Error != "" {
			return fmt.Errorf("%w: %s", ErrBusy, m.Error)
		}
		if m.Status == "Downloading" && m.ProgressDetail.Total > 0 {
			layers[m.ID] = [2]int64{m.ProgressDetail.Current, m.ProgressDetail.Total}
		} else if l, ok := layers[m.ID]; ok && (m.Status == "Download complete" || m.Status == "Pull complete") {
			layers[m.ID] = [2]int64{l[1], l[1]}
		}
		var done, total int64
		for _, l := range layers {
			done, total = done+l[0], total+l[1]
		}
		if total == 0 {
			continue
		}
		if msg := fmt.Sprintf("%d of %d MiB downloaded", done>>20, max(total>>20, 1)); msg != last {
			last = msg
			report(msg)
		}
	}
}

func (e *socketEngine) RemoveImage(ctx context.Context, ref string) error {
	if !refRE.MatchString(ref) {
		return fmt.Errorf("%w: %q is not an image", ErrInvalid, ref)
	}
	return e.call(ctx, http.MethodDelete, "/images/"+url.PathEscape(ref), nil, nil, nil)
}

func (e *socketEngine) Volumes(ctx context.Context) ([]Volume, error) {
	var res struct {
		Volumes []struct{ Name, Driver, Mountpoint string }
	}
	if err := e.call(ctx, http.MethodGet, "/volumes", nil, nil, &res); err != nil {
		return nil, err
	}
	used, err := e.users(ctx, "volume")
	if err != nil {
		return nil, err
	}
	out := make([]Volume, 0, len(res.Volumes))
	for _, v := range res.Volumes {
		out = append(out, Volume{Engine: e.id, Name: v.Name, Driver: v.Driver, Path: v.Mountpoint, UsedBy: append([]string{}, used[v.Name]...)})
	}
	slices.SortFunc(out, func(a, b Volume) int { return cmp.Compare(a.Name, b.Name) })
	return out, nil
}

func (e *socketEngine) CreateVolume(ctx context.Context, name string) error {
	if err := checkName("volume", name); err != nil {
		return err
	}
	return e.call(ctx, http.MethodPost, "/volumes/create", nil, map[string]any{"Name": name}, nil)
}

func (e *socketEngine) RemoveVolume(ctx context.Context, name string) error {
	if err := checkName("volume", name); err != nil {
		return err
	}
	return e.call(ctx, http.MethodDelete, "/volumes/"+url.PathEscape(name), nil, nil, nil)
}

// builtIn networks exist on every host with the engine.
var builtIn = map[string][]string{Docker: {"bridge", "host", "none"}, Podman: {"podman", "host", "none"}, Containerd: {"bridge", "host", "none"}}

func (e *socketEngine) Networks(ctx context.Context) ([]Network, error) {
	var rows []struct {
		ID           string `json:"Id"`
		Name, Driver string
		Internal     bool
		IPAM         struct {
			Config []struct{ Subnet, Gateway string }
		}
	}
	if err := e.call(ctx, http.MethodGet, "/networks", nil, nil, &rows); err != nil {
		return nil, err
	}
	out := make([]Network, 0, len(rows))
	for _, r := range rows {
		n := Network{Engine: e.id, ID: r.ID, Name: r.Name, Driver: r.Driver, Internal: r.Internal, BuiltIn: slices.Contains(builtIn[e.id], r.Name)}
		if len(r.IPAM.Config) > 0 {
			n.Subnet, n.Gateway = r.IPAM.Config[0].Subnet, r.IPAM.Config[0].Gateway
		}
		out = append(out, n)
	}
	slices.SortFunc(out, func(a, b Network) int { return cmp.Compare(a.Name, b.Name) })
	return out, nil
}

func (e *socketEngine) CreateNetwork(ctx context.Context, n Network) error {
	if err := checkNetwork(n); err != nil {
		return err
	}
	body := map[string]any{"Name": n.Name, "Driver": "bridge", "Internal": n.Internal}
	if n.Subnet != "" {
		body["IPAM"] = map[string]any{"Config": []map[string]string{{"Subnet": n.Subnet}}}
	}
	return e.call(ctx, http.MethodPost, "/networks/create", nil, body, nil)
}

func (e *socketEngine) RemoveNetwork(ctx context.Context, name string) error {
	if err := checkRemovableNetwork(e.id, name); err != nil {
		return err
	}
	return e.call(ctx, http.MethodDelete, "/networks/"+url.PathEscape(name), nil, nil, nil)
}

func (e *socketEngine) Prune(ctx context.Context, what string) (int64, error) {
	if !slices.Contains(PruneKinds, what) {
		return 0, fmt.Errorf("%w: clean up one of %s", ErrInvalid, strings.Join(PruneKinds, ", "))
	}
	q := url.Values{}
	switch what {
	case "images":
		q.Set("filters", `{"dangling":["false"]}`) // every unused image, not only untagged ones
	case "volumes":
		q.Set("filters", `{"all":["true"]}`) // named ones too: the page shows what is unused
	}
	var raw json.RawMessage
	if err := e.call(ctx, http.MethodPost, "/"+what+"/prune", q, nil, &raw); err != nil {
		return 0, err
	}
	var res struct{ SpaceReclaimed int64 }
	_ = json.Unmarshal(raw, &res)
	return res.SpaceReclaimed, nil
}
