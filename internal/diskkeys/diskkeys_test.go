package diskkeys

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/onurbaydas/virtomir/internal/sharedstore"
)

// fakeVault answers like Vault's transit and KV engines.
type fakeVault struct {
	version int
	kv      map[string]string
	sealed  bool
	logins  int
}

func (f *fakeVault) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	say := func(code int, v any) { w.WriteHeader(code); _ = json.NewEncoder(w).Encode(v) }
	if f.sealed {
		say(503, map[string]any{"errors": []string{"Vault is sealed"}})
		return
	}
	path := strings.TrimPrefix(r.URL.Path, "/v1/")
	var in struct {
		Plaintext, Ciphertext string
		RoleID                string `json:"role_id"`
		Data                  struct{ Passphrase string }
	}
	_ = json.NewDecoder(r.Body).Decode(&in)
	if path == "auth/approle/login" && in.RoleID == "role" {
		f.logins++
		say(200, map[string]any{"auth": map[string]string{"client_token": "good"}})
		return
	}
	if r.Header.Get("X-Vault-Token") != "good" {
		say(403, map[string]any{"errors": []string{"permission denied"}})
		return
	}
	data := func(k, v string) { say(200, map[string]any{"data": map[string]string{k: v}}) }
	switch {
	case path == "auth/token/lookup-self":
		data("display_name", "tester")
	case path == "transit/keys/virtomir/rotate":
		f.version++
	case path == "transit/encrypt/virtomir":
		data("ciphertext", "vault:v"+strconv.Itoa(f.version)+":"+in.Plaintext)
	case path == "transit/rewrap/virtomir":
		data("ciphertext", "vault:v"+strconv.Itoa(f.version)+":"+strings.SplitN(in.Ciphertext, ":", 3)[2])
	case path == "transit/decrypt/virtomir":
		data("plaintext", strings.SplitN(in.Ciphertext, ":", 3)[2])
	case strings.HasPrefix(path, "secret/data/") && r.Method == http.MethodPost:
		f.kv[strings.TrimPrefix(path, "secret/data/")] = in.Data.Passphrase
	case strings.HasPrefix(path, "secret/data/"):
		if v, ok := f.kv[strings.TrimPrefix(path, "secret/data/")]; ok {
			say(200, map[string]any{"data": map[string]any{"data": map[string]string{"passphrase": v}}})
		} else {
			say(404, map[string]any{"errors": []string{}})
		}
	case strings.HasPrefix(path, "secret/metadata/"):
		delete(f.kv, strings.TrimPrefix(path, "secret/metadata/"))
	default:
		say(404, map[string]any{"errors": []string{}})
	}
}

func open(t *testing.T) *Store {
	t.Helper()
	s, err := Open(filepath.Join(t.TempDir(), "keys.sealed"))
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func withVault(t *testing.T, s *Store, kind string) (*fakeVault, *httptest.Server, Service) {
	t.Helper()
	f := &fakeVault{version: 1, kv: map[string]string{}}
	srv := httptest.NewTLSServer(f)
	t.Cleanup(srv.Close)
	ca := string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: srv.Certificate().Raw}))
	sv, err := s.SaveService(context.Background(), Service{Name: "vault", Kind: kind, Address: srv.URL + "/", Token: "good", CACert: ca})
	if err != nil {
		t.Fatal(err)
	}
	return f, srv, sv
}

func newKey(t *testing.T, s *Store, service string) Info {
	t.Helper()
	k, err := s.New(context.Background(), service, "", "AAAA", "web1", "vda")
	if err != nil {
		t.Fatal(err)
	}
	return k
}

func TestBuiltinKeyLife(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "keys.sealed")
	s, _ := Open(path)
	k := newKey(t, s, "")
	pass, err := s.DiskKey(ctx, strings.ToUpper(k.ID))
	if err != nil || len(pass) != 43 {
		t.Fatalf("key %q %v", pass, err)
	}
	if raw, _ := os.ReadFile(path); bytes.Contains(raw, pass) || bytes.Contains(raw, []byte("web1")) {
		t.Error("the file is readable")
	}
	s, err = Open(path) // after a restart
	if err != nil {
		t.Fatal(err)
	}
	if again, err := s.DiskKey(ctx, k.ID); err != nil || !bytes.Equal(again, pass) {
		t.Fatalf("after a restart: %v", err)
	}
	_ = s.Lock(k.ID, true)
	var no *Refusal
	if _, err := s.DiskKey(ctx, k.ID); !errors.As(err, &no) || !strings.Contains(err.Error(), "locked") {
		t.Errorf("a locked key: %v", err)
	}
	_ = s.Lock(k.ID, false)
	if err := s.Destroy(ctx, k.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.DiskKeys(ctx, k.ID); !errors.As(err, &no) {
		t.Errorf("a destroyed key: %v", err)
	}
	if err := s.Lock(k.ID, false); err == nil {
		t.Error("a destroyed key was unlocked")
	}
	if _, err := s.DiskKey(ctx, "nope"); !errors.Is(err, sharedstore.ErrNotFound) {
		t.Errorf("unknown key: %v", err)
	}
}

