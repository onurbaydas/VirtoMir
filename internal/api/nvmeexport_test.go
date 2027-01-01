package api

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/onurbaydas/virtomir/internal/nvmet"
	"github.com/onurbaydas/virtomir/internal/storageeff"
	"github.com/onurbaydas/virtomir/internal/storconn"
	"github.com/onurbaydas/virtomir/internal/virt"
)

type fakeTarget struct {
	live map[string]bool
	err  error
}

func (f *fakeTarget) Offer(e nvmet.Export) error {
	if f.err == nil {
		f.live[e.ID] = true
	}
	return f.err
}
func (f *fakeTarget) Withdraw(e nvmet.Export) error { delete(f.live, e.ID); return nil }
func (f *fakeTarget) Live(e nvmet.Export) bool      { return f.live[e.ID] }

// volumeHost keeps volumes.
type volumeHost struct {
	*fakeBackend
	vols    []virt.Volume
	offered func() map[string]string
}

func (h *volumeHost) Offered(f func() map[string]string) { h.offered = f }
func (h *volumeHost) ListVolumes(string) ([]virt.Volume, error) {
	return h.vols, nil
}
func (h *volumeHost) CreateVolume(_ string, s virt.VolumeSpec) (virt.Volume, error) {
	v := virt.Volume{Name: s.Name, Path: "/pool/" + s.Name, Type: "file", Format: s.Format, CapacityBytes: s.SizeGiB << 30}
	h.vols = append(h.vols, v)
	return v, nil
}
func (h *volumeHost) DeleteVolume(_, name string) error {
	h.vols = slices.DeleteFunc(h.vols, func(v virt.Volume) bool { return v.Name == name })
	return nil
}

// nvmeTool answers as nvme-cli does on a host with these connections.
type nvmeTool struct {
	mu    sync.Mutex
	calls []string
	nqn   string // connected to
}

func (n *nvmeTool) Run(_ context.Context, name string, args ...string) ([]byte, error) {
	n.mu.Lock()
	defer n.mu.Unlock()
	c := name + " " + strings.Join(args, " ")
	n.calls = append(n.calls, c)
	switch {
	case strings.HasPrefix(c, "nvme list-subsys"):
		if n.nqn == "" {
			return []byte("[]"), nil
		}
		return []byte(`[{"Subsystems":[{"Name":"nvme-subsys7","NQN":"` + n.nqn + `","Paths":[{"Name":"nvme7","Transport":"tcp","State":"live"}]}]}]`), nil
	case strings.HasPrefix(c, "nvme list"):
		return []byte(`{"Devices":[]}`), nil
	case strings.HasPrefix(c, "nvme disconnect"):
		n.nqn = ""
	}
	return nil, nil
}

