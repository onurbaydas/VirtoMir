package main

import (
	"context"
	"crypto/rand"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/onurbaydas/virtomir/internal/attest"
)

const attestUsage = "attest [HOST...] [--accept] [--yes] | attest machine NAME [--accept] [--yes]"

// askedHost has a host prove its start to this computer.
type askedHost struct {
	c *Client
	m Member
}

type hostProof struct {
	NoTPM    string           `json:"noTpm"`
	Identity *attest.Identity `json:"identity"`
	Evidence *attest.Evidence `json:"evidence"`
}

func (h askedHost) call(ctx context.Context, method, path string, in any) (hostProof, error) {
	var out hostProof
	err := h.c.call(ctx, method, h.m.path("/attestation"+path), in, &out)
	var e *APIError
	switch {
	case errors.As(err, &e):
		return out, fmt.Errorf("%w: %w", attest.ErrRefused, err)
	case err != nil:
		return out, err
	case out.NoTPM != "":
		return out, attest.ErrNoTPM
	}
	return out, nil
}

func (h askedHost) Identity(ctx context.Context) (attest.Identity, error) {
	out, err := h.call(ctx, http.MethodGet, "/identity", nil)
	if err == nil && out.Identity == nil {
		err = attest.ErrRefused
	}
	if err != nil {
		return attest.Identity{}, err
	}
	return *out.Identity, nil
}

func (h askedHost) Prove(ctx context.Context, c attest.Challenge) (attest.Evidence, error) {
	out, err := h.call(ctx, http.MethodPost, "/prove", c)
	if err == nil && out.Evidence == nil {
		err = attest.ErrRefused
	}
	if err != nil {
		return attest.Evidence{}, err
	}
	return *out.Evidence, nil
}

// attest checks hosts and machines from this computer, which remembers by itself what it saw:
// that also works for a single host, and when the whole cluster is in doubt.
func (a *app) attest(ctx context.Context, c *Client, args []string) error {
	fs := flag.NewFlagSet("attest", flag.ContinueOnError)
	accept := fs.Bool("accept", false, "take what runs now for good")
	yes := fs.Bool("yes", false, "do not ask")
	args, err := a.flags(fs, args)
	if err != nil {
		return err
	}
	p, err := configPath()
	if err != nil {
		return err
	}
	k, err := attest.Open(filepath.Join(filepath.Dir(p), "attestation.json"))
	if err != nil {
		return fmt.Errorf("what was seen before cannot be read: %w", err)
	}
	if len(args) > 0 && args[0] == "machine" {
		if len(args) != 2 {
			return usagef("Usage: virtomir %s", attestUsage)
		}
		return a.attestMachine(ctx, c, k, args[1], *accept, *yes)
	}
	ms, err := c.members(ctx)
	if err != nil {
		return err
	}
	for _, n := range args {
		if !slices.ContainsFunc(ms, func(m Member) bool { return m.Name == n }) {
			return &notFoundError{fmt.Sprintf("There is no host %q; see: virtomir cluster", n)}
		}
	}
	all := []attest.Status{}
	for _, m := range ms {
		if len(args) > 0 && !slices.Contains(args, m.Name) {
			continue
		}
		id, name := m.ID, m.Name
		if id == "" {
			id, name = c.remote.URL, c.remote.URL
		}
		one, cancel := context.WithTimeout(ctx, time.Minute)
		s := k.Check(one, id, name, askedHost{c, m})
		cancel()
		if *accept && (s.State == attest.Changed || s.State == attest.Other) {
			if err := a.confirm(*yes, "%s: %s. Take it for good?", s.Name, attestWords(s)); err != nil {
				return err
			}
			if err := k.Accept(id, s.TPM, s.Digest, ""); err != nil {
				return err
			}
			s.State, s.Parts, s.New, s.Gone = attest.Trusted, nil, nil, nil
		}
		all = append(all, s)
	}
	if err := a.print(all, func(w io.Writer) {
		fmt.Fprintln(w, "HOST\tSTATE\tSECURE BOOT\tWHAT")
		for _, s := range all {
			fmt.Fprintf(w, "%s\t%s\t%s\t%s\n", s.Name, s.State, s.SecureBoot, attestWords(s))
			for _, l := range s.New {
				fmt.Fprintf(w, "\t\t\tnow: %s\n", l.Text)
			}
			for _, l := range s.Gone {
				fmt.Fprintf(w, "\t\t\tbefore: %s\n", l.Text)
			}
		}
	}); err != nil {
		return err
	}
	if slices.ContainsFunc(all, attest.Status.Bad) {
		return errors.New("not every host could be trusted")
	}
	return nil
}

func attestWords(s attest.Status) string {
	switch s.State {
	case attest.Trusted:
		return "started what it started before"
	case attest.Changed:
		return "started something else than before (" + strings.Join(s.Parts, ", ") + ")"
	case attest.Other:
		return "another TPM answers than before"
	case attest.Unmeasured:
		return "its firmware writes nothing into the TPM"
	}
	return s.Why
}

func (a *app) attestMachine(ctx context.Context, c *Client, k *attest.Keeper, name string, accept, yes bool) error {
	m, err := c.find(ctx, name)
	if err != nil {
		return err
	}
	nonce := make([]byte, attest.NonceSize)
	if _, err := rand.Read(nonce); err != nil {
		return err
	}
	var out struct {
		Report attest.Report `json:"report"`
	}
	if err := c.call(ctx, http.MethodPost, m.path("/attestation"), map[string]any{"nonce": nonce}, &out); err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	p, err := attest.NewJudge(&http.Client{Timeout: 20 * time.Second}).Verify(ctx, out.Report, nonce)
	s, err := k.Machine(m.UUID, p, err)
	if err != nil {
		return err
	}
	if accept && s.State == attest.Changed {
		if err := a.confirm(yes, "%s started something else than before (%s). Take it for good?", m.Name, strings.Join(s.Parts, ", ")); err != nil {
			return err
		}
		if err := k.AcceptMachine(m.UUID, p); err != nil {
			return err
		}
		s.State, s.Parts = attest.Trusted, nil
	}
	if err := a.print(s, func(w io.Writer) {
		fmt.Fprintf(w, "Machine\t%s\nState\t%s\n", m.Name, s.State)
		if s.Why != "" {
			fmt.Fprintf(w, "Why\t%s\n", s.Why)
		}
		if len(s.Parts) > 0 {
			fmt.Fprintf(w, "Changed\t%s\n", strings.Join(s.Parts, ", "))
		}
		if s.Proven != nil {
			fmt.Fprintf(w, "Protected by\t%s\nFirmware\t%s\n", p.Kind, p.Parts[attest.Firmware])
			if v := p.Parts[attest.Kernel]; v != "" {
				fmt.Fprintf(w, "Kernel\t%s\n", v)
			}
			for _, x := range p.Warnings {
				fmt.Fprintf(w, "Note\t%s\n", x)
			}
		}
	}); err != nil {
		return err
	}
	if s.State != attest.Trusted {
		return errors.New("the machine cannot be trusted")
	}
	return nil
}
