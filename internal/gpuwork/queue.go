package gpuwork

import (
	"cmp"
	"context"
	"io"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/onurbaydas/virtomir/internal/engines"
)

// The queue: a job is a container that needs cards and waits until they are free. Urgent ones
// go first; among equals, whoever has the fewest jobs running, then who asked first. The one
// at the front is never overtaken, or a job for two cards would wait for ever behind small ones.

// States of a job.
const (
	Waiting   = "waiting"
	Fetching  = "fetching" // its image is being downloaded; it holds its cards
	Running   = "running"
	Done      = "done"
	Failed    = "failed"
	Cancelled = "cancelled"
)

// KeepJobs is how many ended jobs are kept, with their output.
const KeepJobs = 100

// Job is work that needs cards.
type Job struct {
	ID      string   `json:"id"`
	Name    string   `json:"name"`
	Image   string   `json:"image"`
	Command []string `json:"command"`
	Env     []string `json:"env"`
	GPUs    int      `json:"gpus"`
	// MinCardMiB is the smallest card that does (0: any).
	MinCardMiB int64   `json:"minCardMiB"`
	MemoryMiB  int64   `json:"memoryMiB"`
	CPUs       float64 `json:"cpus"`
	// Folder is a volume that stays after the job, at /data in it ("": none).
	Folder string `json:"folder"`
	// MaxMinutes it may run (0: no limit).
	MaxMinutes int  `json:"maxMinutes"`
	Urgent     bool `json:"urgent"`

	By       string    `json:"by"`
	Created  time.Time `json:"created"`
	State    string    `json:"state"`
	Cards    []string  `json:"cards"`
	Engine   string    `json:"engine,omitempty"`
	Started  time.Time `json:"started,omitzero"`
	Finished time.Time `json:"finished,omitzero"`
	ExitCode int       `json:"exitCode,omitempty"`
	// Message is why it waits or failed.
	Message string `json:"message,omitempty"`
	// Cancel: somebody stopped it and its container is not gone yet.
	Cancel bool `json:"cancel,omitempty"`
}

func (j Job) open() bool        { return j.State == Waiting || j.holds() }
func (j Job) holds() bool       { return j.State == Running || j.State == Fetching }
func (j Job) container() string { return "virtomir-job-" + j.ID }

type jobList struct {
	Jobs []Job `json:"jobs"`
}

func checkJobs(l *jobList) error {
	if l.Jobs == nil {
		l.Jobs = []Job{}
	}
	return nil
}

var folderRE = regexp.MustCompile(`^[a-z0-9][a-z0-9_.-]{0,39}$`)

// Jobs are all of them, the open ones first in the order they start, then the newest.
func (s *Service) Jobs() []Job {
	jobs := s.jobs.Get().Jobs
	s.mu.Lock()
	for i := range jobs {
		if jobs[i].State == Waiting {
			jobs[i].Message = s.waiting[jobs[i].ID]
		}
	}
	s.mu.Unlock()
	line := order(jobs)
	var active, ended []Job
	for _, j := range jobs {
		switch {
		case j.holds():
			active = append(active, j)
		case j.State != Waiting:
			ended = append(ended, j)
		}
	}
	slices.SortFunc(ended, func(a, b Job) int { return b.Finished.Compare(a.Finished) })
	return slices.Concat([]Job{}, active, line, ended)
}

// order is the line of the waiting jobs.
func order(jobs []Job) []Job {
	busy := map[string]int{}
	var left, line []Job
	for _, j := range jobs {
		if j.holds() {
			busy[j.By]++
		} else if j.State == Waiting {
			left = append(left, j)
		}
	}
	for len(left) > 0 {
		best := 0
		for i, j := range left {
			b := left[best]
			urgent := 0
			if j.Urgent != b.Urgent {
				urgent = 1
				if j.Urgent {
					urgent = -1
				}
			}
			if cmp.Or(urgent, cmp.Compare(busy[j.By], busy[b.By]), j.Created.Compare(b.Created)) < 0 {
				best = i
			}
		}
		busy[left[best].By]++ // the next one of the same person stands behind others
		line = append(line, left[best])
		left = slices.Delete(left, best, best+1)
	}
	return line
}

