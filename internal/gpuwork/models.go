package gpuwork

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	_ "embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/onurbaydas/virtomir/internal/engines"
)

// The model server is Ollama in a container (MIT): it loads a model when somebody asks for
// it, gives the card back after a while, and moves what does not fit into the card to the
// processor. It listens on this host only; people reach it through VirtoMir, which signs
// them in.

const (
	serverName   = "virtomir-models"
	serverVolume = "virtomir-models"
	serverImage  = "docker.io/ollama/ollama:latest"
	serverAMD    = "docker.io/ollama/ollama:rocm"
)

// ModelSettings are of one host.
type ModelSettings struct {
	On bool `json:"on"`
	// Cards it may use; none: the processor.
	Cards []string `json:"cards"`
	// KeepMinutes a model stays loaded after the last question.
	KeepMinutes int `json:"keepMinutes"`
	// Yield: a waiting job may take its cards; the server comes back afterwards.
	Yield bool `json:"yield"`
	// Engine and Port are chosen when it is switched on.
	Engine string `json:"engine,omitempty"`
	Port   int    `json:"port,omitempty"`
}

func checkModels(m *ModelSettings) error {
	if m.Cards == nil {
		m.Cards = []string{}
	}
	if m.KeepMinutes == 0 {
		m.KeepMinutes = 5
	}
	if m.KeepMinutes < 1 || m.KeepMinutes > 24*60 {
		return invalidf("a model stays loaded for 1 minute to 24 hours")
	}
	return nil
}

// Suggestion is a model worth offering. Sizes are those of its download.
type Suggestion struct {
	Name string `json:"name"`
	// For: chat, code, pictures or search.
	For   string `json:"for"`
	Bytes int64  `json:"bytes"`
	// Fits: card, partly (the rest goes to the processor), processor or no.
	Fits string `json:"fits"`
}

//go:embed models.json
var modelsJSON []byte

// Suggestions are well-known models of Ollama's library, the small ones first.
var Suggestions = func() []Suggestion {
	var in []struct {
		Name, For string
		GB        float64
	}
	if err := json.Unmarshal(modelsJSON, &in); err != nil {
		panic(err)
	}
	out := []Suggestion{}
	for _, m := range in {
		out = append(out, Suggestion{Name: m.Name, For: m.For, Bytes: int64(m.GB * 1e9)})
	}
	return out
}()

// fits judges a model against the largest of the server's cards (or all together: the server
// spreads a model over them) and the host's memory. A model takes about a fifth more than
// its file, for what it remembers of the conversation.
func fits(size int64, cardMiB float64, hostMiB int64) string {
	need := float64(size) * 1.2 / (1 << 20)
	switch {
	case cardMiB > 0 && need <= cardMiB:
		return "card"
	case hostMiB > 0 && need > float64(hostMiB)*0.8+cardMiB:
		return "no"
	case cardMiB > 0:
		return "partly"
	}
	return "processor"
}

// Model is one that is on this host.
type Model struct {
	Name     string    `json:"name"`
	Bytes    int64     `json:"bytes"`
	Params   string    `json:"params,omitempty"`
	Can      []string  `json:"can"`
	Modified time.Time `json:"modified,omitzero"`
	Fits     string    `json:"fits"`
	// Loaded now; OnCard is the part of it in the card's memory, 0 to 1.
	Loaded bool    `json:"loaded,omitempty"`
	OnCard float64 `json:"onCard,omitempty"`
}

// ModelState is the model server as the page shows it.
type ModelState struct {
	ModelSettings
	// State: off, starting, running, stepped-aside (a job has its card) or failed.
	State       string       `json:"state"`
	Problem     string       `json:"problem,omitempty"`
	Version     string       `json:"version,omitempty"`
	Models      []Model      `json:"models"`
	Suggestions []Suggestion `json:"suggestions"`
	Cards       []Card       `json:"hostCards"`
}

