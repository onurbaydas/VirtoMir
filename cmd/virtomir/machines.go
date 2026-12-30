package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path"
	"slices"
	"strings"
	"time"

	"github.com/coder/websocket"
	"golang.org/x/term"
)

func size(bytes uint64) string {
	v, unit := float64(bytes), 0
	for v >= 1024 && unit < 5 {
		v, unit = v/1024, unit+1
	}
	return strings.TrimSuffix(fmt.Sprintf("%.1f", v), ".0") + " " + []string{"B", "KiB", "MiB", "GiB", "TiB", "PiB"}[unit]
}

func (a *app) list(ctx context.Context, c *Client, args []string) error {
	if len(args) > 0 {
		return usagef("Usage: virtomir list")
	}
	all, missing, err := c.machines(ctx)
	if err != nil {
		return err
	}
	if all == nil {
		all = []Machine{}
	}
	err = a.print(all, func(w io.Writer) {
		host := func(string) string { return "" } // no column for the only host
		if slices.ContainsFunc(all, func(m Machine) bool { return m.Host != "" }) {
			host = func(s string) string { return "\t" + s }
		}
		platform := func(string) string { return "" }
		if slices.ContainsFunc(all, func(m Machine) bool { return m.Platform != "" }) {
			platform = func(s string) string { return "\t" + s }
		}
		fmt.Fprintln(w, "NAME\tSTATE\tCPUS\tMEMORY"+host("HOST")+platform("PLATFORM"))
		for _, m := range all {
			state := m.State
			if m.Template {
				state = "template"
			}
			fmt.Fprintf(w, "%s\t%s\t%d\t%s%s%s\n", m.Name, state, m.VCPUs, size(m.MemoryKiB*1024), host(m.Host), platform(m.Platform))
		}
	})
	if err == nil && len(missing) > 0 {
		return fmt.Errorf("the list is not complete: %s did not answer", strings.Join(missing, ", "))
	}
	return err
}

func (a *app) names(ctx context.Context, c *Client, _ []string) error {
	all, _, err := c.machines(ctx)
	for _, m := range all {
		fmt.Fprintln(a.out, m.Name)
	}
	return err
}

func (a *app) one(ctx context.Context, c *Client, args []string, use string) (Machine, error) {
	if len(args) != 1 {
		return Machine{}, usagef("Usage: virtomir %s", use)
	}
	return c.find(ctx, args[0])
}

func (a *app) info(ctx context.Context, c *Client, args []string) error {
	m, err := a.one(ctx, c, args, "info NAME")
	if err != nil {
		return err
	}
	var full map[string]any
	if err := c.call(ctx, http.MethodGet, m.path(""), nil, &full); err != nil {
		return err
	}
	return a.print(full, func(w io.Writer) {
		fmt.Fprintf(w, "Name\t%s\nState\t%s\nCPUs\t%d\nMemory\t%s\nStarts with the host\t%v\nUUID\t%s\n",
			m.Name, m.State, m.VCPUs, size(m.MemoryKiB*1024), m.Autostart, m.UUID)
		if m.Host != "" {
			fmt.Fprintf(w, "Host\t%s\n", m.Host)
		}
		if m.Platform != "" {
			fmt.Fprintf(w, "Platform\t%s\n", m.Platform)
			return
		}
		var g struct {
			Connected   bool   `json:"connected"`
			OS          string `json:"os"`
			Hostname    string `json:"hostname"`
			Filesystems []struct {
				Mountpoint            string
				TotalBytes, UsedBytes uint64
			} `json:"filesystems"`
		}
		if m.State == "running" && c.call(ctx, http.MethodGet, m.path("/guest"), nil, &g) == nil && g.Connected {
			fmt.Fprintf(w, "System\t%s (%s)\n", g.OS, g.Hostname)
			for _, f := range g.Filesystems {
				fmt.Fprintf(w, "Disk use %s\t%s of %s\n", f.Mountpoint, size(f.UsedBytes), size(f.TotalBytes))
			}
		}
	})
}

// power does one action on every machine named, and goes on after one that fails.
func (a *app) power(ctx context.Context, c *Client, action string, args []string) error {
	if len(args) == 0 {
		return usagef("Name the machine")
	}
	var failed []error
	for _, name := range args {
		m, err := c.find(ctx, name)
		if err == nil {
			do := action
			if m.Platform != "" && do == "force-off" {
				do = "poweroff"
			}
			err = c.call(ctx, http.MethodPost, m.path("/actions/"+do), nil, nil)
		}
		if err != nil {
			if len(args) == 1 {
				return err
			}
			failed = append(failed, fmt.Errorf("%s: %w", name, err))
		}
	}
	return errors.Join(failed...)
}