// Add puts a job in the queue.
func (s *Service) Add(ctx context.Context, j Job, by string) (Job, error) {
	j = Job{ID: newID(), Name: strings.TrimSpace(j.Name), Image: j.Image, Command: j.Command, Env: j.Env, GPUs: j.GPUs, MinCardMiB: j.MinCardMiB,
		MemoryMiB: j.MemoryMiB, CPUs: j.CPUs, Folder: strings.TrimSpace(j.Folder), MaxMinutes: j.MaxMinutes, Urgent: j.Urgent,
		By: by, Created: s.now().UTC(), State: Waiting, Cards: []string{}}
	ref, err := engines.NormalizeRef(j.Image)
	if err != nil {
		return j, invalidf("%s", strings.TrimPrefix(err.Error(), "invalid: "))
	}
	j.Image = ref
	if j.Name == "" {
		last := ref[strings.LastIndex(ref, "/")+1:]
		j.Name, _, _ = strings.Cut(last, ":")
	}
	if j.GPUs == 0 {
		j.GPUs = 1
	}
	if j.Command == nil {
		j.Command = []string{}
	}
	if j.Env == nil {
		j.Env = []string{}
	}
	switch {
	case len(j.Name) > 80 || strings.ContainsAny(j.Name, "\n\r"):
		return j, invalidf("a job's name has at most 80 characters")
	case j.Folder != "" && !folderRE.MatchString(j.Folder):
		return j, invalidf("a folder's name has lower-case letters, digits, dots and dashes")
	case j.MaxMinutes < 0 || j.MinCardMiB < 0 || j.GPUs < 1:
		return j, invalidf("limits cannot be negative, and a job needs a GPU")
	}
	mem, cpus := s.Size()
	spec := s.jobSpec(j, Access{})
	if err := spec.Check(mem, cpus); err != nil {
		return j, invalidf("%s", strings.TrimPrefix(err.Error(), "invalid: "))
	}
	if n := len(suited(j, s.Cards(ctx))); n < j.GPUs {
		return j, invalidf("the job asks for %d GPUs and this host has %d that suit it", j.GPUs, n)
	}
	if _, _, err := s.engine(ctx, ""); err != nil {
		return j, err
	}
	_, err = s.jobs.Change(func(l *jobList) error {
		if n := len(slices.DeleteFunc(slices.Clone(l.Jobs), func(x Job) bool { return !x.open() })); n >= 500 {
			return busyf("%d jobs wait already", n)
		}
		l.Jobs = append(l.Jobs, j)
		return nil
	})
	s.poke()
	return j, err
}

// suited are the cards a job could ever get, whoever has them now.
func suited(j Job, cards []Card) []Card {
	return slices.DeleteFunc(slices.Clone(cards), func(c Card) bool {
		return !c.Usable && c.Machine == "" || float64(j.MinCardMiB) > c.MemTotalMiB
	})
}

func (s *Service) jobSpec(j Job, a Access) engines.Spec {
	spec := engines.Spec{Name: j.container(), Image: j.Image, Command: j.Command, Env: append(slices.Clone(a.Env), j.Env...), Mounts: slices.Clone(a.Mounts),
		Devices: a.Devices, Confined: true, Labels: map[string]string{labelKey: "job-" + j.ID},
		Settings: engines.Settings{Restart: "no", MemoryMiB: j.MemoryMiB, CPUs: j.CPUs}}
	if j.Folder != "" {
		spec.Mounts = append(spec.Mounts, engines.Mount{Type: "volume", Source: "virtomir-work-" + j.Folder, Target: "/data"})
	}
	return spec
}

// Job by ID.
func (s *Service) Job(id string) (Job, error) {
	for _, j := range s.Jobs() {
		if j.ID == id {
			return j, nil
		}
	}
	return Job{}, problem{ErrNotFound, "no such job"}
}

func (s *Service) change(id string, fn func(*Job)) error {
	_, err := s.jobs.Change(func(l *jobList) error {
		for i := range l.Jobs {
			if l.Jobs[i].ID == id {
				fn(&l.Jobs[i])
				return nil
			}
		}
		return problem{ErrNotFound, "no such job"}
	})
	return err
}

// Stop ends an open job, and forgets one that has ended together with its output. What it
// wrote to its folder stays.
func (s *Service) Stop(ctx context.Context, id string) error {
	j, err := s.Job(id)
	if err != nil {
		return err
	}
	if j.open() {
		err := s.change(id, func(j *Job) {
			if j.State == Waiting {
				j.State, j.Finished = Cancelled, s.now().UTC()
			} else if j.holds() {
				j.Cancel = true
			}
		})
		s.poke()
		return err
	}
	if err := s.forget(ctx, j); err != nil {
		return err
	}
	_, err = s.jobs.Change(func(l *jobList) error {
		l.Jobs = slices.DeleteFunc(l.Jobs, func(x Job) bool { return x.ID == id })
		return nil
	})
	return err
}

