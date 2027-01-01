package gpuwork

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"log/slog"
	"path/filepath"
	"slices"
	"sync"
	"time"

	"github.com/onurbaydas/virtomir/internal/engines"
	"github.com/onurbaydas/virtomir/internal/hostinfo"
	"github.com/onurbaydas/virtomir/internal/resilience/shared"
)

// labelKey marks the containers made here.
const labelKey = "org.virtomir.gpuwork"

// every is how often containers are looked at; a change looks at once.
const every = 5 * time.Second

// callTimeout bounds one question to the container engine.
const callTimeout = 60 * time.Second

// Service does the GPU work of one host.
type Service struct {
	// GPUs of this host with the machines that hold them in UsedBy.
	GPUs func(context.Context) []hostinfo.GPU
	// Size of the host: what limits are checked against (0: not known).
	Size func() (memoryMiB int64, cpus int)
	// engine is the one named, or for "" the first that runs; tests replace it.
	engine func(ctx context.Context, id string) (engines.Engine, string, error)
	host   Host
	log    *slog.Logger

	models *shared.Doc[ModelSettings]
	jobs   *shared.Doc[jobList]

	turn sync.Mutex // one look at a time
	wake chan struct{}
	mu   sync.Mutex
	// problem is why the model server does not run; serving is its container's name.
	problem string
	serving string
	waiting map[string]string // job -> why it has not started
	now     func() time.Time
}

// Open loads what is kept in dir ("" keeps nothing). The service is usable when err is not nil.
func Open(dir string, m *engines.Manager, log *slog.Logger) (*Service, error) {
	file := func(name string) string {
		if dir == "" {
			return ""
		}
		return filepath.Join(dir, name)
	}
	s := &Service{engine: runningEngine(m), host: Host{Root: "/", Run: m.Run}, log: log, wake: make(chan struct{}, 1), waiting: map[string]string{}, now: time.Now,
		GPUs: func(context.Context) []hostinfo.GPU { return nil }, Size: func() (int64, int) { return 0, 0 }}
	var e1, e2 error
	if s.models, e1 = shared.Open("model server", file("model-server.json"), checkModels); s.models == nil {
		s.models, _ = shared.Open("model server", "", checkModels)
	}
	if s.jobs, e2 = shared.Open("GPU jobs", file("gpu-jobs.json"), checkJobs); s.jobs == nil {
		s.jobs, _ = shared.Open("GPU jobs", "", checkJobs)
	}
	return s, errors.Join(e1, e2)
}

// Run keeps the model server up and the queue moving.
func (s *Service) Run(ctx context.Context) {
	t := time.NewTicker(every)
	defer t.Stop()
	for {
		if set := s.models.Get(); set.On || set.Engine != "" || slices.ContainsFunc(s.jobs.Get().Jobs, func(j Job) bool { return j.open() }) {
			s.Look(ctx)
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		case <-s.wake:
		}
	}
}

func (s *Service) poke() {
	select {
	case s.wake <- struct{}{}:
	default:
	}
}

// Look does one round: finished jobs, then new ones, then the model server on what is left.
func (s *Service) Look(ctx context.Context) {
	s.turn.Lock()
	defer s.turn.Unlock()
	s.lookAtJobs(ctx)
	s.lookAtModels(ctx)
}

// Cards of this host with what has them.
func (s *Service) Cards(ctx context.Context) []Card {
	cards := cardsOf(s.GPUs(ctx))
	set := s.models.Get()
	jobs := s.jobs.Get().Jobs
	for i := range cards {
		c := &cards[i]
		c.Models = set.On && slices.Contains(set.Cards, c.Address)
		for _, j := range jobs {
			if j.holds() && slices.Contains(j.Cards, c.Address) {
				c.Job = j.Name
			}
		}
	}
	return cards
}

// Uses tells who has a card, for the lists of GPUs that machines pick from.
func (s *Service) Uses() map[string]string {
	out := map[string]string{}
	if set := s.models.Get(); set.On {
		for _, c := range set.Cards {
			out[c] = "Model server"
		}
	}
	for _, j := range s.jobs.Get().Jobs {
		if j.holds() {
			for _, c := range j.Cards {
				out[c] = "GPU job " + j.Name
			}
		}
	}
	return out
}

func runningEngine(m *engines.Manager) func(context.Context, string) (engines.Engine, string, error) {
	return func(ctx context.Context, id string) (engines.Engine, string, error) {
		if id != "" {
			e, err := m.Engine(id)
			return e, id, err
		}
		for _, i := range m.Infos(ctx) {
			if i.State == "running" && !i.ReadOnly {
				e, err := m.Engine(i.ID)
				return e, i.ID, err
			}
		}
		return nil, "", busyf("no container engine runs on this host; start Docker or Podman on the Containers page")
	}
}

// pull downloads an image unless it is here.
func pull(ctx context.Context, e engines.Engine, ref string, again bool, report func(string)) error {
	if !again {
		images, err := e.Images(ctx)
		if err != nil {
			return err
		}
		short := engines.ShortRef(ref)
		if slices.ContainsFunc(images, func(i engines.Image) bool { return slices.Contains(i.Tags, short) }) {
			return nil
		}
	}
	return e.Pull(ctx, ref, report)
}

// find is a container of ours by name; ok is false when there is none.
func find(ctx context.Context, e engines.Engine, name string) (d engines.Detail, ok bool, err error) {
	cs, err := e.Containers(ctx)
	if err != nil {
		return d, false, err
	}
	for _, c := range cs {
		if c.Name != name {
			continue
		}
		d, err = e.Container(ctx, c.ID)
		if missing(err) {
			return d, false, nil
		}
		return d, err == nil, err
	}
	return d, false, nil
}

// drop removes a container of ours; one that somebody else named like it stays.
func drop(ctx context.Context, e engines.Engine, name string) error {
	d, ok, err := find(ctx, e, name)
	if err != nil || !ok {
		return err
	}
	if d.Labels[labelKey] == "" {
		return busyf("a container named %s is there that VirtoMir did not make; rename or delete it", name)
	}
	if err := e.Remove(ctx, d.ID, true, false); err != nil && !missing(err) {
		return err
	}
	return nil
}

// start makes a container and starts it; one that cannot start leaves nothing behind.
func start(ctx context.Context, e engines.Engine, spec engines.Spec) (string, error) {
	id, err := e.Create(ctx, spec)
	if err != nil {
		return "", err
	}
	if err := e.Action(ctx, id, "start"); err != nil {
		c, cancel := context.WithTimeout(context.WithoutCancel(ctx), callTimeout)
		defer cancel()
		return "", errors.Join(err, e.Remove(c, id, true, false))
	}
	return id, nil
}

func newID() string {
	b := make([]byte, 6)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}