func (a *app) create(ctx context.Context, c *Client, args []string) error {
	fs := flag.NewFlagSet("create", flag.ContinueOnError)
	fs.Usage = func() {
		fmt.Fprint(a.err, "Usage: virtomir create NAME [flags]\n\nFrom a cloud image, ready to sign in:\n  virtomir create web-1 --image debian-13 --user admin --ssh-key ~/.ssh/id_ed25519.pub --start\nFrom an installation CD:\n  virtomir create web-1 --iso debian-13.iso --disk 40 --start\n\n")
		fs.PrintDefaults()
	}
	cpus := fs.Int("cpus", 2, "virtual CPUs")
	memory := fs.Uint64("memory", 2048, "memory in `MiB`")
	disk := fs.Uint64("disk", 20, "disk in `GiB`")
	pool := fs.String("pool", "", "storage pool (default: the host's default policy, or its only pool)")
	image := fs.String("image", "", "cloud image: a `name` of the catalogue such as debian-13, a file in one of the pools, or its path")
	iso := fs.String("iso", "", "installation CD: a `file` in one of the pools, or its path")
	osName := fs.String("os", "linux", "linux, windows or other")
	firmware := fs.String("firmware", "", "uefi (default) or bios")
	network := fs.String("network", "default", "network, or none")
	bridge := fs.String("bridge", "", "bridge of the host, instead of a network")
	host := fs.String("host", "", "host of the cluster (default: the one connected to)")
	user := fs.String("user", "", "user made in a cloud image")
	key := fs.String("ssh-key", "", "public key `file` of that user")
	project := fs.String("project", "", "project it belongs to")
	start := fs.Bool("start", false, "start it")
	rest, err := a.flags(fs, args)
	if err != nil {
		return err
	}
	if len(rest) != 1 {
		return usagef("Usage: virtomir create NAME [flags]; see: virtomir create -h")
	}
	at, err := c.member(ctx, *host)
	if err != nil {
		return err
	}
	spec := map[string]any{"name": rest[0], "os": *osName, "vcpus": *cpus, "memoryMiB": *memory, "diskGiB": *disk, "start": *start}
	put := func(k, v string) {
		if v != "" {
			spec[k] = v
		}
	}
	put("firmware", *firmware)
	put("project", *project)
	if *osName == "windows" && *firmware != "bios" {
		spec["secureBoot"], spec["tpm"] = true, true
	}
	var pools []string
	if *pool == "" || *image != "" || *iso != "" {
		if pools, err = c.pools(ctx, at); err != nil {
			return err
		}
	}
	if *pool == "" && len(pools) == 1 {
		*pool = pools[0]
	}
	put("pool", *pool)
	for k, v := range map[string]string{"baseImage": *image, "iso": *iso} {
		if k == "baseImage" && v != "" {
			var known struct{ Images []struct{ ID string } }
			_ = c.call(ctx, http.MethodGet, at.path("/images"), nil, &known) // older servers have no catalogue
			if slices.ContainsFunc(known.Images, func(i struct{ ID string }) bool { return i.ID == v }) {
				put(k, "catalog:"+v)
				continue
			}
		}
		if v, err = c.imagePath(ctx, at, pools, v); err != nil {
			return err
		}
		put(k, v)
	}
	switch {
	case *bridge != "":
		spec["network"] = map[string]any{"bridge": *bridge}
	case *network != "none":
		spec["network"] = map[string]any{"network": *network}
	}
	if *user != "" || *key != "" {
		if *image == "" {
			return usagef("--user and --ssh-key are for cloud images: add --image")
		}
		ci := map[string]any{"user": *user, "hostname": rest[0]}
		if *user == "" {
			ci["user"] = "admin"
		}
		if *key != "" {
			raw, err := os.ReadFile(*key)
			if err != nil {
				return err
			}
			if strings.Contains(string(raw), "PRIVATE KEY") {
				return usagef("%s is the private key; give the public one (%s.pub)", *key, *key)
			}
			ci["sshKeys"] = strings.Split(strings.TrimSpace(string(raw)), "\n")
		} else {
			if ci["password"], err = a.secret("Password of " + fmt.Sprint(ci["user"]) + " in the machine: "); err != nil {
				return usagef("Give --ssh-key, or the password on standard input")
			}
		}
		spec["cloudInit"] = ci
	}
	// Small machines are answered at once (uuid); copying an image is a job.
	var raw json.RawMessage
	if err := c.call(ctx, http.MethodPost, at.path("/domains"), spec, &raw); err != nil {
		return err
	}
	var res struct {
		Job
		UUID       string `json:"uuid"`
		StartError string `json:"startError"`
	}
	if err := json.Unmarshal(raw, &res); err != nil {
		return err
	}
	if res.Job.ID != "" {
		j, err := c.wait(ctx, at, res.Job, func(s string) { a.say("%s", s) })
		if err != nil {
			return err
		}
		if res.UUID == "" {
			res.UUID = j.Result
		}
	}
	if err := a.print(map[string]string{"uuid": res.UUID, "name": rest[0]}, func(w io.Writer) { fmt.Fprintln(w, res.UUID) }); err != nil {
		return err
	}
	if res.StartError != "" {
		return fmt.Errorf("it was made, but did not start: %s", res.StartError)
	}
	return nil
}