func TestOfferDiskToMember(t *testing.T) {
	etc, fab, look, own := storageeff.Etc, storageeff.Fabrics, storconn.LookPath, ownAddresses
	t.Cleanup(func() {
		storageeff.Etc, storageeff.Fabrics, storconn.LookPath, ownAddresses = etc, fab, look, own
	})
	storageeff.Etc = t.TempDir()
	storconn.LookPath = func(s string) (string, error) { return "/bin/" + s, nil }
	ownAddresses = func() []HostAddress { return []HostAddress{{"10.0.0.1", "eth1"}} }

	a, b := newTestNode(t, "alpha", nil), newTestNode(t, "beta", nil)
	joinNodes(t, a, b)
	disks := &volumeHost{fakeBackend: a.backend}
	a.api.backend = disks
	target := &fakeTarget{live: map[string]bool{}}
	tool := &nvmeTool{}
	for _, n := range []*testNode{a, b} {
		st, _ := storageeff.Open("")
		n.api.storageEff, n.api.effRunner = st, tool
		x, err := newExportAPI(n.api, t.TempDir(), target)
		if err != nil {
			t.Fatal(err)
		}
		n.api.exports = x
		n.srv.Config.Handler = n.api.Handler()
	}
	var asked []string
	storageeff.Fabrics = func(o string) error {
		asked = append(asked, o)
		nqn, _, _ := strings.Cut(strings.TrimPrefix(o, "nqn="), ",")
		tool.mu.Lock()
		tool.nqn = nqn
		tool.mu.Unlock()
		return nil
	}
	admin := a.signIn(t, "onur")
	const path = "/api/v1/storage/nvme/exports"
	wish := `{"name":"data","pool":"p","sizeGiB":10,"address":"10.0.0.1","members":["` + b.store.SelfID() + `"],"others":[{"nqn":"nqn.2014-08.org.nvmexpress:uuid:other","name":"nas"}]}`

	for what, body := range map[string]string{
		"another address":   strings.Replace(wish, "10.0.0.1", "10.0.0.2", 1),
		"nobody":            `{"name":"data","pool":"p","sizeGiB":10,"address":"10.0.0.1","members":[],"others":[]}`,
		"itself":            `{"name":"data","pool":"p","sizeGiB":10,"address":"10.0.0.1","members":["` + a.store.SelfID() + `"],"others":[]}`,
		"no name for a NQN": strings.Replace(wish, "nqn.2014-08.org", "x", 1),
	} {
		if res, out := admin.req("POST", path, body); res.StatusCode != http.StatusUnprocessableEntity {
			t.Errorf("%s: %d %s", what, res.StatusCode, out)
		}
	}
	target.err = errors.New("port taken")
	if res, _ := admin.req("POST", path, wish); res.StatusCode < 400 || len(disks.vols) != 0 {
		t.Fatal("a volume was left behind:", res.StatusCode, disks.vols)
	}
	target.err = nil

	res, out := admin.req("POST", path, wish)
	if res.StatusCode != http.StatusCreated {
		t.Fatal(res.StatusCode, out)
	}
	if strings.Contains(out, "DHHC") {
		t.Fatal("the secret is in the answer")
	}
	var made struct {
		Export  ExportView
		Results []HostResult
	}
	if err := json.Unmarshal([]byte(out), &made); err != nil {
		t.Fatal(err)
	}
	e := made.Export
	if !e.Live || e.Volume != "nvme-data" || e.SizeBytes != 10<<30 || len(e.Guests) != 2 || len(made.Results) != 1 || !made.Results[0].OK || len(asked) != 1 {
		t.Fatalf("%+v %v", made, asked)
	}
	if disks.offered()["/pool/nvme-data"] == "" {
		t.Fatal("the volume is not protected")
	}
	if res, _ := admin.req("POST", path, wish); res.StatusCode != http.StatusUnprocessableEntity || len(disks.vols) != 1 {
		t.Fatal("the same name twice:", res.StatusCode)
	}

	// What others need to connect is for admins.
	if res, out := admin.req("GET", path+"/"+e.ID+"/access", ""); res.StatusCode != 200 || strings.Count(out, "--dhchap-secret=DHHC-1:00:") != 1 {
		t.Fatal(res.StatusCode, out)
	}
	op := a.signIn(t, "op")
	if res, _ := op.req("GET", path+"/"+e.ID+"/access", ""); res.StatusCode != http.StatusForbidden {
		t.Fatal("an operator sees the secret:", res.StatusCode)
	}
	if res, out := op.req("GET", path, ""); res.StatusCode != 200 || strings.Contains(out, "DHHC") {
		t.Fatal(res.StatusCode, out)
	}

	// Without the member: it is disconnected.
	if res, out := admin.req("PUT", path+"/"+e.ID, `{"members":[],"others":[{"nqn":"nqn.2014-08.org.nvmexpress:uuid:other"}]}`); res.StatusCode != 200 || tool.nqn != "" {
		t.Fatal(res.StatusCode, out, tool.calls)
	}
	if res, out := admin.req("PUT", path+"/"+e.ID, `{"members":["`+b.store.SelfID()+`"],"others":[]}`); res.StatusCode != 200 || tool.nqn != e.NQN {
		t.Fatal(res.StatusCode, out)
	}

	// A member that cannot be asked may use the disk.
	b.srv.Close()
	if res, _ := admin.req("DELETE", path+"/"+e.ID+"?volume=true", ""); res.StatusCode != http.StatusConflict || len(disks.vols) != 1 {
		t.Fatal(res.StatusCode, disks.vols)
	}
	if res, out := admin.req("DELETE", path+"/"+e.ID+"?volume=true&force=true", ""); res.StatusCode != http.StatusNoContent || len(disks.vols) != 0 || len(target.live) != 0 {
		t.Fatal(res.StatusCode, out, disks.vols)
	}
	if res, _ := admin.req("DELETE", path+"/"+e.ID, ""); res.StatusCode != http.StatusNotFound {
		t.Fatal(res.StatusCode)
	}
}
