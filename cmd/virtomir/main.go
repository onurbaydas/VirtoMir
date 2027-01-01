// Command virtomir is the command-line client of VirtoMir's REST API.
package main

import (
	"bufio"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"slices"
	"strings"
	"syscall"
	"text/tabwriter"
	"time"

	"github.com/onurbaydas/virtomir/internal/ctinit"
	"golang.org/x/term"
	"gopkg.in/yaml.v3"
)

var version = "dev"

const usage = `virtomir - VirtoMir from the command line

Usage: virtomir [--remote NAME] [--format table|json|yaml] COMMAND

Set up
  remote add NAME URL        connect to a VirtoMir (asks for an API token: Account, API tokens)
  remote list | use NAME | remove NAME

Machines (NAME can be HOST/NAME; those of added servers and platforms count too)
  list                       every machine of every host
  info NAME                  everything about one machine
  start | stop | reboot | force-off | pause | resume NAME...
                             stop asks the system to shut down; force-off cuts the power
  create NAME [flags]        see: virtomir create -h
  delete NAME [--disks] [--yes]
  console NAME               serial console, Ctrl+] leaves it
  exec NAME -- COMMAND...    run a program in the machine through its guest agent
  snapshot list NAME
  snapshot create NAME [SNAPSHOT]
  snapshot restore NAME SNAPSHOT [--yes]
  snapshot delete NAME SNAPSHOT [--yes]
  backup NAME                back it up now
  migrate NAME HOST [--pool POOL] [--force]
                             move it to another host, live while it runs
  export NAME [FILE|-]       the whole machine as one file (--pool POOL: into a pool)
  import FILE|- [--name NAME] [--pool POOL] [--network OLD=NEW]
                             a machine from such a file

Machines from YAML files (docs/gitops.md)
  plan -f FILE|FOLDER        what the files would make or change; nothing happens
  apply -f FILE|FOLDER [--yes]
                             make and change it; nothing is ever deleted

Hosts
  host                       this host
  cluster                    the hosts of the cluster
  attest [HOST...] [--accept]
                             have the hosts prove with their TPM what they started; this
                             computer remembers what it saw (docs/attestation.md)
  attest machine NAME [--accept]
                             have a confidential machine prove that it is one

Operating systems (inside the hosts, their machines and servers over SSH)
  server list                every one of them, and how it is reached
  server info NAME           system, load, disks, failed services ("host": this host)
  server services NAME [--failed]
  server service NAME start|stop|restart|reload|enable|disable UNIT
  server updates NAME        packages with a newer version
  server update NAME... [--security] [--yes]
  server run NAME... -- COMMAND
                             a line of a shell, as root
  server containers NAME     containers of Docker, Podman and containerd in it
  server add [USER@]ADDRESS [--name NAME]
  server remove NAME         forget how to sign in there

AI assistants
  mcp [--allow-changes | --allow-destructive]
                             a Model Context Protocol server on standard input and output;
                             without a flag its tools only look

  completion bash|zsh|fish   shell completion
  version

Without a remote, VIRTOMIR_URL, VIRTOMIR_TOKEN and VIRTOMIR_FINGERPRINT are used.
Exit codes: 0 done, 1 refused or failed, 2 wrong usage, 3 no such machine.
`

type usageError struct{ msg string }

func (e *usageError) Error() string { return e.msg }

func usagef(f string, a ...any) error { return &usageError{fmt.Sprintf(f, a...)} }

type notFoundError struct{ msg string }

func (e *notFoundError) Error() string { return e.msg }

func exitCode(err error) int {
	var u *usageError
	var n *notFoundError
	var a *APIError
	switch {
	case err == nil:
		return 0
	case errors.As(err, &u):
		return 2
	case errors.As(err, &n), errors.As(err, &a) && a.Status == http.StatusNotFound:
		return 3
	}
	return 1
}