func TestVaultServices(t *testing.T) {
	ctx := context.Background()
	for _, kind := range []string{Transit, KV} {
		s := open(t)
		f, srv, sv := withVault(t, s, kind)
		if sv.Token != "" || s.Services()[1].Token != "" {
			t.Error("the token is shown")
		}
		k := newKey(t, s, sv.ID)
		pass, err := s.DiskKey(ctx, k.ID)
		if err != nil {
			t.Fatal(err)
		}
		if raw, _ := json.Marshal(s.Bundle().Keys); bytes.Contains(raw, pass) {
			t.Errorf("%s: the passphrase itself is kept here", kind)
		}
		if err := s.DeleteService(sv.ID); err == nil {
			t.Error("a service with keys was deleted")
		}
		f.sealed = true
		var away *AwayError
		if _, err := s.DiskKey(ctx, k.ID); !errors.As(err, &away) || !strings.Contains(err.Error(), "vault does not answer") {
			t.Errorf("sealed: %v", err)
		}
		if err := s.Destroy(ctx, k.ID); kind == KV && !errors.As(err, &away) {
			t.Errorf("destroyed while the service is away: %v", err)
		}
		f.sealed = false
		if kind == KV {
			if err := s.Move(ctx, k.ID, BuiltinID); err != nil || len(f.kv) != 0 {
				t.Errorf("move: %v %v", err, f.kv)
			}
			if b, err := s.DiskKey(ctx, k.ID); err != nil || !bytes.Equal(b, pass) {
				t.Errorf("after the move: %v", err)
			}
			if err := s.DeleteService(sv.ID); err != nil {
				t.Error(err)
			}
		}
		srv.Close()
	}
}

func TestTransitRewrap(t *testing.T) {
	ctx := context.Background()
	s := open(t)
	_, _, sv := withVault(t, s, Transit)
	k := newKey(t, s, sv.ID)
	pass, _ := s.DiskKey(ctx, k.ID)
	n, err := s.Rewrap(ctx, sv.ID)
	if err != nil || n != 1 || !strings.HasPrefix(s.Bundle().Keys[0].Now.Ref, "vault:v2:") {
		t.Fatalf("rewrap %d %v %+v", n, err, s.Bundle().Keys)
	}
	if b, err := s.DiskKey(ctx, k.ID); err != nil || !bytes.Equal(b, pass) {
		t.Errorf("the passphrase changed: %v", err)
	}
}

func TestServiceSettings(t *testing.T) {
	ctx := context.Background()
	s := open(t)
	f, srv, sv := withVault(t, s, KV)
	// The saved token is not sent to another address.
	other := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Vault-Token") != "" {
			t.Error("the token went to another server")
		}
	}))
	defer other.Close()
	moved := sv
	moved.Address = other.URL
	if _, err := s.SaveService(ctx, moved); !errors.Is(err, sharedstore.ErrInvalid) {
		t.Errorf("a new address without a new token: %v", err)
	}
	same := sv
	same.Name = "renamed"
	if got, err := s.SaveService(ctx, same); err != nil || got.Name != "renamed" || got.Version != 2 {
		t.Errorf("rename: %+v %v", got, err)
	}
	role := sv
	role.ID, role.RoleID, role.SecretID = "", "role", "x"
	if _, err := s.SaveService(ctx, role); err != nil || f.logins == 0 {
		t.Errorf("approle: %v", err)
	}
	for _, bad := range []Service{
		{Name: "x", Kind: KV, Address: "http://vault.example.com", Token: "t"},
		{Name: "x", Kind: KV, Address: srv.URL, Token: "t", Mount: "../sys"},
		{Name: "x", Kind: Transit, Address: srv.URL, Token: "t", KeyName: "a/b"},
		{Name: "x", Kind: KMIP, Address: "kms:5696"},
		{Name: "x", Kind: "other"},
		{Name: "", Kind: KV, Address: srv.URL, Token: "t"},
	} {
		if _, err := s.SaveService(ctx, bad); !errors.Is(err, sharedstore.ErrInvalid) {
			t.Errorf("%+v: %v", bad, err)
		}
	}
	role.Token, role.RoleID, role.SecretID = "wrong", "", ""
	if _, err := s.SaveService(ctx, role); err == nil {
		t.Error("a service that refuses us was saved")
	}
}

