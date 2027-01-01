package flows

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
)

// Table reads the kernel's connection table, by netlink or from /proc, whichever answers.
type Table struct {
	// Root is where the host's files are ("" = /).
	Root string
	// Netlink is replaced in tests.
	Netlink func(ctx context.Context) ([]Conn, error)
}

// Missing is something the page cannot show, and why.
type Missing struct {
	ID     string `json:"id"` // table, bridge, bytes
	Text   string `json:"text"`
	Detail string `json:"detail,omitempty"`
}

func (t Table) read(p string) string {
	b, _ := os.ReadFile(filepath.Join("/", t.Root, p))
	return strings.TrimSpace(string(b))
}

// Conns lists the connections and says how it learned them.
func (t Table) Conns(ctx context.Context) ([]Conn, string, error) {
	nl := t.Netlink
	if nl == nil {
		nl = dumpNetlink
	}
	cs, err := nl(ctx)
	if err == nil {
		return cs, "netlink", nil
	}
	f, err2 := os.Open(filepath.Join("/", t.Root, "proc/net/nf_conntrack"))
	if err2 != nil {
		if errors.Is(err2, fs.ErrNotExist) {
			return nil, "", err
		}
		return nil, "", errors.Join(err, err2)
	}
	defer f.Close()
	cs, err = ParseProc(f)
	return cs, "proc", err
}

// Missing says what the kernel does not show as it is set up now.
func (t Table) Missing(tableErr error) []Missing {
	if tableErr != nil {
		return []Missing{{"table", "The kernel's connection table cannot be read, so only how much each machine sends and receives is known, not with whom.", tableErr.Error()}}
	}
	var out []Missing
	if t.read("proc/sys/net/bridge/bridge-nf-call-iptables") != "1" {
		out = append(out, Missing{"bridge", "Machines on the same bridge talk to each other without the connection table seeing it. Connections that pass through this host (outside, other networks, port forwards) are complete.", ""})
	}
	if t.read("proc/sys/net/netfilter/nf_conntrack_acct") != "1" {
		out = append(out, Missing{"bytes", "The kernel does not count bytes per connection, so amounts are missing.", ""})
	}
	return out
}

const acctFile = "/etc/sysctl.d/90-virtomir-traffic.conf"

// CountBytes makes the kernel count bytes per connection, now and after a reboot. New
// connections are counted; nothing else changes.
func CountBytes(ctx context.Context, r Runner, root string) error {
	p := filepath.Join("/", root, acctFile)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		return err
	}
	if err := os.WriteFile(p, []byte("# Written by VirtoMir: bytes per connection for the Traffic page.\nnet.netfilter.nf_conntrack_acct = 1\n"), 0o644); err != nil {
		return err
	}
	_, err := r.Run(ctx, "sysctl", "-q", "-w", "net.netfilter.nf_conntrack_acct=1")
	return err
}
