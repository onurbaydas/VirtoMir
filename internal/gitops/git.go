package gitops

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/onurbaydas/virtomir/internal/webaddr"
)

// ErrNoGit is a host without the git program.
var ErrNoGit = errors.New("git is not installed on this host")

var (
	branchRE = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9._/-]{0,199}$`)
	commitRE = regexp.MustCompile(`^[0-9a-f]{40}([0-9a-f]{24})?$`)
	urlRE    = regexp.MustCompile(`(?i)(https?://)[^/@\s]*@`)
)

// Repo is where the files are.
type Repo struct {
	URL, Branch, Folder string
	User, Token         string
}

func (r Repo) check() error {
	if err := webaddr.Base(r.URL); err != nil {
		return invalidf("the address must look like https://github.com/you/machines.git, without a user or password in it")
	}
	if r.Token != "" && !strings.HasPrefix(strings.ToLower(r.URL), "https://") {
		return invalidf("a token is only sent over https")
	}
	if strings.ContainsAny(r.Token+r.User, "\r\n\x00") || strings.Contains(r.User, ":") {
		return invalidf("the user or token has characters that are not possible")
	}
	if !branchRE.MatchString(r.Branch) || strings.Contains(r.Branch, "..") {
		return invalidf("%q is no branch", r.Branch)
	}
	if r.Folder != "" && (path.IsAbs(r.Folder) || path.Clean(r.Folder) != r.Folder || strings.HasPrefix(r.Folder, "..") || strings.HasPrefix(r.Folder, "-") || strings.HasPrefix(r.Folder, ":")) {
		return invalidf("the folder must be inside the repository, such as hosts/office")
	}
	return nil
}

// Git reads repositories with the git program. Nothing is checked out: no hooks, filters or
// links of a repository ever take effect.
type Git struct {
	Dir string // for the short-lived copies
}

// Head asks for the newest commit of the branch.
func (g Git) Head(ctx context.Context, r Repo) (string, error) {
	out, err := g.run(ctx, r, "", "ls-remote", "--", r.URL, "refs/heads/"+r.Branch)
	if err != nil {
		return "", err
	}
	commit, _, _ := strings.Cut(string(out), "\t")
	if commit == "" {
		return "", fmt.Errorf("the repository has no branch %s", r.Branch)
	}
	if !commitRE.MatchString(commit) {
		return "", errors.New("the repository gave an answer that is no commit")
	}
	return commit, nil
}

// Read fetches the newest files of the branch.
func (g Git) Read(ctx context.Context, r Repo) (commit, subject string, files Files, err error) {
	dir, err := os.MkdirTemp(g.Dir, "virtomir-git-")
	if err != nil {
		return "", "", nil, err
	}
	defer os.RemoveAll(dir)
	repo := filepath.Join(dir, "r.git")
	if _, err = g.run(ctx, r, "", "clone", "--quiet", "--bare", "--depth=1", "--single-branch", "--no-tags", "--template=", "--branch", r.Branch, "--", r.URL, repo); err != nil {
		return "", "", nil, err
	}
	out, err := g.run(ctx, Repo{}, repo, "log", "-1", "--format=%H%x00%s", "HEAD")
	if err != nil {
		return "", "", nil, err
	}
	commit, subject, _ = strings.Cut(strings.TrimSpace(string(out)), "\x00")
	if len(subject) > 200 {
		subject = strings.ToValidUTF8(subject[:200], "") + "…"
	}
	tree := "HEAD"
	if r.Folder != "" {
		tree += ":" + r.Folder
	}
	if out, err = g.run(ctx, Repo{}, repo, "ls-tree", "-r", "-z", "-l", "--full-tree", tree); err != nil {
		return "", "", nil, fmt.Errorf("the branch has no folder %s", r.Folder)
	}
	files = Files{}
	for _, e := range strings.Split(string(out), "\x00") {
		meta, name, ok := strings.Cut(e, "\t")
		f := strings.Fields(meta) // mode, type, object, size
		if ext := strings.ToLower(path.Ext(name)); !ok || len(f) != 4 || f[1] != "blob" || !strings.HasPrefix(f[0], "100") || ext != ".yaml" && ext != ".yml" {
			continue
		}
		if hidden(name) { // .github/workflows and the like
			continue
		}
		if n, _ := strconv.Atoi(f[3]); n > maxFileSize {
			return "", "", nil, fmt.Errorf("%s is larger than 1 MiB", name)
		}
		if len(files) == maxFiles {
			return "", "", nil, fmt.Errorf("there are more than %d YAML files; choose a folder", maxFiles)
		}
		if files[path.Join(r.Folder, name)], err = g.run(ctx, Repo{}, repo, "cat-file", "blob", f[2]); err != nil {
			return "", "", nil, err
		}
	}
	return commit, subject, files, nil
}