var modelRE = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9._-]*(/[a-zA-Z0-9][a-zA-Z0-9._-]*){0,3}(:[a-zA-Z0-9][a-zA-Z0-9._-]*)?$`)

func checkModelName(n string) error {
	if len(n) > 200 || !modelRE.MatchString(n) {
		return invalidf("%q is not the name of a model (like qwen3:8b)", n)
	}
	return nil
}

var modelClient = &http.Client{Transport: &http.Transport{DialContext: (&net.Dialer{Timeout: 3 * time.Second}).DialContext, MaxIdleConnsPerHost: 8, IdleConnTimeout: time.Minute}}

func (s *Service) modelCall(ctx context.Context, method, path string, in, out any) error {
	var body io.Reader
	if in != nil {
		raw, err := json.Marshal(in)
		if err != nil {
			return err
		}
		body = bytes.NewReader(raw)
	}
	req, err := http.NewRequestWithContext(ctx, method, s.modelURL()+path, body)
	if err != nil {
		return err
	}
	resp, err := modelClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 {
		return modelError(resp)
	}
	if out == nil {
		return nil
	}
	return json.NewDecoder(io.LimitReader(resp.Body, 16<<20)).Decode(out)
}

func modelError(resp *http.Response) error {
	var e struct{ Error string }
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	if json.Unmarshal(raw, &e) != nil || e.Error == "" {
		e.Error = "the model server answered " + resp.Status
	}
	if resp.StatusCode == http.StatusNotFound {
		return problem{ErrNotFound, e.Error}
	}
	return errors.New(e.Error)
}

func (s *Service) modelURL() string {
	return "http://127.0.0.1:" + strconv.Itoa(s.models.Get().Port)
}

// ModelSettings of this host.
func (s *Service) ModelSettings() ModelSettings { return s.models.Get() }

// SetModels changes how the server runs; the next look applies it.
func (s *Service) SetModels(ctx context.Context, want ModelSettings) error {
	cards := s.Cards(ctx)
	vendor := ""
	slices.Sort(want.Cards)
	want.Cards = slices.Compact(want.Cards)
	for _, a := range want.Cards {
		i := slices.IndexFunc(cards, func(c Card) bool { return c.Address == a })
		switch {
		case i < 0:
			return invalidf("this host has no GPU at %s", a)
		case !cards[i].Usable:
			return busyf("%s cannot be used: %s", cards[i].Name, cards[i].Why)
		case vendor != "" && cards[i].Vendor != vendor:
			return invalidf("the model server uses cards of one maker at a time")
		}
		vendor = cards[i].Vendor
	}
	now := s.models.Get()
	want.Engine, want.Port = now.Engine, now.Port
	if want.On && !now.On {
		_, id, err := s.engine(ctx, "")
		if err != nil {
			return err
		}
		want.Engine = id
	}
	if want.On && want.Port == 0 {
		l, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			return err
		}
		want.Port = l.Addr().(*net.TCPAddr).Port
		_ = l.Close()
	}
	_, err := s.models.Change(func(m *ModelSettings) error { *m = want; return nil })
	s.poke()
	return err
}

func imageFor(cards []Card) string {
	if len(cards) > 0 && cards[0].Vendor == "AMD" {
		return serverAMD
	}
	return serverImage
}

// FetchServer downloads the server's image: before it is switched on, and to renew it.
func (s *Service) FetchServer(ctx context.Context, addresses []string, again bool, report func(string)) error {
	e, _, err := s.engine(ctx, s.models.Get().Engine)
	if err != nil {
		return err
	}
	if err := pull(ctx, e, imageFor(pick(s.Cards(ctx), addresses)), again, report); err != nil {
		return err
	}
	if again { // the next look makes it from the new image
		s.turn.Lock()
		defer s.turn.Unlock()
		return drop(ctx, e, serverName)
	}
	return nil
}

func pick(cards []Card, addresses []string) []Card {
	return slices.DeleteFunc(slices.Clone(cards), func(c Card) bool { return !slices.Contains(addresses, c.Address) })
}

// serverSpec is the server's container; its label changes with everything that is in it, so a
// new driver or another setting makes a new container.
func (s *Service) serverSpec(ctx context.Context, set ModelSettings, cards []Card) (engines.Spec, error) {
	a, err := s.host.Access(ctx, cards)
	if err != nil {
		return engines.Spec{}, err
	}
	spec := engines.Spec{Name: serverName, Image: imageFor(cards), Devices: a.Devices, Confined: true,
		Env:    append(a.Env, "OLLAMA_KEEP_ALIVE="+strconv.Itoa(set.KeepMinutes)+"m", "OLLAMA_HOST=0.0.0.0:11434"),
		Ports:  []engines.Port{{HostIP: "127.0.0.1", HostPort: set.Port, ContainerPort: 11434, Protocol: "tcp"}},
		Mounts: append(a.Mounts, engines.Mount{Type: "volume", Source: serverVolume, Target: "/root/.ollama"}),
		// VirtoMir starts it: after an update of the driver an old container could not start.
		Settings: engines.Settings{Restart: "no"}}
	raw, err := json.Marshal(struct {
		S engines.Spec
		D []string
	}{spec, spec.Devices})
	if err != nil {
		return spec, err
	}
	sum := sha256.Sum256(raw)
	spec.Labels = map[string]string{labelKey: "models-" + hex.EncodeToString(sum[:8])}
	return spec, nil
}

// lookAtModels starts, renews or stops the server. turn is held.
func (s *Service) lookAtModels(ctx context.Context) {
	ctx, cancel := context.WithTimeout(ctx, 2*callTimeout)
	defer cancel()
	set := s.models.Get()
	if !set.On && set.Engine == "" {
		return
	}
	state, err := s.keepServer(ctx, set)
	s.mu.Lock()
	defer s.mu.Unlock()
	s.serving, s.problem = state, ""
	if err != nil {
		if ctx.Err() == nil {
			s.log.Warn("model server", "err", err)
		}
		s.serving, s.problem = "failed", err.Error()
	}
}

func (s *Service) keepServer(ctx context.Context, set ModelSettings) (string, error) {
	e, _, err := s.engine(ctx, set.Engine)
	if err != nil {
		return "", err
	}
	if !set.On {
		if err := drop(ctx, e, serverName); err != nil {
			return "", err
		}
		_, err := s.models.Change(func(m *ModelSettings) error { m.Engine = ""; return nil })
		return "off", err
	}
	cards := pick(s.Cards(ctx), set.Cards)
	if slices.ContainsFunc(cards, func(c Card) bool { return c.Job != "" }) {
		return "stepped-aside", drop(ctx, e, serverName)
	}
	if len(cards) < len(set.Cards) {
		return "", busyf("a GPU it uses is no longer in this host; choose its cards again")
	}
	for _, c := range cards {
		if !c.Usable {
			return "", errors.Join(busyf("%s cannot be used: %s", c.Name, c.Why), drop(ctx, e, serverName))
		}
	}
	spec, err := s.serverSpec(ctx, set, cards)
	if err != nil {
		return "", err
	}
	d, ok, err := find(ctx, e, serverName)
	if err != nil {
		return "", err
	}
	if ok && d.Labels[labelKey] == spec.Labels[labelKey] && d.State == "running" {
		c, cancel := context.WithTimeout(ctx, 3*time.Second)
		defer cancel()
		if s.modelCall(c, http.MethodGet, "/api/version", nil, nil) != nil {
			return "starting", nil
		}
		return "running", nil
	}
	if ok {
		if err := drop(ctx, e, serverName); err != nil {
			return "", err
		}
	}
	images, err := e.Images(ctx)
	if err != nil {
		return "", err
	}
	if !slices.ContainsFunc(images, func(i engines.Image) bool { return slices.Contains(i.Tags, engines.ShortRef(spec.Image)) }) {
		return "", busyf("the image of the model server is not on this host; switch the server on again to download it")
	}
	if _, err := start(ctx, e, spec); err != nil {
		return "", err
	}
	return "starting", nil
}

// Models is the server and what it has.
func (s *Service) Models(ctx context.Context) ModelState {
	set := s.models.Get()
	st := ModelState{ModelSettings: set, State: "off", Models: []Model{}, Cards: s.Cards(ctx), Suggestions: slices.Clone(Suggestions)}
	var cardMiB float64
	for _, c := range pick(st.Cards, set.Cards) {
		cardMiB += c.MemTotalMiB
	}
	if !set.On { // what the best card here could do
		for _, c := range st.Cards {
			if c.Usable {
				cardMiB = max(cardMiB, c.MemTotalMiB)
			}
		}
	}
	mem, _ := s.Size()
	for i := range st.Suggestions {
		st.Suggestions[i].Fits = fits(st.Suggestions[i].Bytes, cardMiB, mem)
	}
	if !set.On {
		return st
	}
	s.mu.Lock()
	st.State, st.Problem = s.serving, s.problem
	s.mu.Unlock()
	if st.State == "" {
		st.State = "starting"
	}
	if st.State != "running" {
		return st
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	var v struct{ Version string }
	var tags struct {
		Models []struct {
			Name         string
			Size         int64
			Modified     time.Time `json:"modified_at"`
			Capabilities []string
			Details      struct {
				Params string `json:"parameter_size"`
			}
		}
	}
	var ps struct {
		Models []struct {
			Name string
			Size int64
			VRAM int64 `json:"size_vram"`
		}
	}
	if err := errors.Join(s.modelCall(ctx, http.MethodGet, "/api/version", nil, &v), s.modelCall(ctx, http.MethodGet, "/api/tags", nil, &tags),
		s.modelCall(ctx, http.MethodGet, "/api/ps", nil, &ps)); err != nil {
		st.State, st.Problem = "failed", err.Error()
		return st
	}
	st.Version = v.Version
	for _, m := range tags.Models {
		x := Model{Name: m.Name, Bytes: m.Size, Params: m.Details.Params, Can: m.Capabilities, Modified: m.Modified, Fits: fits(m.Size, cardMiB, mem)}
		if x.Can == nil {
			x.Can = []string{}
		}
		for _, p := range ps.Models {
			if p.Name == m.Name {
				x.Loaded = true
				if p.Size > 0 {
					x.OnCard = float64(p.VRAM) / float64(p.Size)
				}
			}
		}
		st.Models = append(st.Models, x)
	}
	slices.SortFunc(st.Models, func(a, b Model) int { return strings.Compare(a.Name, b.Name) })
	return st
}

// ready refuses calls while the server cannot answer.
func (s *Service) ready() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	switch {
	case !s.models.Get().On:
		return busyf("the model server of this host is switched off")
	case s.serving == "stepped-aside":
		return busyf("a job uses the card of the model server; it comes back when the job is done")
	case s.serving != "running":
		return busyf("the model server is not ready yet")
	}
	return nil
}

// FetchModel downloads a model of Ollama's library.
func (s *Service) FetchModel(ctx context.Context, name string, report func(string)) error {
	if err := errors.Join(checkModelName(name), s.ready()); err != nil {
		return err
	}
	raw, _ := json.Marshal(map[string]any{"model": name})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, s.modelURL()+"/api/pull", bytes.NewReader(raw))
	if err != nil {
		return err
	}
	resp, err := modelClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 {
		return modelError(resp)
	}
	return pullProgress(resp.Body, report)
}

// pullProgress reads the server's lines; only "success" at the end is one.
func pullProgress(r io.Reader, report func(string)) error {
	sc := bufio.NewScanner(r)
	sc.Buffer(nil, 1<<20)
	done := false
	for sc.Scan() {
		var l struct {
			Status, Error    string
			Total, Completed int64
		}
		if json.Unmarshal(sc.Bytes(), &l) != nil {
			continue
		}
		if l.Error != "" {
			return errors.New(l.Error)
		}
		done = l.Status == "success"
		if l.Total > 0 {
			report(fmt.Sprintf("Downloading: %.1f of %.1f GB", float64(l.Completed)/1e9, float64(l.Total)/1e9))
		}
	}
	if err := sc.Err(); err != nil {
		return err
	}
	if !done {
		return errors.New("the download ended before the model was complete; start it again, it goes on where it stopped")
	}
	return nil
}

// RemoveModel deletes a model from this host.
func (s *Service) RemoveModel(ctx context.Context, name string) error {
	if err := errors.Join(checkModelName(name), s.ready()); err != nil {
		return err
	}
	return s.modelCall(ctx, http.MethodDelete, "/api/delete", map[string]any{"model": name}, nil)
}

// Asks are the calls of the OpenAI API that are passed on. Ollama's own API is not: it can
// delete models and download others.
var Asks = []string{"chat/completions", "completions", "embeddings", "responses"}

// Proxy passes a call of the OpenAI API on. call is what follows /v1/.
func (s *Service) Proxy(w http.ResponseWriter, r *http.Request, call string) error {
	if err := s.ready(); err != nil {
		return err
	}
	u, err := url.Parse(s.modelURL())
	if err != nil {
		return err
	}
	p := &httputil.ReverseProxy{FlushInterval: -1, Transport: modelClient.Transport, Rewrite: func(pr *httputil.ProxyRequest) {
		pr.Out.URL = &url.URL{Scheme: u.Scheme, Host: u.Host, Path: "/v1/" + call}
		pr.Out.Host = u.Host
		h := http.Header{}
		for _, k := range []string{"Content-Type", "Accept", "Content-Length"} {
			if v := pr.In.Header.Get(k); v != "" {
				h.Set(k, v)
			}
		}
		pr.Out.Header = h // no cookies, no tokens
	}, ModifyResponse: func(resp *http.Response) error {
		for k := range resp.Header {
			if strings.HasPrefix(k, "Access-Control-") || k == "Set-Cookie" {
				resp.Header.Del(k)
			}
		}
		return nil
	}, ErrorHandler: func(w http.ResponseWriter, r *http.Request, err error) {
		if r.Context().Err() != nil {
			return
		}
		s.log.Warn("model server", "err", err)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusBadGateway)
		_, _ = w.Write([]byte(`{"error":{"message":"the model server does not answer","type":"server_error"}}`))
	}}
	p.ServeHTTP(w, r)
	return nil
}
