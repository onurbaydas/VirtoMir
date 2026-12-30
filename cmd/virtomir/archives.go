package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
)

// Machines as one file (docs/machine-archive.md).

const archiveExt = ".vm.tar.zst"

// stream sends body as it is, or returns the answer as it arrives; the caller closes it.
func (c *Client) stream(ctx context.Context, method, path string, body io.Reader) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, method, c.remote.URL+"/api/v1"+path, body)
	if err != nil {
		return nil, err
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/zstd")
	}
	if c.remote.Token != "" {
		req.Header.Set("Authorization", "Bearer "+c.remote.Token)
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode >= 300 {
		defer resp.Body.Close()
		raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
		var e struct{ Error string }
		if json.Unmarshal(raw, &e) != nil || e.Error == "" {
			e.Error = resp.Status
		}
		return nil, &APIError{Status: resp.StatusCode, Message: e.Error}
	}
	return resp, nil
}

func (a *app) export(ctx context.Context, c *Client, args []string) error {
	fs := flag.NewFlagSet("export", flag.ContinueOnError)
	pool := fs.String("pool", "", "write it into this pool of the host instead of here")
	rest, err := a.flags(fs, args)
	if err != nil {
		return err
	}
	if len(rest) < 1 || len(rest) > 2 || *pool != "" && len(rest) == 2 {
		return usagef("Usage: virtomir export NAME [FILE|-] | --pool POOL")
	}
	m, err := c.find(ctx, rest[0])
	if err != nil {
		return err
	}
	if err := m.here("copy it to a VirtoMir host first"); err != nil {
		return err
	}
	if *pool != "" {
		return a.follow(ctx, c, m, "/export", map[string]string{"pool": *pool})
	}
	file := m.Name + archiveExt
	if len(rest) == 2 {
		file = rest[1]
	}
	resp, err := c.stream(ctx, http.MethodGet, m.path("/export"), nil)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if file == "-" {
		_, err = io.Copy(a.out, resp.Body)
		return err
	}
	f, err := os.OpenFile(file, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	n, err := io.Copy(f, resp.Body)
	if e := f.Close(); err == nil {
		err = e
	}
	if err != nil {
		os.Remove(file) // half an archive is none
		return fmt.Errorf("the export broke off: %w", err)
	}
	a.say("%s: %s", file, size(uint64(n)))
	return nil
}

func (a *app) importFile(ctx context.Context, c *Client, args []string) error {
	fs := flag.NewFlagSet("import", flag.ContinueOnError)
	name := fs.String("name", "", "name of the machine (default: the one in the archive)")
	pool := fs.String("pool", "", "pool for its disks")
	host := fs.String("host", "", "host of the cluster it goes to")
	keep := fs.Bool("keep-identity", false, "keep its UUID and MAC addresses; the original must not run any more")
	nets := map[string]string{}
	fs.Func("network", "OLD=NEW: what a network of the archive becomes, e.g. network:lan=bridge:br0 or network:lan=none; may repeat", func(s string) error {
		from, to, ok := strings.Cut(s, "=")
		if !ok {
			return errors.New("write OLD=NEW")
		}
		nets[from] = to
		return nil
	})
	rest, err := a.flags(fs, args)
	if err != nil {
		return err
	}
	if len(rest) != 1 {
		return usagef("Usage: virtomir import FILE|- [--name NAME] [--pool POOL] [--network OLD=NEW] [--host HOST] [--keep-identity]")
	}
	at := Member{Self: true}
	if *host != "" {
		if at, err = c.member(ctx, *host); err != nil {
			return err
		}
	}
	if *pool == "" {
		pools, err := c.pools(ctx, at)
		if err != nil {
			return err
		}
		if len(pools) != 1 {
			return usagef("There are several pools; choose one with --pool: %s", strings.Join(pools, ", "))
		}
		*pool = pools[0]
	}
	in := a.in
	if rest[0] != "-" {
		f, err := os.Open(rest[0])
		if err != nil {
			return err
		}
		defer f.Close()
		in = f
	}
	// The start says what is missing before the whole file travels.
	head := make([]byte, 1<<20)
	n, err := io.ReadFull(in, head)
	if err != nil && !errors.Is(err, io.ErrUnexpectedEOF) && !errors.Is(err, io.EOF) {
		return err
	}
	resp, err := c.stream(ctx, http.MethodPost, at.path("/archives/check"), bytes.NewReader(head[:n]))
	if err != nil {
		return err
	}
	var check struct {
		Name      string
		NameTaken bool
		Missing   []string
	}
	err = json.NewDecoder(resp.Body).Decode(&check)
	resp.Body.Close()
	if err != nil {
		return err
	}
	if *name == "" && check.NameTaken {
		return usagef("A machine named %s exists already; give this one another name with --name", check.Name)
	}
	for _, m := range check.Missing {
		if nets[m] == "" {
			return usagef("This host has no %s; say what it becomes: --network %s=network:default, =bridge:br0 or =none", m, m)
		}
	}
	opts, err := json.Marshal(map[string]any{"name": *name, "pool": *pool, "networks": nets, "keepIdentity": *keep})
	if err != nil {
		return err
	}
	resp, err = c.stream(ctx, http.MethodPost, at.path("/domains/import-archive")+"?options="+url.QueryEscape(string(opts)), io.MultiReader(bytes.NewReader(head[:n]), in))
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	var made struct {
		Name  string
		Notes []string
	}
	if err := json.NewDecoder(resp.Body).Decode(&made); err != nil {
		return err
	}
	for _, note := range made.Notes {
		a.say("%s", note)
	}
	a.say("%s is there; start it with: virtomir start %s", made.Name, made.Name)
	return nil
}
