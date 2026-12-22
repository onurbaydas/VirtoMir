package offsite

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestPBS(t *testing.T) {
	const uuid = "1a2b3c4d-0000-0000-0000-000000000000"
	notes := map[string]string{} // snapshot → comment
	size := map[string]int64{}
	var failure error
	f := &fake{}
	s := newStore(t, f)
	f.reply = func(args []string, _ func(string)) ([]byte, error) {
		if failure != nil {
			return nil, failure
		}
		arg := func(flag string) string {
			for i, a := range args {
				if a == flag {
					return args[i+1]
				}
			}
			return ""
		}
		switch args[0] + " " + args[1] {
		case "key create":
			return nil, os.WriteFile(args[2], []byte(`{"kdf":null}`), 0o644)
		case "snapshot list":
			list := []map[string]any{{"backup-type": "vm", "backup-id": "100", "backup-time": 5, "comment": "a machine of Proxmox"}}
			for id, c := range notes {
				_ = id
				list = append(list, map[string]any{"backup-type": "vm", "backup-id": uuid, "backup-time": size[id], "comment": c, "size": 42, "verification": map[string]string{"state": "ok"}})
			}
			return json.Marshal(list)
		case "snapshot notes":
			notes[args[3]] = args[4]
		}
		switch args[0] {
		case "backup":
			var n int64
			_, _ = fmt.Sscan(arg("--backup-time"), &n)
			size["last"] = n
			if arg("--crypt-mode") != "encrypt" || arg("--keyfile") == "" || arg("--ns") != "site/a" {
				t.Errorf("backup %v", args)
			}
		case "restore":
			if err := os.MkdirAll(args[3], 0o755); err != nil {
				return nil, err
			}
			return nil, os.WriteFile(filepath.Join(args[3], "manifest.json"), []byte("{}"), 0o600)
		}
		return nil, nil
	}
	cfg := Config{Tool: "pbs", Repository: "backup@pbs!virtomir@pbs.example.com:store1", Password: "tok", Namespace: "site/a", Fingerprint: strings.Repeat("AB", 32), KeepLast: 2}
	if err := s.SetConfig(cfg); err != nil {
		t.Fatal(err)
	}
	for _, bad := range []Config{{Tool: "pbs", Repository: "pbs.example.com"}, {Tool: "pbs", Repository: cfg.Repository, Namespace: "../x"}, {Tool: "pbs", Repository: cfg.Repository, Fingerprint: "AB"}} {
		if s.SetConfig(bad) == nil {
			t.Errorf("accepted %+v", bad)
		}
	}
	if _, err := s.Key(); err == nil {
		t.Error("a key before there is one")
	}
	if _, err := s.Check(t.Context(), true); err != nil {
		t.Fatal(err)
	}
	if st, err := os.Stat(s.keyFile()); err != nil || st.Mode().Perm() != 0o600 {
		t.Errorf("the key's file: %v %v", st, err)
	}
	env := strings.Join(f.envs[0], " ")
	if !strings.Contains(env, "PBS_PASSWORD=tok") || !strings.Contains(env, "PBS_FINGERPRINT=ab:ab:") || strings.Contains(strings.Join(f.calls[0], " "), "tok ") {
		t.Errorf("env %s", env)
	}
	dir := t.TempDir()
	id := "web-1a2b3c4d/20261016-101500"
	src := filepath.Join(dir, filepath.FromSlash(id))
	_ = os.MkdirAll(src, 0o755)
	_ = os.WriteFile(filepath.Join(src, "manifest.json"), []byte("{}"), 0o644)
	snap, err := s.Upload(t.Context(), dir, id, uuid, "web, prod", nil)
	if err != nil {
		t.Fatal(err)
	}
	for k := range notes {
		size[k] = size["last"]
		if k != snap && !strings.HasPrefix(k, "vm/"+uuid+"/") {
			t.Errorf("note on %s, made %s", k, snap)
		}
	}
	if last := strings.Join(f.calls[len(f.calls)-1], " "); !strings.HasPrefix(last, "prune vm/"+uuid+" --keep-last 2") {
		t.Errorf("retention: %s", last)
	}
	list, err := s.Snapshots(t.Context())
	if err != nil || len(list) != 1 || list[0].Backup != id || list[0].DomainUUID != uuid || list[0].Verified != "ok" || notes[list[0].ID] == "" {
		t.Fatalf("%+v %v", list, err)
	}
	_ = os.RemoveAll(src)
	if _, err := s.Restore(t.Context(), dir, list[0].ID, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(src, "manifest.json")); err != nil {
		t.Error(err)
	}
	failure = errors.New("Error: certificate validation failed - x")
	if _, err := s.Check(t.Context(), false); err == nil || !strings.Contains(err.Error(), "Show Fingerprint") {
		t.Error(err)
	}
}
