package envs

import (
	"context"
	"io"
	"os"
	"slices"
	"strings"
	"testing"
	"time"
)

// noBridge leaves out connecting to the bridge, which libvirt makes on a real host.
type noBridge struct{ Exec }

func (r noBridge) Run(ctx context.Context, name string, args ...string) error {
	if slices.Contains(args, "master") {
		return nil
	}
	return r.Exec.Run(ctx, name, args...)
}

// Start keeps dnsmasq the user it is: in a user namespace there is nobody else to become.
func (r noBridge) Start(name string, args ...string) (func(), error) {
	return r.Exec.Start(name, append(args, "--no-daemon")...)
}

// TestNetns builds a real namespace. It needs a network namespace and a /run of its own, which
// an unprivileged user has with:
//
//	go test -c -o /tmp/envs.test ./internal/envs
//	VIRTOMIR_NETNS=1 unshare -Urnm sh -c 'mount -t tmpfs run /run && /tmp/envs.test -test.run TestNetns -test.v'
func TestNetns(t *testing.T) {
	if os.Getenv("VIRTOMIR_NETNS") == "" {
		t.Skip("set VIRTOMIR_NETNS=1 inside a namespace of your own")
	}
	n := &Netns{Dir: t.TempDir(), Run: noBridge{}}
	const id = "0011aabb"
	sp := Space{ID: id, Internet: true, Segments: []Segment{{Bridge: bridgeName(id, 0), Gateway: "192.168.122.1/24", Start: "192.168.122.2", End: "192.168.122.99"}}}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	for range 2 { // the second time it replaces the first
		if err := n.Up(ctx, sp); err != nil {
			t.Fatal(err)
		}
	}
	c, err := n.Dial(ctx, id, "192.168.122.1:3128")
	if err != nil {
		t.Fatal(err)
	}
	_, _ = io.WriteString(c, "CONNECT example.com:22 HTTP/1.1\r\nHost: example.com:22\r\nConnection: close\r\n\r\n")
	_ = c.SetReadDeadline(time.Now().Add(5 * time.Second))
	b, _ := io.ReadAll(c)
	c.Close()
	if !strings.Contains(string(b), "403") {
		t.Errorf("the way out answers %q", b)
	}
	c, err = n.Dial(ctx, id, "192.168.122.1:53") // dnsmasq
	if err != nil {
		t.Errorf("DNS: %v", err)
	} else {
		c.Close()
	}
	if err := n.Down(ctx, id, 1); err != nil {
		t.Error(err)
	}
	if err := n.Down(ctx, id, 1); err != nil {
		t.Errorf("a second time: %v", err)
	}
	if _, err := n.Dial(ctx, id, "192.168.122.1:53"); err == nil {
		t.Error("still reachable")
	}
}
