package offsite

import (
	"bytes"
	"math/rand/v2"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/onurbaydas/virtomir/internal/s3"
)

const liveUUID = "11111111-2222-3333-4444-555555555555"

// makeBackup writes a backup folder with an image that compresses badly.
func makeBackup(t *testing.T, dir, id string, seed uint64) []byte {
	t.Helper()
	p := filepath.Join(dir, filepath.FromSlash(id))
	if err := os.MkdirAll(p, 0o755); err != nil {
		t.Fatal(err)
	}
	disk := make([]byte, 3<<20)
	r := rand.New(rand.NewPCG(seed, 1))
	for i := range disk {
		disk[i] = byte(r.Uint32())
	}
	for name, b := range map[string][]byte{"manifest.json": []byte(`{"name":"web"}`), "vda.qcow2": disk} {
		if err := os.WriteFile(filepath.Join(p, name), b, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return disk
}

// roundTrip does with a real tool what people do: create the repository, copy, keep two,
// list and bring one back.
func roundTrip(t *testing.T, cfg Config) *Store {
	t.Helper()
	if _, err := exec.LookPath(engines[cfg.Tool].prog); err != nil {
		t.Skip("no " + engines[cfg.Tool].prog)
	}
	ctx, state, backups := t.Context(), t.TempDir(), t.TempDir()
	s, err := Open(filepath.Join(state, "offsite.json"), filepath.Join(state, "cache"), "hv-01")
	if err != nil {
		t.Fatal(err)
	}
	cfg.KeepLast = 2
	if err := s.SetConfig(cfg); err != nil {
		t.Fatal(err)
	}
	t.Log(s.Status(ctx).Version)
	if _, err := s.Check(ctx, false); err == nil || !strings.Contains(err.Error(), "Create repository") {
		t.Errorf("before the repository exists: %v", err)
	}
	for range 2 { // the second time it is there
		if msg, err := s.Check(ctx, true); err != nil {
			t.Fatal(msg, err)
		}
	}
	ids := []string{"web-1111/20261220-010000", "web-1111/20261221-010000", "web-1111/20261222-010000"}
	var last []byte
	for i, id := range ids {
		last = makeBackup(t, backups, id, uint64(i))
		if _, err := s.Upload(ctx, backups, id, liveUUID, "web", nil); err != nil {
			t.Fatal(id, err)
		}
		time.Sleep(1100 * time.Millisecond) // Borg's names have seconds
	}
	list, err := s.Snapshots(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 2 || list[0].Backup != ids[2] || list[1].Backup != ids[1] {
		t.Fatalf("kept %+v", list)
	}
	if sn := list[0]; sn.DomainUUID != liveUUID || sn.Machine != "web" || sn.Host != "hv-01" || sn.SizeBytes < 3<<20 {
		t.Errorf("%+v", sn)
	}
	if _, err := s.Restore(ctx, backups, list[0].ID, nil); err == nil {
		t.Error("restored over a backup that is there")
	}
	back := t.TempDir()
	id, err := s.Restore(ctx, back, list[0].ID, nil)
	if err != nil || id != ids[2] {
		t.Fatal(id, err)
	}
	if got, err := os.ReadFile(filepath.Join(back, filepath.FromSlash(id), "vda.qcow2")); err != nil || !bytes.Equal(got, last) {
		t.Errorf("the image came back different: %v", err)
	}
	return s
}

// The tools that are installed do their work in a directory.
func TestRealTools(t *testing.T) {
	for _, tool := range []string{"restic", "borg", "kopia", "rclone"} {
		t.Run(tool, func(t *testing.T) {
			cfg := Config{Tool: tool, Repository: filepath.Join(t.TempDir(), "repo"), Password: "a long password"}
			if tool == "rclone" {
				cfg.Password = ""
			}
			s := roundTrip(t, cfg)
			if tool == "rclone" {
				return
			}
			cfg.Password = "wrong"
			if err := s.SetConfig(cfg); err != nil {
				t.Fatal(err)
			}
			if _, err := s.Check(t.Context(), true); err == nil || !strings.Contains(err.Error(), "password does not open it") {
				t.Errorf("a wrong password: %v", err)
			}
		})
	}
}

// Copies on S3 with Object Lock stay, whoever deletes them: VIRTOMIR_MINIO=/path/to/minio.
func TestRealLock(t *testing.T) {
	minio := os.Getenv("VIRTOMIR_MINIO")
	if minio == "" {
		t.Skip("VIRTOMIR_MINIO is not set")
	}
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := l.Addr().String()
	l.Close()
	cmd := exec.Command(minio, "server", "--address", addr, t.TempDir())
	cmd.Env = append(os.Environ(), "MINIO_ROOT_USER=admin", "MINIO_ROOT_PASSWORD=adminsecret")
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = cmd.Process.Kill(); _ = cmd.Wait() }()
	cl := &s3.Client{Endpoint: "http://" + addr, AccessKey: "admin", SecretKey: "adminsecret"}
	for i := 0; ; i++ {
		if _, err = cl.Buckets(t.Context()); err == nil {
			break
		}
		if i > 100 {
			t.Fatal(err)
		}
		time.Sleep(100 * time.Millisecond)
	}
	env := map[string]string{"AWS_ACCESS_KEY_ID": "admin", "AWS_SECRET_ACCESS_KEY": "adminsecret"}
	for _, tool := range []string{"restic", "kopia"} {
		t.Run(tool, func(t *testing.T) {
			if err := cl.CreateBucket(t.Context(), tool+"-locked", true); err != nil {
				t.Fatal(err)
			}
			s := roundTrip(t, Config{Tool: tool, Repository: "s3:http://" + addr + "/" + tool + "-locked/vm", Password: "a long password", Env: env, ImmutabilityDays: 3})
			list, err := s.Snapshots(t.Context())
			if err != nil || list[0].LockedUntil == nil || time.Until(*list[0].LockedUntil) < 71*time.Hour {
				t.Errorf("%+v %v", list, err)
			}
		})
	}
	t.Run("a bucket without a lock", func(t *testing.T) {
		if err := cl.CreateBucket(t.Context(), "plain", false); err != nil {
			t.Fatal(err)
		}
		s, _ := Open(filepath.Join(t.TempDir(), "offsite.json"), t.TempDir(), "hv-01")
		if err := s.SetConfig(Config{Tool: "restic", Repository: "s3:http://" + addr + "/plain/vm", Password: "p", Env: env, ImmutabilityDays: 3}); err != nil {
			t.Fatal(err)
		}
		if _, err := s.Check(t.Context(), true); err == nil || !strings.Contains(err.Error(), "no Object Lock") {
			t.Error(err)
		}
	})
}