func (c *Client) member(ctx context.Context, name string) (Member, error) {
	members, err := c.members(ctx)
	if err != nil {
		return Member{}, err
	}
	var names []string
	for _, m := range members {
		if name == "" && m.Self || name != "" && (m.Name == name || m.ID == name) {
			return m, nil
		}
		names = append(names, m.Name)
	}
	return Member{}, usagef("There is no host %q in the cluster: %s", name, strings.Join(names, ", "))
}

func (c *Client) pools(ctx context.Context, at Member) ([]string, error) {
	var a struct {
		Pools []struct {
			Name   string
			Active bool
		}
	}
	err := c.call(ctx, http.MethodGet, at.path("/storage/pools"), nil, &a)
	var names []string
	for _, p := range a.Pools {
		if p.Active {
			names = append(names, p.Name)
		}
	}
	return names, err
}

// imagePath finds a file by its name in the pools; a full path is taken as it is.
func (c *Client) imagePath(ctx context.Context, at Member, pools []string, name string) (string, error) {
	if name == "" || path.IsAbs(name) {
		return name, nil
	}
	var found []string
	for _, p := range pools {
		var a struct{ Volumes []struct{ Name, Path string } }
		if err := c.call(ctx, http.MethodGet, at.path("/storage/pools/"+url.PathEscape(p)+"/volumes"), nil, &a); err != nil {
			return "", err
		}
		for _, v := range a.Volumes {
			if v.Name == name {
				found = append(found, v.Path)
			}
		}
	}
	switch len(found) {
	case 0:
		return "", &notFoundError{fmt.Sprintf("No storage pool has a file named %s", name)}
	case 1:
		return found[0], nil
	}
	return "", usagef("Several pools have %s; give its path: %s", name, strings.Join(found, ", "))
}

func (a *app) delete(ctx context.Context, c *Client, args []string) error {
	fs := flag.NewFlagSet("delete", flag.ContinueOnError)
	disks := fs.Bool("disks", false, "delete its disks too")
	yes := fs.Bool("yes", false, "do not ask")
	rest, err := a.flags(fs, args)
	if err != nil {
		return err
	}
	m, err := a.one(ctx, c, rest, "delete NAME [--disks] [--yes]")
	if err != nil {
		return err
	}
	if m.Platform != "" && !*disks {
		return usagef("%s is on %s, where a machine goes together with its disks: add --disks", m.Name, m.Platform)
	}
	what, query := "Delete "+m.Name+" and keep its disks?", ""
	if *disks {
		what, query = "Delete "+m.Name+" and everything on its disks?", "?storage=remove"
		if m.Platform != "" {
			query = ""
		}
	}
	if err := a.confirm(*yes, "%s", what); err != nil {
		return err
	}
	var res struct {
		KeptVolumes []struct{ Path, Reason string }
	}
	err = c.call(ctx, http.MethodDelete, m.path("")+query, nil, &res)
	for _, v := range res.KeptVolumes {
		a.say("Kept %s: %s", v.Path, v.Reason)
	}
	return err
}

func (a *app) exec(ctx context.Context, c *Client, args []string) error {
	if len(args) > 1 && args[1] == "--" {
		args = append(args[:1:1], args[2:]...)
	}
	if len(args) < 2 {
		return usagef("Usage: virtomir exec NAME -- COMMAND...")
	}
	m, err := c.find(ctx, args[0])
	if err != nil {
		return err
	}
	if err := m.here("commands run through the guest agent only on VirtoMir's own hosts"); err != nil {
		return err
	}
	var res struct {
		ExitCode int    `json:"exitCode"`
		Stdout   string `json:"stdout"`
		Stderr   string `json:"stderr"`
	}
	if err := c.call(ctx, http.MethodPost, m.path("/guest/exec"), map[string]any{"argv": args[1:]}, &res); err != nil {
		return err
	}
	fmt.Fprint(a.out, res.Stdout)
	fmt.Fprint(a.err, res.Stderr)
	a.code = res.ExitCode
	return nil
}

