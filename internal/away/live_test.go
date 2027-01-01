package away

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/onurbaydas/virtomir/internal/engines"
)

// TestLiveDocker uses a real engine over TLS, a disposable one:
//
//	VIRTOMIR_LIVE_DOCKER=127.0.0.1:2376 VIRTOMIR_LIVE_CERTS=<folder with ca.pem, cert.pem, key.pem>
func TestLiveDocker(t *testing.T) {
	addr, dir := os.Getenv("VIRTOMIR_LIVE_DOCKER"), os.Getenv("VIRTOMIR_LIVE_CERTS")
	if addr == "" {
		t.Skip("VIRTOMIR_LIVE_DOCKER is not set")
	}
	read := func(n string) string {
		b, err := os.ReadFile(filepath.Join(dir, n))
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	s := open(t, nil)
	in, err := s.Put(t.Context(), Place{Name: "live", Address: addr, CA: read("ca.pem"), Cert: read("cert.pem"), Key: read("key.pem")})
	if err != nil {
		t.Fatal(err)
	}
	t.Log(in.Kind, in.Until)
	m, err := s.Engines(in.ID)
	if err != nil {
		t.Fatal(err)
	}
	e, err := m.Engine(in.Kind)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Minute)
	defer cancel()
	if err := e.Pull(ctx, "alpine:3", func(string) {}); err != nil {
		t.Fatal(err)
	}
	id, err := e.Create(ctx, engines.Spec{Name: "vmt-away", Image: "docker.io/library/alpine:3", Command: []string{"sh", "-c", "echo hello; sleep 600"}, Settings: engines.Settings{Restart: "no"}})
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := e.Remove(context.WithoutCancel(ctx), id, true, true); err != nil {
			t.Error(err)
		}
	}()
	if err := e.Action(ctx, id, "start"); err != nil {
		t.Fatal(err)
	}
	time.Sleep(time.Second)
	var log bytes.Buffer
	if err := e.Logs(ctx, id, engines.LogOptions{Tail: 10}, &log); err != nil || !strings.Contains(log.String(), "hello") {
		t.Error(err, log.String())
	}
	term, err := e.Shell(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	echo(t, term)
}

// echo types a sum and waits for its answer.
func echo(t *testing.T, term engines.Terminal) {
	t.Helper()
	defer term.Close()
	if err := term.Resize(90, 30); err != nil {
		t.Error(err)
	}
	if _, err := term.Write([]byte("echo $((40+2))x; stty size\n")); err != nil {
		t.Fatal(err)
	}
	got := make(chan string, 1)
	go func() {
		var all []byte
		b := make([]byte, 1024)
		for !strings.Contains(string(all), "30 90") {
			n, err := term.Read(b)
			all = append(all, b[:n]...)
			if err != nil {
				break
			}
		}
		got <- string(all)
	}()
	select {
	case s := <-got:
		if !strings.Contains(s, "42x") || !strings.Contains(s, "30 90") {
			t.Errorf("%q", s)
		}
	case <-time.After(15 * time.Second):
		t.Error("the shell did not answer")
	}
}

// TestLiveCluster deploys to a real cluster, a disposable one: VIRTOMIR_LIVE_KUBECONFIG=<file>.
func TestLiveCluster(t *testing.T) {
	file := os.Getenv("VIRTOMIR_LIVE_KUBECONFIG")
	if file == "" {
		t.Skip("VIRTOMIR_LIVE_KUBECONFIG is not set")
	}
	raw, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	s := open(t, nil)
	in, err := s.Put(t.Context(), Place{Name: "live", Kind: Kubernetes, Kubeconfig: string(raw)})
	if err != nil {
		t.Fatal(err)
	}
	ctx, id := t.Context(), in.ID
	o, err := s.Overview(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("%+v", o)
	done, err := s.ApplyYAML(ctx, id, "apiVersion: v1\nkind: Namespace\nmetadata: {name: vmt-away}\n---\napiVersion: v1\nkind: ConfigMap\nmetadata: {name: c, namespace: vmt-away}\ndata: {a: b}\n", "", true)
	if err != nil || done[0].Error+done[1].Error != "" {
		t.Fatal(done, err)
	}
	if done, err = s.ApplyYAML(ctx, id, "apiVersion: v1\nkind: Namespace\nmetadata: {name: vmt-away}\n---\napiVersion: v1\nkind: ConfigMap\nmetadata: {name: c, namespace: vmt-away}\ndata: {a: b}\n", "", false); err != nil || done[0].Error+done[1].Error != "" {
		t.Fatal(done, err)
	}
	defer func() {
		k, _ := s.Cluster(ctx, id)
		if err := k.Call(context.WithoutCancel(ctx), "DELETE", "/api/v1/namespaces/vmt-away", nil, nil); err != nil {
			t.Error(err)
		}
	}()
	if err := s.Deploy(ctx, id, Deploy{Namespace: "vmt-away", Name: "web", Image: "nginx:alpine", Replicas: 1, Port: 80, Env: []string{"A=1"}, Reach: "node"}); err != nil {
		t.Fatal(err)
	}
	two := 2
	if err := s.Change(ctx, id, "vmt-away", "deployments", "web", Change{Replicas: &two}); err != nil {
		t.Error(err)
	}
	var th Things
	for range 45 {
		if th, err = s.Things(ctx, id, "vmt-away"); err != nil {
			t.Fatal(err)
		}
		if len(th.Workloads) == 1 && th.Workloads[0].Ready == 2 || len(o.Nodes) == 0 {
			break
		}
		time.Sleep(2 * time.Second)
	}
	t.Logf("%+v", th)
	if th.Workloads[0].Want != 2 {
		t.Error("not scaled")
	}
	if len(o.Nodes) == 0 {
		t.Log("no nodes: pods are not tried")
		return
	}
	p := th.Pods[0]
	if !p.OK {
		t.Fatal(p)
	}
	var log bytes.Buffer
	if err := s.Logs(ctx, id, p.Namespace, p.Name, "", engines.LogOptions{Tail: 50, Timestamps: true}, &log); err != nil || log.Len() == 0 {
		t.Error(err, log.String())
	}
	term, err := s.Shell(ctx, id, p.Namespace, p.Name, "")
	if err != nil {
		t.Fatal(err)
	}
	echo(t, term)
	if err := s.Change(ctx, id, "vmt-away", "deployments", "web", Change{Image: "nginx:1-alpine"}); err != nil {
		t.Error(err)
	}
	if err := s.Change(ctx, id, "vmt-away", "deployments", "web", Change{Restart: true}); err != nil {
		t.Error(err)
	}
	if err := s.Remove(ctx, id, "vmt-away", "deployments", "web"); err != nil {
		t.Error(err)
	}
}