func main() {
	if os.Args[0] == ctinit.Path { // as the first process of an application container
		ctinit.Main()
		return
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	a := &app{in: os.Stdin, out: os.Stdout, err: os.Stderr, tty: term.IsTerminal(int(os.Stdin.Fd()))}
	err := a.run(ctx, os.Args[1:])
	if err != nil && !errors.Is(err, flag.ErrHelp) {
		fmt.Fprintln(os.Stderr, "virtomir: "+err.Error())
	} else {
		err = nil
	}
	if a.code != 0 {
		os.Exit(a.code)
	}
	os.Exit(exitCode(err))
}

type app struct {
	in       io.Reader
	out, err io.Writer
	tty      bool // someone is there to answer questions
	format   string
	remote   string
	code     int // exit code of a program run in a machine
	lines    *bufio.Reader
}

// flags parses fs with flags and arguments in any order; what follows "--" is left alone.
func (a *app) flags(fs *flag.FlagSet, args []string) ([]string, error) {
	fs.SetOutput(a.err)
	var rest []string
	for {
		if err := fs.Parse(args); err != nil {
			if errors.Is(err, flag.ErrHelp) {
				return nil, err
			}
			return nil, &usageError{err.Error()}
		}
		used := len(args) - fs.NArg()
		if used > 0 && args[used-1] == "--" {
			return append(rest, fs.Args()...), nil
		}
		if fs.NArg() == 0 {
			return rest, nil
		}
		rest, args = append(rest, fs.Arg(0)), fs.Args()[1:]
	}
}

func (a *app) run(ctx context.Context, args []string) error {
	global := flag.NewFlagSet("virtomir", flag.ContinueOnError)
	global.SetOutput(io.Discard)
	global.StringVar(&a.remote, "remote", "", "")
	global.StringVar(&a.format, "format", "table", "")
	if err := global.Parse(args); errors.Is(err, flag.ErrHelp) || err == nil && global.NArg() == 0 {
		fmt.Fprint(a.out, usage)
		return nil
	} else if err != nil {
		return usagef("%v; see: virtomir help", err)
	}
	cmd, args := global.Arg(0), global.Args()[1:]
	// The same two flags are taken after the command as well, where people type them.
	args = a.lateGlobals(args)
	if !slices.Contains([]string{"table", "json", "yaml"}, a.format) {
		return usagef("--format is table, json or yaml")
	}
	switch cmd {
	case "help":
		fmt.Fprint(a.out, usage)
		return nil
	case "version":
		fmt.Fprintln(a.out, version)
		return nil
	case "completion":
		return a.completion(args)
	case "remote":
		return a.remoteCmd(ctx, args)
	}
	commands := map[string]func(context.Context, *Client, []string) error{
		"list": a.list, "ls": a.list, "info": a.info, "create": a.create, "delete": a.delete,
		"console": a.console, "exec": a.exec, "snapshot": a.snapshot, "backup": a.backup,
		"migrate": a.migrate, "export": a.export, "import": a.importFile, "host": a.host, "cluster": a.cluster, "attest": a.attest, "server": a.server, "mcp": a.mcp, "plan": a.plan, "apply": a.apply, "complete-names": a.names,
	}
	for verb, action := range map[string]string{"start": "start", "stop": "shutdown", "reboot": "reboot", "force-off": "force-off", "pause": "pause", "resume": "resume"} {
		commands[verb] = func(ctx context.Context, c *Client, args []string) error { return a.power(ctx, c, action, args) }
	}
	f, ok := commands[cmd]
	if !ok {
		return usagef("There is no command %q; see: virtomir help", cmd)
	}
	conf, err := loadConfig()
	if err != nil {
		return err
	}
	r, err := conf.pick(a.remote)
	if err != nil {
		return err
	}
	return f(ctx, newClient(r), args)
}

func (a *app) lateGlobals(args []string) []string {
	var rest []string
	for i := 0; i < len(args); i++ {
		if args[i] == "--" {
			return append(rest, args[i:]...)
		}
		name, value, eq := strings.Cut(strings.TrimLeft(args[i], "-"), "=")
		if strings.HasPrefix(args[i], "-") && (name == "format" || name == "remote") {
			if !eq && i+1 < len(args) {
				i++
				value = args[i]
			}
			if name == "format" {
				a.format = value
			} else {
				a.remote = value
			}
			continue
		}
		rest = append(rest, args[i])
	}
	return rest
}

// print writes v as JSON or YAML, or calls table with a writer that aligns columns.
func (a *app) print(v any, table func(w io.Writer)) error {
	switch a.format {
	case "json":
		e := json.NewEncoder(a.out)
		e.SetIndent("", "  ")
		e.SetEscapeHTML(false)
		return e.Encode(v)
	case "yaml":
		raw, err := json.Marshal(v) // through JSON, so the names are the API's
		if err != nil {
			return err
		}
		var n yaml.Node
		if err := yaml.Unmarshal(raw, &n); err != nil {
			return err
		}
		blockStyle(&n)
		e := yaml.NewEncoder(a.out)
		e.SetIndent(2)
		defer e.Close()
		return e.Encode(&n)
	}
	w := tabwriter.NewWriter(a.out, 0, 4, 2, ' ', 0)
	table(w)
	return w.Flush()
}

func blockStyle(n *yaml.Node) {
	n.Style = 0
	for _, c := range n.Content {
		blockStyle(c)
	}
}

func (a *app) say(f string, args ...any) { fmt.Fprintf(a.err, f+"\n", args...) }

func (a *app) readLine() (string, error) {
	if a.lines == nil {
		a.lines = bufio.NewReader(a.in)
	}
	s, err := a.lines.ReadString('\n')
	if err != nil && s == "" {
		return "", err
	}
	return strings.TrimSpace(s), nil
}

// confirm asks before something that cannot be undone; scripts say --yes.
func (a *app) confirm(yes bool, f string, args ...any) error {
	if yes {
		return nil
	}
	if !a.tty {
		return usagef(f+" Add --yes to do it.", args...)
	}
	fmt.Fprintf(a.err, f+" [y/N] ", args...)
	if s, _ := a.readLine(); !strings.EqualFold(s, "y") && !strings.EqualFold(s, "yes") {
		return errors.New("nothing was changed")
	}
	return nil
}

// --- remotes ---

func (a *app) remoteCmd(ctx context.Context, args []string) error {
	conf, err := loadConfig()
	if err != nil {
		return err
	}
	if len(args) == 0 {
		args = []string{"list"}
	}
	switch sub, args := args[0], args[1:]; sub {
	case "list":
		type row struct {
			Name    string `json:"name"`
			URL     string `json:"url"`
			Current bool   `json:"current"`
		}
		rows := []row{}
		for name, r := range conf.Remotes {
			rows = append(rows, row{name, r.URL, name == conf.Current})
		}
		slices.SortFunc(rows, func(x, y row) int { return strings.Compare(x.Name, y.Name) })
		return a.print(rows, func(w io.Writer) {
			fmt.Fprintln(w, "NAME\tURL\tCURRENT")
			for _, r := range rows {
				fmt.Fprintf(w, "%s\t%s\t%s\n", r.Name, r.URL, mark(r.Current))
			}
		})
	case "use", "remove":
		if len(args) != 1 {
			return usagef("Usage: virtomir remote %s NAME", sub)
		}
		if _, ok := conf.Remotes[args[0]]; !ok {
			return usagef("There is no remote %q", args[0])
		}
		if sub == "use" {
			conf.Current = args[0]
			return conf.save()
		}
		delete(conf.Remotes, args[0])
		if conf.Current == args[0] {
			conf.Current = ""
		}
		return conf.save()
	case "add":
		return a.remoteAdd(ctx, conf, args)
	}
	return usagef("Usage: virtomir remote add|list|use|remove")
}

func (a *app) remoteAdd(ctx context.Context, conf Config, args []string) error {
	fs := flag.NewFlagSet("remote add", flag.ContinueOnError)
	fingerprint := fs.String("fingerprint", "", "SHA-256 `fingerprint` of a self-signed certificate, instead of being asked")
	rest, err := a.flags(fs, args)
	if err != nil {
		return err
	}
	if len(rest) != 2 {
		return usagef("Usage: virtomir remote add NAME https://HOST:8420")
	}
	if !strings.Contains(rest[1], "://") {
		rest[1] = "https://" + rest[1]
	}
	u, err := url.Parse(rest[1])
	if err != nil || u.Host == "" || u.Scheme != "https" && u.Scheme != "http" {
		return usagef("%s is not an address like https://hv-01:8420", rest[1])
	}
	r := Remote{URL: strings.TrimRight(u.Scheme+"://"+u.Host+u.Path, "/"), Fingerprint: normalFingerprint(*fingerprint)}
	if u.Scheme == "https" && r.Fingerprint == "" {
		if r.Fingerprint, err = a.pin(ctx, u); err != nil {
			return err
		}
	}
	if r.Token = os.Getenv("VIRTOMIR_TOKEN"); r.Token == "" {
		if r.Token, err = a.secret("API token (in VirtoMir: Account, API tokens): "); err != nil {
			return err
		}
	}
	var who struct {
		Members []Member `json:"members"`
	}
	if err := newClient(r).call(ctx, http.MethodGet, "/cluster", nil, &who); err != nil {
		return err
	}
	conf.Remotes[rest[0]] = r
	conf.Current = rest[0]
	if err := conf.save(); err != nil {
		return err
	}
	a.say("%s is set up and in use. Try: virtomir list", rest[0])
	return nil
}

// pin returns the fingerprint to save for a certificate this computer does not trust.
func (a *app) pin(ctx context.Context, u *url.URL) (string, error) {
	port := u.Port()
	if port == "" {
		port = "443"
	}
	d := tls.Dialer{NetDialer: &net.Dialer{Timeout: 10 * time.Second}}
	addr := net.JoinHostPort(u.Hostname(), port)
	conn, err := d.DialContext(ctx, "tcp", addr)
	if err == nil {
		return "", conn.Close()
	}
	var bad *tls.CertificateVerificationError
	if !errors.As(err, &bad) || len(bad.UnverifiedCertificates) == 0 {
		return "", err
	}
	fp := fingerprintOf(bad.UnverifiedCertificates[0])
	if !a.tty {
		return "", usagef("The certificate of %s is not trusted by this computer. If its fingerprint is right, add --fingerprint %s", u.Host, fp)
	}
	a.say("%s uses its own certificate. Compare the fingerprint with the one on the host\n(openssl x509 -in /var/lib/virtomir/tls/cert.pem -noout -fingerprint -sha256):\n  %s", u.Host, fp)
	return fp, a.confirm(false, "Is it the same?")
}

func (a *app) secret(prompt string) (string, error) {
	if f, ok := a.in.(*os.File); ok && a.tty {
		fmt.Fprint(a.err, prompt)
		b, err := term.ReadPassword(int(f.Fd()))
		fmt.Fprintln(a.err)
		return strings.TrimSpace(string(b)), err
	}
	s, err := a.readLine()
	if err != nil || s == "" {
		return "", usagef("Give the API token on standard input or in VIRTOMIR_TOKEN")
	}
	return s, nil
}

// password asks for one that may be empty.
func (a *app) password(prompt string) (string, error) {
	if f, ok := a.in.(*os.File); ok && a.tty {
		fmt.Fprint(a.err, prompt)
		b, err := term.ReadPassword(int(f.Fd()))
		fmt.Fprintln(a.err)
		return string(b), err
	}
	s, err := a.readLine()
	if errors.Is(err, io.EOF) {
		err = nil
	}
	return s, err
}

func mark(b bool) string {
	if b {
		return "*"
	}
	return ""
}

func (a *app) completion(args []string) error {
	if len(args) != 1 || completions[args[0]] == "" {
		return usagef("Usage: virtomir completion bash|zsh|fish")
	}
	fmt.Fprint(a.out, completions[args[0]])
	return nil
}