func (a *app) snapshot(ctx context.Context, c *Client, args []string) error {
	fs := flag.NewFlagSet("snapshot", flag.ContinueOnError)
	yes := fs.Bool("yes", false, "do not ask")
	args, err := a.flags(fs, args)
	if err != nil {
		return err
	}
	bad := usagef("Usage: virtomir snapshot list|create|restore|delete NAME [SNAPSHOT]")
	if len(args) < 2 || len(args) > 3 {
		return bad
	}
	m, err := c.find(ctx, args[1])
	if err != nil {
		return err
	}
	name := ""
	if len(args) == 3 {
		name = args[2]
	}
	one := m.path("/snapshots/" + url.PathEscape(name))
	switch {
	case args[0] == "list" && name == "":
		var l struct {
			Snapshots []struct {
				Name    string `json:"name"`
				Parent  string `json:"parent,omitempty"`
				State   string `json:"state"`
				Created int64  `json:"created"`
				Current bool   `json:"current"`
			} `json:"snapshots"`
		}
		if m.Platform != "" {
			var d struct {
				Snapshots []struct {
					Name    string    `json:"name"`
					Created time.Time `json:"created"`
				} `json:"snapshots"`
			}
			if err := c.call(ctx, http.MethodGet, m.path(""), nil, &d); err != nil {
				return err
			}
			return a.print(d.Snapshots, func(w io.Writer) {
				fmt.Fprintln(w, "NAME\tTAKEN")
				for _, s := range d.Snapshots {
					fmt.Fprintf(w, "%s\t%s\n", s.Name, s.Created.Local().Format("2006-01-02 15:04"))
				}
			})
		}
		if err := c.call(ctx, http.MethodGet, m.path("/snapshots"), nil, &l); err != nil {
			return err
		}
		return a.print(l.Snapshots, func(w io.Writer) {
			fmt.Fprintln(w, "NAME\tTAKEN\tMACHINE WAS\tCURRENT")
			for _, s := range l.Snapshots {
				fmt.Fprintf(w, "%s\t%s\t%s\t%s\n", s.Name, time.Unix(s.Created, 0).Format("2006-01-02 15:04"), s.State, mark(s.Current))
			}
		})
	case args[0] == "create":
		if name == "" && m.Platform != "" {
			name = "snap-" + time.Now().Format("20060102-150405")
		}
		return c.call(ctx, http.MethodPost, m.path("/snapshots"), map[string]string{"name": name}, nil)
	case args[0] == "restore" && name != "":
		if err := a.confirm(*yes, "Take %s back to snapshot %s?", m.Name, name); err != nil {
			return err
		}
		var res struct{ SafetySnapshot, SafetyNote string }
		if err := c.call(ctx, http.MethodPost, one+"/revert", nil, &res); err != nil {
			return err
		}
		if res.SafetySnapshot != "" {
			a.say("The state before is kept as snapshot %s", res.SafetySnapshot)
		} else if res.SafetyNote != "" {
			a.say("%s", res.SafetyNote)
		}
		return nil
	case args[0] == "delete" && name != "":
		if err := a.confirm(*yes, "Delete snapshot %s of %s?", name, m.Name); err != nil {
			return err
		}
		return c.call(ctx, http.MethodDelete, one, nil, nil)
	}
	return bad
}

func (a *app) follow(ctx context.Context, c *Client, m Machine, path string, body any) error {
	var j Job
	if err := c.call(ctx, http.MethodPost, m.path(path), body, &j); err != nil {
		return err
	}
	_, err := c.wait(ctx, m.member, j, func(s string) { a.say("%s", s) })
	return err
}

func (a *app) backup(ctx context.Context, c *Client, args []string) error {
	m, err := a.one(ctx, c, args, "backup NAME")
	if err != nil {
		return err
	}
	return a.follow(ctx, c, m, "/backup", map[string]any{})
}