func TestRekeySurvivesInterruption(t *testing.T) {
	ctx := context.Background()
	s := open(t)
	k := newKey(t, s, "")
	first, _ := s.DiskKey(ctx, k.ID)
	refused := errors.New("has snapshots")
	if err := s.Rekey(ctx, k.ID, "", func(_, _ []byte) error { return &Untouched{refused} }); !errors.Is(err, refused) {
		t.Fatal(err)
	}
	if b, err := s.DiskKey(ctx, k.ID); err != nil || !bytes.Equal(b, first) {
		t.Fatalf("a change that never began locks the disk: %v", err)
	}
	var next1 []byte
	boom := errors.New("power cut")
	if err := s.Rekey(ctx, k.ID, "", func(old, next []byte) error { next1 = bytes.Clone(next); return boom }); !errors.Is(err, boom) {
		t.Fatal(err)
	}
	if _, err := s.DiskKey(ctx, k.ID); err == nil || !strings.Contains(err.Error(), "interrupted") {
		t.Errorf("half changed: %v", err)
	}
	if all, _ := s.DiskKeys(ctx, k.ID); len(all) != 2 {
		t.Errorf("both must be known: %d", len(all))
	}
	if err := s.Rekey(ctx, k.ID, "", func(old, next []byte) error {
		if !bytes.Equal(old, first) || !bytes.Equal(next, next1) {
			t.Error("the second run uses other passphrases")
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if b, err := s.DiskKey(ctx, k.ID); err != nil || !bytes.Equal(b, next1) {
		t.Errorf("after the change: %v", err)
	}
	if all, _ := s.DiskKeys(ctx, k.ID); len(all) != 2 || !bytes.Equal(all[1], first) {
		t.Error("the old passphrase is needed for older backups")
	}
	if err := s.DropOld(ctx, k.ID); err != nil {
		t.Fatal(err)
	}
	if all, _ := s.DiskKeys(ctx, k.ID); len(all) != 1 {
		t.Error("the old passphrase is still there")
	}
}

func TestRecoveryFile(t *testing.T) {
	ctx := context.Background()
	a := open(t)
	k := newKey(t, a, "")
	pass, _ := a.DiskKey(ctx, k.ID)
	if _, err := a.Export(ctx, "short", nil); err == nil {
		t.Error("a short password was taken")
	}
	r, err := a.Export(ctx, "correct horse battery", nil)
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(r)
	if bytes.Contains(raw, pass) || bytes.Contains(raw, []byte(base64.StdEncoding.EncodeToString(pass))) {
		t.Error("the key is readable in the file")
	}
	if i, _ := a.Info(k.ID); i.Exported.IsZero() {
		t.Error("the export is not noted")
	}
	b := open(t)
	if _, err := b.Import(ctx, r, "wrong password!", BuiltinID); err == nil {
		t.Error("the wrong password opened it")
	}
	if n, err := b.Import(ctx, r, "correct horse battery", BuiltinID); n != 1 || err != nil {
		t.Fatalf("import %d %v", n, err)
	}
	if got, err := b.DiskKey(ctx, k.ID); err != nil || !bytes.Equal(got, pass) {
		t.Errorf("recovered %v", err)
	}
	if n, _ := b.Import(ctx, r, "correct horse battery", BuiltinID); n != 0 {
		t.Error("a key that is there was replaced")
	}
}

func TestMembersAgree(t *testing.T) {
	ctx := context.Background()
	a, b := open(t), open(t)
	k := newKey(t, a, "")
	if n, err := b.Merge(a.Bundle()); n != 1 || err != nil || a.Digest() != b.Digest() {
		t.Fatalf("merge %d %v", n, err)
	}
	if n, _ := b.Merge(a.Bundle()); n != 0 {
		t.Error("the same list changed something")
	}
	// Both change it at once: destroying wins, on both.
	_ = a.Lock(k.ID, true)
	_ = b.Destroy(ctx, k.ID)
	_, _ = a.Merge(b.Bundle())
	_, _ = b.Merge(a.Bundle())
	if i, _ := a.Info(k.ID); i.State != Destroyed || a.Digest() != b.Digest() {
		t.Errorf("state %s", i.State)
	}
	if _, err := a.Merge(Bundle{Keys: []Key{{ID: "../x", State: Active}}}); err == nil {
		t.Error("a bad entry was taken")
	}
}

func TestGuestKeyStaysAway(t *testing.T) {
	ctx := context.Background()
	s := open(t)
	g, _ := s.New(ctx, "", UseGuest, "AAAA", "sealed1", "data")
	d := newKey(t, s, "")
	if _, err := s.DiskKey(ctx, g.ID); err == nil {
		t.Error("a guest's key was given to the host")
	}
	if _, err := s.GuestKey(ctx, d.ID); err == nil {
		t.Error("a host key was given to a guest")
	}
	if b, err := s.GuestKey(ctx, g.ID); err != nil || len(b) == 0 {
		t.Error(err)
	}
	if _, err := s.DiskKeys(ctx, g.ID); err == nil {
		t.Error("a guest's key was given to the host for a backup")
	}
}
