package envs

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"path"
	"strings"
	"time"
)

// ErrSignature is a webhook call nobody with the secret made.
var ErrSignature = errors.New("the signature is wrong")

// Push is what a webhook says happened to a branch.
type Push struct {
	Repo, Branch, Commit, Delivery string
	Deleted                        bool
}

// ParseHook checks who calls and reads the call. ok is false for events that need nothing.
func ParseHook(provider, secret string, h http.Header, body []byte) (p Push, ok bool, err error) {
	if secret == "" {
		return p, false, ErrSignature
	}
	var event string
	switch provider {
	case "github":
		mac := hmac.New(sha256.New, []byte(secret))
		mac.Write(body)
		got, err := hex.DecodeString(strings.TrimPrefix(h.Get("X-Hub-Signature-256"), "sha256="))
		if err != nil || !hmac.Equal(got, mac.Sum(nil)) {
			return p, false, ErrSignature
		}
		event, p.Delivery = h.Get("X-GitHub-Event"), h.Get("X-GitHub-Delivery")
	case "gitlab": // sends the secret itself
		if subtle.ConstantTimeCompare([]byte(h.Get("X-Gitlab-Token")), []byte(secret)) != 1 {
			return p, false, ErrSignature
		}
		if h.Get("X-Gitlab-Event") == "Push Hook" {
			event = "push"
		}
		p.Delivery = orStr(h.Get("X-Gitlab-Event-UUID"), h.Get("Idempotency-Key"))
	default:
		return p, false, ErrSignature
	}
	if event != "push" {
		return p, false, nil
	}
	var b struct {
		Ref        string `json:"ref"`
		After      string `json:"after"`
		Repository struct {
			FullName string `json:"full_name"`
		} `json:"repository"`
		Project struct {
			Path string `json:"path_with_namespace"`
		} `json:"project"`
	}
	if err := json.Unmarshal(body, &b); err != nil {
		return p, false, invalidf("the call is not JSON; choose application/json as its content type")
	}
	branch, isBranch := strings.CutPrefix(b.Ref, "refs/heads/")
	if !isBranch { // a tag
		return p, false, nil
	}
	p.Repo, p.Branch, p.Commit = orStr(b.Repository.FullName, b.Project.Path), branch, b.After
	// These reach a shell in a machine: nothing but the plain characters of a name.
	if !repoRE.MatchString(p.Repo) || !branchRE.MatchString(p.Branch) || !commitRE.MatchString(p.Commit) {
		return p, false, invalidf("the name of the repository or branch has characters that are not supported")
	}
	p.Deleted = strings.Trim(p.Commit, "0") == ""
	return p, true, nil
}