func (a *app) migrate(ctx context.Context, c *Client, args []string) error {
	fs := flag.NewFlagSet("migrate", flag.ContinueOnError)
	pool := fs.String("pool", "", "pool on the other host (a machine that is off)")
	force := fs.Bool("force", false, "move although a placement rule prefers otherwise")
	rest, err := a.flags(fs, args)
	if err != nil {
		return err
	}
	if len(rest) != 2 {
		return usagef("Usage: virtomir migrate NAME HOST [--pool POOL] [--force]")
	}
	m, err := c.find(ctx, rest[0])
	if err != nil {
		return err
	}
	if m.Platform != "" { // to another host of the same platform
		if *pool != "" || *force {
			return m.here("--pool and --force are for machines of VirtoMir's own hosts")
		}
		return a.follow(ctx, c, m, "/migrate", map[string]any{"node": rest[1]})
	}
	to, err := c.member(ctx, rest[1])
	if err != nil {
		return err
	}
	if *pool == "" && m.State != "running" {
		pools, err := c.pools(ctx, to)
		if err != nil {
			return err
		}
		if len(pools) != 1 {
			return usagef("%s has several pools; choose one with --pool: %s", to.Name, strings.Join(pools, ", "))
		}
		*pool = pools[0]
	}
	return a.follow(ctx, c, m, "/move", map[string]any{"host": to.ID, "pool": *pool, "force": *force})
}

func (a *app) host(ctx context.Context, c *Client, _ []string) error {
	var h struct {
		Hostname          string `json:"hostname"`
		Hypervisor        string `json:"hypervisor"`
		HypervisorVersion string `json:"hypervisorVersion"`
		LibvirtVersion    string `json:"libvirtVersion"`
		CPUModel          string `json:"cpuModel"`
		CPUs              int    `json:"cpus"`
		MemoryKiB         uint64 `json:"memoryKiB"`
	}
	if err := c.call(ctx, http.MethodGet, "/host", nil, &h); err != nil {
		return err
	}
	return a.print(h, func(w io.Writer) {
		fmt.Fprintf(w, "Name\t%s\nCPUs\t%d (%s)\nMemory\t%s\nHypervisor\t%s %s\nlibvirt\t%s\n", h.Hostname, h.CPUs, h.CPUModel, size(h.MemoryKiB*1024), h.Hypervisor, h.HypervisorVersion, h.LibvirtVersion)
	})
}

func (a *app) cluster(ctx context.Context, c *Client, _ []string) error {
	members, err := c.members(ctx)
	if err != nil {
		return err
	}
	if members[0].ID == "" {
		return errors.New("this VirtoMir is not part of a cluster")
	}
	return a.print(members, func(w io.Writer) {
		fmt.Fprintln(w, "NAME\tADDRESS\tVERSION\tSTATUS")
		for _, m := range members {
			status := "ok"
			if !m.Reachable {
				status = "not reachable: " + m.Error
			}
			fmt.Fprintf(w, "%s\t%s\t%s\t%s\n", m.Name, m.Address, m.Version, status)
		}
	})
}

// console connects the terminal to the machine's serial console.
func (a *app) console(ctx context.Context, c *Client, args []string) error {
	m, err := a.one(ctx, c, args, "console NAME")
	if err != nil {
		return err
	}
	if m.State != "running" {
		return fmt.Errorf("%s is not running", m.Name)
	}
	console := "/console/serial"
	if m.Platform != "" {
		console = "/console"
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	ws, _, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(c.remote.URL, "http")+"/api/v1"+m.path(console), &websocket.DialOptions{
		HTTPClient: c.http,
		HTTPHeader: http.Header{"Authorization": {"Bearer " + c.remote.Token}},
	})
	if err != nil {
		return err
	}
	ws.SetReadLimit(1 << 20)
	conn := websocket.NetConn(ctx, ws, websocket.MessageBinary)
	defer conn.Close()
	if f, ok := a.in.(*os.File); ok && a.tty {
		old, err := term.MakeRaw(int(f.Fd()))
		if err != nil {
			return err
		}
		defer func() { _ = term.Restore(int(f.Fd()), old) }()
	}
	a.say("Connected to %s. Ctrl+] leaves; press Enter if nothing shows.\r", m.Name)
	done := make(chan error, 2)
	go func() {
		_, err := io.Copy(a.out, conn)
		done <- err
	}()
	go func() {
		buf := make([]byte, 1024)
		for {
			n, err := a.in.Read(buf)
			keys := buf[:n]
			leave := strings.IndexByte(string(keys), 0x1d) // Ctrl+]
			if leave >= 0 {
				keys = keys[:leave]
			}
			if _, werr := conn.Write(keys); werr != nil && len(keys) > 0 {
				return // the reader reports why
			}
			if leave >= 0 {
				done <- nil
				return
			}
			if err != nil { // the end of piped input; what the machine says still counts
				return
			}
		}
	}()
	err = <-done
	var closed websocket.CloseError
	if errors.As(err, &closed) {
		if closed.Reason != "" {
			return errors.New(closed.Reason)
		}
		return nil
	}
	return err
}
