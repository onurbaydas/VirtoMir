package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strings"
)

// OS is an operating system VirtoMir manages: a host, one of its machines or a server over SSH.
type OS struct {
	Host    string `json:"host,omitempty" yaml:"host,omitempty"`
	ID      string `json:"id" yaml:"id"`
	Name    string `json:"name" yaml:"name"`
	Kind    string `json:"kind" yaml:"kind"`
	State   string `json:"state,omitempty" yaml:"state,omitempty"`
	Way     string `json:"way" yaml:"way"`
	Address string `json:"address,omitempty" yaml:"address,omitempty"`
	User    string `json:"user,omitempty" yaml:"user,omitempty"`
	Entry   string `json:"entry,omitempty" yaml:"entry,omitempty"`

	member Member
}

func (o OS) path(p string) string { return o.member.path("/servers/" + url.PathEscape(o.ID) + p) }

func (c *Client) systems(ctx context.Context) ([]OS, error) {
	ms, err := c.members(ctx)
	if err != nil {
		return nil, err
	}
	all := []OS{}
	for _, m := range ms {
		var a struct {
			Servers []OS `json:"servers"`
		}
		if !m.Reachable {
			continue
		}
		if err := c.call(ctx, http.MethodGet, m.path("/servers"), nil, &a); err != nil {
			if m.Self {
				return nil, err
			}
			continue // an older member
		}
		for _, o := range a.Servers {
			o.member = m
			if len(ms) > 1 {
				o.Host = m.Name
			}
			all = append(all, o)
		}
	}
	return all, nil
}

// system finds one by its name, HOST/NAME or ID; "host" is the host that answers.
func (c *Client) system(ctx context.Context, name string) (OS, error) {
	all, err := c.systems(ctx)
	if err != nil {
		return OS{}, err
	}
	var hits []OS
	for _, o := range all {
		if name == "host" && o.Kind == "host" && o.member.Self {
			return o, nil
		}
		if o.Name == name || o.ID == name && o.ID != "host" || o.Host != "" && o.Host+"/"+o.Name == name {
			hits = append(hits, o)
		}
	}
	switch len(hits) {
	case 0:
		return OS{}, &notFoundError{fmt.Sprintf("There is no server %q; see: virtomir server list", name)}
	case 1:
		return hits[0], nil
	}
	return OS{}, usagef("More than one server is called %s; write HOST/NAME or its ID from: virtomir --format json server list", name)
}

type service struct {
	Name        string `json:"name" yaml:"name"`
	Active      string `json:"active" yaml:"active"`
	Sub         string `json:"sub" yaml:"sub"`
	Startup     string `json:"startup" yaml:"startup"`
	Description string `json:"description" yaml:"description"`
}

const serverUsage = "Usage: virtomir server list | info NAME | services NAME [--failed] | service NAME ACTION UNIT | updates NAME | update NAME... [--security] | run NAME... -- COMMAND | containers NAME | add [USER@]ADDRESS [--name NAME] | remove NAME"