func (s *Service) forget(ctx context.Context, j Job) error {
	if j.Engine == "" {
		return nil
	}
	e, _, err := s.engine(ctx, j.Engine)
	if err != nil {
		return err
	}
	return drop(ctx, e, j.container())
}

// Logs writes what a job printed.
func (s *Service) Logs(ctx context.Context, id string, o engines.LogOptions, w io.Writer) error {
	j, err := s.Job(id)
	if err != nil || j.Engine == "" || j.State == Fetching {
		return err
	}
	e, _, err := s.engine(ctx, j.Engine)
	if err != nil {
		return err
	}
	return e.Logs(ctx, j.container(), o, w)
}

// lookAtJobs follows what runs and starts what fits. turn is held.
func (s *Service) lookAtJobs(ctx context.Context) {
	for _, j := range s.jobs.Get().Jobs {
		if j.State == Running || j.State == Fetching && j.Cancel {
			s.follow(ctx, j)
		}
	}
	s.trim(ctx)
	jobs := s.jobs.Get().Jobs
	line := order(jobs)
	why := map[string]string{}
	defer func() {
		s.mu.Lock()
		s.waiting = why
		s.mu.Unlock()
	}()
	if len(line) == 0 {
		return
	}
	set, cards := s.models.Get(), s.Cards(ctx)
	behind := ""
	for _, j := range line {
		fit := suited(j, cards)
		if len(fit) < j.GPUs {
			why[j.ID] = "this host no longer has the GPUs it needs"
			continue // it can never start: others may pass
		}
		if behind != "" {
			why[j.ID] = "it waits behind " + behind
			continue
		}
		free := slices.DeleteFunc(slices.Clone(fit), func(c Card) bool { return !c.Usable || c.Job != "" || c.Models && !set.Yield })
		if len(free) < j.GPUs {
			why[j.ID] = blocker(fit, set)
			behind = j.Name
			continue
		}
		// Cards nobody uses first, then the smallest that does.
		slices.SortStableFunc(free, func(a, b Card) int {
			if a.Models != b.Models {
				if b.Models {
					return -1
				}
				return 1
			}
			return cmp.Compare(a.MemTotalMiB, b.MemTotalMiB)
		})
		take := free[:j.GPUs]
		// One maker for the whole job: its image is built for one.
		if slices.ContainsFunc(take, func(c Card) bool { return c.Vendor != take[0].Vendor }) {
			take = sameMaker(free, j.GPUs)
			if take == nil {
				why[j.ID], behind = blocker(fit, set), j.Name
				continue
			}
		}
		s.begin(ctx, j, take)
		for i := range cards {
			if slices.ContainsFunc(take, func(c Card) bool { return c.Address == cards[i].Address }) {
				cards[i].Job = j.Name
			}
		}
	}
}

func sameMaker(free []Card, n int) []Card {
	for _, v := range []string{"NVIDIA", "AMD"} {
		of := slices.DeleteFunc(slices.Clone(free), func(c Card) bool { return c.Vendor != v })
		if len(of) >= n {
			return of[:n]
		}
	}
	return nil
}

// blocker names who has the cards a job waits for.
func blocker(fit []Card, set ModelSettings) string {
	var who []string
	for _, c := range fit {
		switch {
		case c.Job != "":
			who = append(who, "the job "+c.Job)
		case c.Machine != "":
			who = append(who, "the machine "+c.Machine)
		case c.Models && !set.Yield:
			who = append(who, "the model server")
		}
	}
	slices.Sort(who)
	if who = slices.Compact(who); len(who) == 0 {
		return "not enough GPUs are free"
	}
	return "the GPU is used by " + strings.Join(who, ", ")
}

func (s *Service) end(j Job, state, msg string, code int, at time.Time) {
	if at.IsZero() {
		at = s.now()
	}
	if err := s.change(j.ID, func(j *Job) {
		if !j.open() {
			return // stopped meanwhile
		}
		j.State, j.Message, j.ExitCode, j.Finished, j.Cancel = state, msg, code, at.UTC(), false
	}); err != nil {
		s.log.Warn("GPU job", "job", j.Name, "err", err)
	}
}

