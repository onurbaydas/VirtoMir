package vmware

import (
	"archive/tar"
	"bytes"
	"crypto/tls"
	"errors"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/vmware/govmomi"
	"github.com/vmware/govmomi/find"
	"github.com/vmware/govmomi/simulator"
	"github.com/vmware/govmomi/vapi/library"
	"github.com/vmware/govmomi/vapi/rest"
	_ "github.com/vmware/govmomi/vapi/simulator" // the REST side of the simulated vCenter
	"github.com/vmware/govmomi/vim25/soap"
)

func TestLibraries(t *testing.T) {
	model := simulator.VPX()
	defer model.Remove()
	if err := model.Create(); err != nil {
		t.Fatal(err)
	}
	model.Service.TLS = new(tls.Config)
	model.Service.RegisterEndpoints = true
	model.Service.Listen = &url.URL{User: url.UserPassword("user", "pass")}
	s := model.Service.NewServer()
	defer s.Close()
	ctx := t.Context()

	c, err := govmomi.NewClient(ctx, s.URL, true)
	if err != nil {
		t.Fatal(err)
	}
	ds, err := find.NewFinder(c.Client).DatastoreOrDefault(ctx, "*")
	if err != nil {
		t.Fatal(err)
	}
	rc := rest.NewClient(c.Client)
	if err := rc.Login(ctx, url.UserPassword("user", "pass")); err != nil {
		t.Fatal(err)
	}
	m := library.NewManager(rc)
	lib, err := m.CreateLibrary(ctx, library.Library{Name: "golden", Type: "LOCAL", Storage: []library.StorageBacking{{DatastoreID: ds.Reference().Value, Type: "DATASTORE"}}})
	if err != nil {
		t.Fatal(err)
	}
	files := map[string][]byte{"web-disk1.img": bytes.Repeat([]byte("disk"), 400), "web.ovf": []byte("<Envelope/>")}
	ids := map[string]string{}
	for name, kind := range map[string]string{"web": library.ItemTypeOVF, "tools": library.ItemTypeISO, "tmpl": library.ItemTypeVMTX} {
		if ids[name], err = m.CreateLibraryItem(ctx, library.Item{Name: name, Type: kind, LibraryID: lib}); err != nil {
			t.Fatal(err)
		}
	}
	session, err := m.CreateLibraryItemUpdateSession(ctx, library.Session{LibraryItemID: ids["web"]})
	if err != nil {
		t.Fatal(err)
	}
	for name, body := range files {
		up, err := m.AddLibraryItemFile(ctx, session, library.UpdateFile{Name: name, SourceType: "PUSH", Size: int64(len(body))})
		if err != nil {
			t.Fatal(err)
		}
		at, _ := url.Parse(up.UploadEndpoint.URI)
		p := soap.DefaultUpload
		p.ContentLength = int64(len(body))
		if err := rc.Upload(ctx, bytes.NewReader(body), at, &p); err != nil {
			t.Fatal(err)
		}
	}
	if err := m.CompleteLibraryItemUpdateSession(ctx, session); err != nil {
		t.Fatal(err)
	}

	conn := Connection{URL: "https://" + s.URL.Host, Username: "user", Password: "pass", Thumbprint: strings.ToLower(strings.ReplaceAll(soap.ThumbprintSHA256(s.Certificate()), ":", "")), Insecure: true}
	list, err := Libraries(ctx, conn)
	if err != nil || len(list) != 2 || list[0].Name != "tmpl" || list[0].Blocked == "" || list[1].Name != "web" || list[1].Blocked != "" || list[1].Library != "golden" {
		t.Fatalf("%+v %v", list, err)
	}
	out := filepath.Join(t.TempDir(), "web.ova")
	err = ReadLibraryItem(ctx, conn, ids["web"], func(string) {}, func(r io.Reader) error {
		f, err := os.Create(out)
		if err != nil {
			return err
		}
		_, err = io.Copy(f, r)
		return errors.Join(err, f.Close())
	})
	if err != nil {
		t.Fatal(err)
	}
	f, _ := os.Open(out)
	defer f.Close()
	tr, names := tar.NewReader(f), ""
	for {
		h, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		if got, _ := io.ReadAll(tr); !bytes.Equal(got, files[h.Name]) {
			t.Errorf("%s came different (%d bytes)", h.Name, len(got))
		}
		names += h.Name + " "
	}
	if names != "web.ovf web-disk1.img " { // the import reads the descriptor first
		t.Error(names)
	}
	// Whoever reads gives up early: nothing hangs, and their reason is the one that comes back.
	stop := errors.New("the pool is full")
	if err := ReadLibraryItem(ctx, conn, ids["web"], func(string) {}, func(io.Reader) error { return stop }); !errors.Is(err, stop) {
		t.Error(err)
	}
	conn.ESXi = true
	if _, err := Libraries(ctx, conn); !errors.Is(err, ErrInvalid) {
		t.Error(err)
	}
}