func hidden(name string) bool {
	for _, p := range strings.Split(name, "/") {
		if strings.HasPrefix(p, ".") {
			return true
		}
	}
	return false
}

func (g Git) run(ctx context.Context, r Repo, dir string, args ...string) ([]byte, error) {
	bin, err := exec.LookPath("git")
	if err != nil {
		return nil, ErrNoGit
	}
	ctx, cancel := context.WithTimeout(ctx, 3*time.Minute)
	defer cancel()
	if dir != "" {
		args = append([]string{"--git-dir", dir}, args...)
	}
	cmd := exec.CommandContext(ctx, bin, args...)
	cmd.Dir, cmd.WaitDelay = os.TempDir(), 5*time.Second
	conf := [][2]string{
		// A redirect could carry the token to another address.
		{"http.followRedirects", "false"}, {"http.lowSpeedLimit", "100"}, {"http.lowSpeedTime", "60"}, {"credential.helper", ""}, {"core.hooksPath", "/dev/null"}, {"gc.auto", "0"},
	}
	if r.Token != "" {
		conf = append(conf, [2]string{"http.extraHeader", "Authorization: Basic " + base64.StdEncoding.EncodeToString([]byte(orStr(r.User, "git")+":"+r.Token))})
	}
	cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "HOME=/nonexistent", "LC_ALL=C", "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null",
		"GIT_TERMINAL_PROMPT=0", "GIT_ASKPASS=/bin/false", "GIT_ALLOW_PROTOCOL=http:https", "GIT_CONFIG_COUNT=" + strconv.Itoa(len(conf))}
	for _, v := range []string{"http_proxy", "https_proxy", "HTTPS_PROXY", "no_proxy", "NO_PROXY", "SSL_CERT_FILE", "SSL_CERT_DIR"} {
		if x := os.Getenv(v); x != "" {
			cmd.Env = append(cmd.Env, v+"="+x)
		}
	}
	for i, kv := range conf { // in the environment, where other users' ps does not show it
		cmd.Env = append(cmd.Env, fmt.Sprintf("GIT_CONFIG_KEY_%d=%s", i, kv[0]), fmt.Sprintf("GIT_CONFIG_VALUE_%d=%s", i, kv[1]))
	}
	var errOut bytes.Buffer
	cmd.Stderr = &errOut
	out, err := cmd.Output()
	if err != nil {
		if ctx.Err() != nil {
			return nil, errors.New("the repository did not answer in time")
		}
		return nil, errors.New(gitSays(errOut.String(), err))
	}
	return out, nil
}

// gitSays makes one plain sentence of git's complaint.
func gitSays(text string, err error) string {
	low := strings.ToLower(text)
	switch {
	case strings.Contains(low, "could not read username"), strings.Contains(low, "authentication failed"), strings.Contains(low, "error: 403"), strings.Contains(low, "error: 401"):
		return "the repository wants a token, or refuses this one"
	case strings.Contains(low, "not found"):
		return "there is no such repository, or it is private and needs a token"
	case strings.Contains(low, "remote branch") && strings.Contains(low, "not found"):
		return "the repository has no such branch"
	case strings.Contains(low, "unable to update url base from redirection"), strings.Contains(low, "error: 301"), strings.Contains(low, "error: 302"):
		return "the address leads somewhere else; give the new one"
	}
	for _, l := range strings.Split(strings.TrimSpace(text), "\n") {
		if l = strings.TrimSpace(strings.TrimPrefix(strings.TrimPrefix(l, "fatal: "), "error: ")); l != "" {
			return "git: " + urlRE.ReplaceAllString(l, "$1")
		}
	}
	return "git: " + err.Error()
}