func (a *app) server(ctx context.Context, c *Client, args []string) error {
	if len(args) == 0 {
		args = []string{"list"}
	}
	sub, args := args[0], args[1:]
	fs := flag.NewFlagSet("server "+sub, flag.ContinueOnError)
	failed, security, yes, label := false, false, false, ""
	switch sub {
	case "run":
		return a.serverRun(ctx, c, args)
	case "services":
		fs.BoolVar(&failed, "failed", false, "only those that failed")
	case "update":
		fs.BoolVar(&security, "security", false, "only security updates")
		fs.BoolVar(&yes, "yes", false, "do not ask")
	case "add":
		fs.StringVar(&label, "name", "", "what to call it")
		fs.BoolVar(&yes, "yes", false, "trust its identity without asking")
	case "remove":
		fs.BoolVar(&yes, "yes", false, "do not ask")
	}
	args, err := a.flags(fs, args)
	if err != nil {
		return err
	}
	want := map[string]int{"list": 0, "info": 1, "services": 1, "service": 3, "updates": 1, "containers": 1, "add": 1, "remove": 1}
	if n, ok := want[sub]; sub != "update" && (!ok || n != len(args)) || sub == "update" && len(args) == 0 {
		return usagef("%s", serverUsage)
	}
	switch sub {
	case "list":
		all, err := c.systems(ctx)
		if err != nil {
			return err
		}
		return a.print(all, func(w io.Writer) {
			fmt.Fprintln(w, "NAME\tKIND\tSTATE\tREACHED BY\tHOST")
			for _, o := range all {
				way := map[string]string{"local": "itself", "agent": "guest agent", "ssh": "ssh " + o.User + "@" + o.Address}[o.Way]
				fmt.Fprintf(w, "%s\t%s\t%s\t%s\t%s\n", o.Name, o.Kind, o.State, way, o.Host)
			}
		})
	case "add":
		return a.serverAdd(ctx, c, args[0], label, yes)
	case "update":
		return a.serverUpdate(ctx, c, args, security, yes)
	}
	o, err := c.system(ctx, args[0])
	if err != nil {
		return err
	}
	switch sub {
	case "info":
		var y map[string]any
		if err := c.call(ctx, http.MethodGet, o.path("/system"), nil, &y); err != nil {
			return err
		}
		return a.print(y, func(w io.Writer) {
			num := func(k string) uint64 { n, _ := y[k].(float64); return uint64(n) }
			fmt.Fprintf(w, "Host name\t%v\nSystem\t%v\nKernel\t%v\nUp since\t%v\nProcessors\t%v\nMemory\t%s of %s used\n", y["hostname"], y["os"], y["kernel"], y["boot"], y["cpus"], size(num("memoryUsedBytes")), size(num("memoryBytes")))
			ds, _ := y["disks"].([]any)
			for _, d := range ds {
				if m, ok := d.(map[string]any); ok {
					used, _ := m["usedBytes"].(float64)
					total, _ := m["totalBytes"].(float64)
					fmt.Fprintf(w, "Disk %v\t%s of %s used\n", m["path"], size(uint64(used)), size(uint64(total)))
				}
			}
			if f, _ := y["failedUnits"].([]any); len(f) > 0 {
				fmt.Fprintf(w, "Failed services\t%s\n", strings.Trim(fmt.Sprint(f), "[]"))
			}
			if y["rebootRequired"] == true {
				fmt.Fprintln(w, "Restart\twanted by an update")
			}
		})
	case "services":
		var l struct {
			Units []service `json:"units"`
		}
		if err := c.call(ctx, http.MethodGet, o.path("/units?type=service"), nil, &l); err != nil {
			return err
		}
		us := l.Units
		if failed {
			us = slices.DeleteFunc(us, func(u service) bool { return u.Active != "failed" })
		}
		return a.print(us, func(w io.Writer) {
			fmt.Fprintln(w, "SERVICE\tSTATE\tAT BOOT\tDESCRIPTION")
			for _, u := range us {
				fmt.Fprintf(w, "%s\t%s (%s)\t%s\t%s\n", u.Name, u.Active, u.Sub, u.Startup, u.Description)
			}
		})
	case "service":
		if !slices.Contains([]string{"start", "stop", "restart", "reload", "enable", "disable"}, args[1]) {
			return usagef("A service can start, stop, restart, reload, enable or disable")
		}
		unit := args[2]
		if !strings.Contains(unit, ".") {
			unit += ".service"
		}
		return c.call(ctx, http.MethodPost, o.path("/units/"+url.PathEscape(unit)+"/actions/"+args[1]), nil, nil)
	case "updates":
		var u struct {
			Packages []struct {
				Name     string `json:"name" yaml:"name"`
				Version  string `json:"version" yaml:"version"`
				New      string `json:"newVersion" yaml:"newVersion"`
				Security bool   `json:"security" yaml:"security"`
			} `json:"packages"`
		}
		if err := c.call(ctx, http.MethodGet, o.path("/packages/updates"), nil, &u); err != nil {
			return err
		}
		return a.print(u.Packages, func(w io.Writer) {
			fmt.Fprintln(w, "PACKAGE\tINSTALLED\tNEW\tSECURITY")
			for _, p := range u.Packages {
				fmt.Fprintf(w, "%s\t%s\t%s\t%s\n", p.Name, p.Version, p.New, mark(p.Security))
			}
		})
	case "containers":
		var l struct {
			Containers []struct {
				Engine string `json:"engine" yaml:"engine"`
				ID     string `json:"id" yaml:"id"`
				Name   string `json:"name" yaml:"name"`
				Image  string `json:"image" yaml:"image"`
				State  string `json:"state" yaml:"state"`
			} `json:"containers"`
		}
		if err := c.call(ctx, http.MethodGet, o.member.path("/containers?server="+url.QueryEscape(o.ID)), nil, &l); err != nil {
			return err
		}
		return a.print(l.Containers, func(w io.Writer) {
			fmt.Fprintln(w, "NAME\tSTATE\tIMAGE\tENGINE")
			for _, x := range l.Containers {
				fmt.Fprintf(w, "%s\t%s\t%s\t%s\n", x.Name, x.State, x.Image, x.Engine)
			}
		})
	}
	// remove
	if o.Entry == "" {
		return usagef("%s is not reached over SSH, so there is nothing to forget", o.Name)
	}
	if err := a.confirm(yes, "Forget how to sign in to %s?", o.Name); err != nil {
		return err
	}
	return c.call(ctx, http.MethodDelete, o.member.path("/servers/"+url.PathEscape(o.Entry)), nil, nil)
}