// HandlePush makes, refreshes or deletes the copy of a branch. The work is nil when there is
// nothing to do; say tells why.
func (e *Engine) HandlePush(ctx context.Context, env Environment, p Push) (c Copy, w Work, say string, err error) {
	h := env.Hook
	if h == nil || !h.Enabled {
		return c, nil, "", refusedf("the webhook of this environment is off")
	}
	if !strings.EqualFold(p.Repo, h.Repo) {
		return c, nil, "", refusedf("this webhook is for %s", h.Repo)
	}
	if h.Branches != "" {
		if m, err := path.Match(h.Branches, p.Branch); err != nil || !m {
			return c, nil, "the branch does not match " + h.Branches, nil
		}
	}
	for _, o := range e.Store.Copies() {
		if o.Environment != env.ID || o.Branch != p.Branch || o.State == Failed {
			continue
		}
		if p.Deleted {
			c, w, err = e.Delete(o.ID)
			return c, w, "deleting the branch's copy", err
		}
		if o.State == Creating { // its script takes the newest commit
			c, err = e.Store.updateCopy(o.ID, func(c *Copy) { c.Commit = p.Commit })
			return c, nil, "the copy is being made", err
		}
		if err := standing(o); err != nil {
			return c, nil, "", err
		}
		last := o.Created.Add(time.Duration(env.Limits.hours()) * time.Hour)
		to := e.now().UTC().Add(time.Duration(h.Hours) * time.Hour)
		if to.After(last) {
			to = last
		}
		c, err = e.Store.updateCopy(o.ID, func(c *Copy) {
			c.Commit = p.Commit
			if c.Expires == nil || to.After(*c.Expires) {
				c.Expires = &to
			}
		})
		if err != nil || h.Script == "" {
			return c, nil, "the copy lives on", err
		}
		return c, func(ctx context.Context, report func(string)) error { return e.branchScript(ctx, o.ID, *h, report) }, "running the script", nil
	}
	if p.Deleted {
		return c, nil, "the branch had no copy", nil
	}
	name := slug(p.Branch, 20) + "-" + p.Commit[:4]
	c, build, err := e.Create(ctx, Request{Environment: env.ID, Name: name, Hours: h.Hours, Linked: h.Linked, Internet: h.Internet, Forwards: h.Forwards,
		Owner: "webhook", Admin: true, Purpose: "branch", Branch: p.Branch, Commit: p.Commit, Repo: p.Repo})
	if err != nil {
		return c, nil, "", err
	}
	return c, func(ctx context.Context, report func(string)) error {
		if err := build(ctx, report); err != nil {
			return err
		}
		if h.Script == "" {
			return nil
		}
		return e.branchScript(ctx, c.ID, *h, report)
	}, "making a copy for the branch", nil
}

// branchScript puts a commit into the copy of its branch.
func (e *Engine) branchScript(ctx context.Context, id string, h Hook, report func(string)) error {
	c, err := e.Store.Copy(id)
	if err != nil {
		return err
	}
	report("Running the script for " + c.Branch + "…")
	var m *CopyMachine
	for i := range c.Machines {
		if c.Machines[i].Source == strings.ToLower(h.Machine) {
			m = &c.Machines[i]
		}
	}
	if m == nil {
		err = refusedf("the script's machine is not in the environment")
	} else {
		script := fmt.Sprintf("export VIRTOMIR_BRANCH='%s' VIRTOMIR_COMMIT='%s' VIRTOMIR_REPO='%s'\n%s%s\n", c.Branch, c.Commit, c.Repo, proxyEnv(c, *m), h.Script)
		if wait := (Check{Kind: "agent"}).run(ctx, m.SourceName, e.placeOf(c, *m)); !wait.OK {
			err = refusedf("the guest agent of %s does not answer: %s", m.SourceName, wait.Detail)
		} else {
			ctx, cancel := context.WithTimeout(ctx, time.Hour)
			defer cancel()
			var out Output
			if out, err = e.Host.Exec(ctx, m.UUID, []string{"/bin/sh", "-s"}, script); err == nil && out.Code != 0 {
				err = fmt.Errorf("the script ended with %d: %s", out.Code, tail(out.Stdout+"\n"+out.Stderr, 1500))
			}
		}
	}
	_, _ = e.Store.updateCopy(id, func(c *Copy) {
		if err != nil {
			c.State, c.Message, c.Log = Unwell, err.Error(), addLine(c.Log, err.Error(), true)
			return
		}
		c.State, c.Message, c.Log = Ready, "", addLine(c.Log, "The script ran for "+c.Commit[:8]+".", false)
	})
	return err
}

// proxyEnv points programs at the way out, if the copy has one.
func proxyEnv(c Copy, m CopyMachine) string {
	if !c.Internet || len(m.NICs) == 0 {
		return ""
	}
	gw, _, _ := strings.Cut(c.Networks[m.NICs[0].Segment].Gateway, "/")
	return fmt.Sprintf("export http_proxy='http://%s:%d' https_proxy='http://%s:%d' no_proxy='localhost,127.0.0.1'\n", gw, ProxyPort, gw, ProxyPort)
}

func tail(s string, n int) string {
	s = strings.TrimSpace(s)
	if len(s) <= n {
		return s
	}
	return "…" + strings.ToValidUTF8(s[len(s)-n:], "")
}
