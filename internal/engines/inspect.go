package engines

import (
	"cmp"
	"net/netip"
	"slices"
	"strconv"
	"strings"
	"time"
)

func validIP(s string) bool { _, err := netip.ParseAddr(s); return err == nil }

// inspect is a container as Docker describes it; Podman's compatible API and nerdctl's
// "dockercompat" mode answer the same shape.
type inspect struct {
	ID      string   `json:"Id"`
	Name    string   `json:"Name"`
	Created string   `json:"Created"`
	Path    string   `json:"Path"`
	Args    []string `json:"Args"`
	Image   string   `json:"Image"`
	State   struct {
		Status     string `json:"Status"`
		ExitCode   int    `json:"ExitCode"`
		StartedAt  string `json:"StartedAt"`
		FinishedAt string `json:"FinishedAt"`
		Health     *struct {
			Status string `json:"Status"`
		} `json:"Health"`
	} `json:"State"`
	Config struct {
		Image    string            `json:"Image"`
		Hostname string            `json:"Hostname"`
		User     string            `json:"User"`
		Tty      bool              `json:"Tty"`
		Env      []string          `json:"Env"`
		Cmd      []string          `json:"Cmd"`
		Labels   map[string]string `json:"Labels"`
	} `json:"Config"`
	HostConfig struct {
		NetworkMode   string `json:"NetworkMode"`
		Privileged    bool   `json:"Privileged"`
		Memory        int64  `json:"Memory"`
		NanoCPUs      int64  `json:"NanoCpus"`
		CPUQuota      int64  `json:"CpuQuota"`
		CPUPeriod     int64  `json:"CpuPeriod"`
		RestartPolicy struct {
			Name string `json:"Name"`
		} `json:"RestartPolicy"`
	} `json:"HostConfig"`
	Mounts []struct {
		Type        string `json:"Type"`
		Name        string `json:"Name"`
		Source      string `json:"Source"`
		Destination string `json:"Destination"`
		RW          bool   `json:"RW"`
	} `json:"Mounts"`
	NetworkSettings struct {
		Ports map[string][]struct {
			HostIP   string `json:"HostIp"`
			HostPort string `json:"HostPort"`
		} `json:"Ports"`
		Networks map[string]*struct {
			IPAddress string `json:"IPAddress"`
		} `json:"Networks"`
	} `json:"NetworkSettings"`
}

// when reads the engines' time stamps; "0001-01-01…" and "" are the zero time.
func when(s string) time.Time {
	t, err := time.Parse(time.RFC3339Nano, s)
	if err != nil || t.Year() <= 1 {
		return time.Time{}
	}
	return t.UTC()
}

func state(s string) string {
	switch s = strings.ToLower(s); s {
	case "created", "running", "paused", "restarting", "exited", "dead":
		return s
	case "stopped": // containerd, Podman
		return "exited"
	case "initialized", "configured": // Podman before the first start
		return "created"
	}
	return "unknown"
}

func composeOf(l map[string]string) (stack, service string) {
	stack = cmp.Or(l["com.docker.compose.project"], l["io.podman.compose.project"])
	return stack, cmp.Or(l["com.docker.compose.service"], l["io.podman.compose.service"])
}

func (i inspect) container(engine string) Container {
	c := Container{Engine: engine, ID: i.ID, Name: strings.TrimPrefix(i.Name, "/"), Image: ShortRef(cmp.Or(i.Config.Image, i.Image)),
		State: state(i.State.Status), ExitCode: i.State.ExitCode, Created: when(i.Created), Ports: []Port{}}
	if c.State == "running" {
		c.ExitCode = 0
	}
	if i.State.Health != nil && i.State.Health.Status != "none" {
		c.Health = i.State.Health.Status
	}
	c.Stack, c.Service = composeOf(i.Config.Labels)
	c.ManagedBy = managedBy(i.Config.Labels, c.Name)
	for spec, hosts := range i.NetworkSettings.Ports {
		port, proto, _ := strings.Cut(spec, "/")
		n, err := strconv.Atoi(port)
		if err != nil {
			continue
		}
		p := Port{ContainerPort: n, Protocol: cmp.Or(proto, "tcp")}
		if len(hosts) == 0 {
			c.Ports = append(c.Ports, p)
		}
		for _, h := range hosts {
			p.HostIP = h.HostIP
			p.HostPort, _ = strconv.Atoi(h.HostPort)
			c.Ports = append(c.Ports, p)
		}
	}
	c.Ports = tidyPorts(c.Ports)
	return c
}

// tidyPorts sorts the ports and shows a port published on every IPv4 and IPv6 address once.
func tidyPorts(ps []Port) []Port {
	out := []Port{}
	for _, p := range ps {
		if p.HostIP == "0.0.0.0" || p.HostIP == "::" {
			p.HostIP = ""
		}
		if !slices.Contains(out, p) {
			out = append(out, p)
		}
	}
	slices.SortFunc(out, func(a, b Port) int {
		return cmp.Or(cmp.Compare(a.ContainerPort, b.ContainerPort), cmp.Compare(a.Protocol, b.Protocol), cmp.Compare(a.HostPort, b.HostPort), cmp.Compare(a.HostIP, b.HostIP))
	})
	return out
}

func (i inspect) detail(engine string) Detail {
	d := Detail{Container: i.container(engine), Started: when(i.State.StartedAt), Finished: when(i.State.FinishedAt),
		Env: append([]string{}, i.Config.Env...), Arguments: append([]string{}, i.Config.Cmd...), Labels: map[string]string{}, Mounts: []Mount{}, Networks: []Attachment{},
		Hostname: i.Config.Hostname, User: i.Config.User, Privileged: i.HostConfig.Privileged,
		HostNetwork: i.HostConfig.NetworkMode == "host",
		Settings:    Settings{Restart: cmp.Or(i.HostConfig.RestartPolicy.Name, "no"), MemoryMiB: i.HostConfig.Memory >> 20}}
	d.Command = []string{}
	if i.Path != "" {
		d.Command = append([]string{i.Path}, i.Args...)
	}
	for k, v := range i.Config.Labels {
		d.Labels[k] = v
	}
	if i.HostConfig.NanoCPUs > 0 {
		d.CPUs = float64(i.HostConfig.NanoCPUs) / 1e9
	} else if i.HostConfig.CPUQuota > 0 {
		d.CPUs = float64(i.HostConfig.CPUQuota) / float64(cmp.Or(i.HostConfig.CPUPeriod, 100000))
	}
	for _, m := range i.Mounts {
		src := m.Source
		if m.Type == "volume" && m.Name != "" {
			src = m.Name
		}
		d.Mounts = append(d.Mounts, Mount{Type: m.Type, Source: src, Target: m.Destination, ReadOnly: !m.RW})
	}
	slices.SortFunc(d.Mounts, func(a, b Mount) int { return cmp.Compare(a.Target, b.Target) })
	for name, n := range i.NetworkSettings.Networks {
		a := Attachment{Name: name}
		if n != nil {
			a.Address = n.IPAddress
		}
		d.Networks = append(d.Networks, a)
	}
	slices.SortFunc(d.Networks, func(a, b Attachment) int { return cmp.Compare(a.Name, b.Name) })
	return d
}

// MaskEnv hides the values of environment variables: images are commonly given their
// passwords this way, and only admins may read them.
func (d *Detail) MaskEnv() {
	for i, e := range d.Env {
		if k, _, ok := strings.Cut(e, "="); ok {
			d.Env[i] = k + "=••••••••"
		}
	}
}