func (a *app) serverUpdate(ctx context.Context, c *Client, names []string, security, yes bool) error {
	var all []OS
	for _, n := range names {
		o, err := c.system(ctx, n)
		if err != nil {
			return err
		}
		all = append(all, o)
	}
	action, what := "upgrade", "all updates"
	if security {
		action, what = "security", "the security updates"
	}
	if err := a.confirm(yes, "Install %s on %s?", what, strings.Join(names, ", ")); err != nil {
		return err
	}
	var bad error
	for _, o := range all {
		var j Job
		err := c.call(ctx, http.MethodPost, o.path("/packages/"+action), map[string]any{"names": []string{}}, &j)
		if err == nil {
			_, err = c.wait(ctx, o.member, j, func(s string) { a.say("%s: %s", o.Name, s) })
		}
		if err != nil {
			bad = errors.Join(bad, fmt.Errorf("%s: %w", o.Name, err))
		}
	}
	return bad
}

// serverRun runs a line of a shell on one or more servers. With one, its output and exit code
// are the command's own; with more, every line says whose it is.
func (a *app) serverRun(ctx context.Context, c *Client, args []string) error {
	i := slices.Index(args, "--")
	if i < 1 || i == len(args)-1 {
		return usagef("Usage: virtomir server run NAME... -- COMMAND")
	}
	command := strings.Join(args[i+1:], " ")
	var all []OS
	for _, n := range args[:i] {
		o, err := c.system(ctx, n)
		if err != nil {
			return err
		}
		all = append(all, o)
	}
	var bad error
	for _, o := range all {
		var r struct {
			Output string `json:"output"`
			Code   int    `json:"code"`
		}
		if err := c.call(ctx, http.MethodPost, o.path("/run"), map[string]string{"command": command}, &r); err != nil {
			bad = errors.Join(bad, fmt.Errorf("%s: %w", o.Name, err))
			continue
		}
		a.code = max(a.code, r.Code)
		if len(all) == 1 {
			fmt.Fprint(a.out, r.Output)
			continue
		}
		for l := range strings.Lines(r.Output) {
			fmt.Fprintf(a.out, "%s: %s\n", o.Name, strings.TrimRight(l, "\n"))
		}
		if r.Code != 0 {
			a.say("%s: exit code %d", o.Name, r.Code)
		}
	}
	return bad
}

func (a *app) serverAdd(ctx context.Context, c *Client, at, label string, yes bool) error {
	user, address, ok := strings.Cut(at, "@")
	if !ok {
		user, address = "root", at
	}
	password, err := a.password("Password of " + user + " (empty: this host's key is there already): ")
	if err != nil {
		return err
	}
	b := map[string]string{"address": address, "user": user, "name": label, "password": password}
	err = c.call(ctx, http.MethodPost, "/servers", b, nil)
	var e *APIError
	if !errors.As(err, &e) || e.Code != "fingerprint" {
		return err
	}
	a.say("%s shows the SSH identity %s\nCompare it on the server: ssh-keygen -lf /etc/ssh/ssh_host_ed25519_key.pub", address, e.Fingerprint)
	if err := a.confirm(yes, "Is it the same?"); err != nil {
		return err
	}
	b["fingerprint"] = e.Fingerprint
	return c.call(ctx, http.MethodPost, "/servers", b, nil)
}