// begin takes the cards for a job and starts it in the background: its image may have to be
// downloaded first, and the model server has to let go of the card.
func (s *Service) begin(ctx context.Context, j Job, cards []Card) {
	e, engine, err := s.engine(ctx, "")
	if err != nil {
		s.end(j, Failed, err.Error(), 0, time.Time{})
		return
	}
	addresses := []string{}
	for _, c := range cards {
		addresses = append(addresses, c.Address)
	}
	if err := s.change(j.ID, func(j *Job) { j.State, j.Cards, j.Engine = Fetching, addresses, engine }); err != nil {
		s.log.Warn("GPU job", "job", j.Name, "err", err)
		return
	}
	go func() {
		defer s.poke()
		if err := s.launch(ctx, e, j, cards); err != nil {
			if ctx.Err() != nil {
				return // VirtoMir stops: the next start tries again
			}
			s.end(j, Failed, err.Error(), 0, time.Time{})
		}
	}()
}

func (s *Service) launch(ctx context.Context, e engines.Engine, j Job, cards []Card) error {
	if err := pull(ctx, e, j.Image, false, func(string) {}); err != nil {
		return err
	}
	s.turn.Lock()
	defer s.turn.Unlock()
	now, err := s.Job(j.ID)
	if err != nil || now.State != Fetching || now.Cancel {
		return nil // stopped meanwhile; follow ends it
	}
	c, cancel := context.WithTimeout(ctx, 2*callTimeout)
	defer cancel()
	if slices.ContainsFunc(cards, func(c Card) bool { return c.Models }) {
		if err := drop(c, e, serverName); err != nil {
			return err
		}
	}
	a, err := s.host.Access(c, cards)
	if err != nil {
		return err
	}
	if err := drop(c, e, j.container()); err != nil { // of a start that was cut off
		return err
	}
	if _, err := start(c, e, s.jobSpec(j, a)); err != nil {
		return err
	}
	return s.change(j.ID, func(j *Job) { j.State, j.Started = Running, s.now().UTC() })
}

// follow sees how a job with cards is doing.
func (s *Service) follow(ctx context.Context, j Job) {
	ctx, cancel := context.WithTimeout(ctx, callTimeout)
	defer cancel()
	e, _, err := s.engine(ctx, j.Engine)
	if err != nil {
		return
	}
	d, ok, err := find(ctx, e, j.container())
	if err != nil {
		return // the engine does not answer: that says nothing about the job
	}
	over := j.MaxMinutes > 0 && s.now().Sub(j.Started) > time.Duration(j.MaxMinutes)*time.Minute
	switch {
	case !ok && j.Cancel:
		s.end(j, Cancelled, "", 0, time.Time{})
	case !ok:
		s.end(j, Failed, "its container was deleted", 0, time.Time{})
	case d.State == "running" || d.State == "paused" || d.State == "restarting":
		if j.State == Running && (j.Cancel || over) {
			if err := e.Action(ctx, d.ID, "stop"); err != nil {
				s.log.Warn("stop a GPU job", "job", j.Name, "err", err)
				return
			}
			if j.Cancel {
				s.end(j, Cancelled, "", 0, time.Time{})
			} else {
				s.end(j, Failed, "it ran longer than it may", 0, time.Time{})
			}
		}
	case j.Cancel:
		s.end(j, Cancelled, "", d.ExitCode, d.Finished)
	case d.ExitCode == 0:
		s.end(j, Done, "", 0, d.Finished)
	default:
		s.end(j, Failed, "", d.ExitCode, d.Finished)
	}
}

// Resume puts jobs back in the line whose start was cut off when VirtoMir stopped.
func (s *Service) Resume() {
	_, err := s.jobs.Change(func(l *jobList) error {
		for i := range l.Jobs {
			if j := &l.Jobs[i]; j.State == Fetching {
				j.State, j.Cards = Waiting, []string{}
				if j.Cancel {
					j.State, j.Finished, j.Cancel = Cancelled, s.now().UTC(), false
				}
			}
		}
		return nil
	})
	if err != nil {
		s.log.Warn("GPU jobs", "err", err)
	}
}

// trim forgets the oldest jobs that ended.
func (s *Service) trim(ctx context.Context) {
	ended := slices.DeleteFunc(s.jobs.Get().Jobs, func(j Job) bool { return j.open() })
	if len(ended) <= KeepJobs {
		return
	}
	slices.SortFunc(ended, func(a, b Job) int { return a.Finished.Compare(b.Finished) })
	for _, j := range ended[:len(ended)-KeepJobs] {
		if err := s.Stop(ctx, j.ID); err != nil {
			s.log.Warn("forget a GPU job", "job", j.Name, "err", err)
			return
		}
	}
}
