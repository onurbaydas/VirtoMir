package ids

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"
)

var quiet = slog.New(slog.DiscardHandler)

type fakeEngine struct {
	rules   atomic.Int32
	rulesOK atomic.Bool
	mu      sync.Mutex
	listens [][]string
	found   func(Finding)
	fail    chan error
}

func (f *fakeEngine) Rules(context.Context) (int, error) {
	f.rules.Add(1)
	if !f.rulesOK.Load() {
		return 0, errors.New("no network")
	}
	return 40000, nil
}

func (f *fakeEngine) Listen(ctx context.Context, bridges []string, up func(), found func(Finding)) error {
	f.mu.Lock()
	f.listens, f.found = append(f.listens, bridges), found
	f.mu.Unlock()
	up()
	select {
	case <-ctx.Done():
		return nil
	case err := <-f.fail:
		return err
	}
}

func (f *fakeEngine) heard() [][]string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.listens)
}

func (f *fakeEngine) send(x Finding) {
	f.mu.Lock()
	to := f.found
	f.mu.Unlock()
	to(x)
}

func TestService(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		dir := t.TempDir()
		f := &fakeEngine{fail: make(chan error)}
		s, err := Open(dir, f, quiet)
		if err != nil {
			t.Fatal(err)
		}
		var two atomic.Bool
		bridges := []string{"br0"}
		s.Bridges = func() []string {
			if two.Load() {
				return []string{"br0", "br1"}
			}
			return bridges
		}
		var told []Finding
		s.Found = func(x Finding) { told = append(told, x) }
		ctx, stop := context.WithCancel(t.Context())
		ended := make(chan struct{})
		go func() { s.Run(ctx); close(ended) }()
		synctest.Wait()
		if len(f.heard()) != 0 || f.rules.Load() != 0 {
			t.Fatal("it does something while it is off")
		}
		if err := s.Switch(true); err != nil {
			t.Fatal(err)
		}
		synctest.Wait()
		if x := s.State(); x.Running || !strings.Contains(x.Error, "no network") {
			t.Errorf("without rules: %+v", x)
		}
		f.rulesOK.Store(true)
		time.Sleep(2 * time.Minute)
		synctest.Wait()
		if x := s.State(); !x.Running || x.Error != "" || x.Rules != 40000 || !slices.Equal(x.Bridges, bridges) {
			t.Fatalf("%+v", x)
		}

		at := time.Now()
		f.send(Finding{Rule: 1, What: "a", From: "10.0.0.5", To: "10.0.0.6", Last: at})
		f.send(Finding{Rule: 1, What: "a", From: "10.0.0.5", To: "10.0.0.6", Last: at.Add(time.Minute)})
		f.send(Finding{Rule: 2, What: "b", From: "10.0.0.7", To: "10.0.0.6", Last: at})
		if x := s.State().Findings; len(x) != 2 || x[0].Times != 2 || !x[0].First.Equal(at) || len(told) != 2 {
			t.Errorf("%+v, told %d times", x, len(told))
		}
		f.send(Finding{Rule: 1, What: "a", From: "10.0.0.5", To: "10.0.0.6", Last: at.Add(26 * time.Hour)})
		if len(told) != 3 {
			t.Error("it came back after a day, and nobody heard of it")
		}
		if err := s.Hush(Quiet{Rule: 2, Address: "::ffff:10.0.0.7"}, true); err != nil || len(s.State().Findings) != 1 {
			t.Errorf("quiet: %v %+v", err, s.State().Findings)
		}
		f.send(Finding{Rule: 2, From: "10.0.0.7", To: "10.0.0.6", Last: at})
		f.send(Finding{Rule: 2, From: "10.0.0.8", To: "10.0.0.6", Last: at})
		if n := len(s.State().Findings); n != 2 {
			t.Errorf("%d findings, want the one of another address", n)
		}
		if err := s.Hush(Quiet{Rule: 9}, false); !errors.Is(err, ErrNotFound) {
			t.Error(err)
		}

		// Another bridge, newer rules, a crash: each time it starts again.
		two.Store(true)
		time.Sleep(time.Minute)
		synctest.Wait()
		if l := f.heard(); len(l) != 2 || len(l[1]) != 2 {
			t.Errorf("listened %v", l)
		}
		had := f.rules.Load()
		time.Sleep(25 * time.Hour)
		synctest.Wait()
		if f.rules.Load() != had+1 || len(f.heard()) != 3 {
			t.Errorf("rules fetched %d times, listened %d times", f.rules.Load()-had, len(f.heard()))
		}
		f.fail <- errors.New("out of memory")
		synctest.Wait()
		if x := s.State(); x.Running || !strings.Contains(x.Error, "out of memory") {
			t.Errorf("%+v", x)
		}
		time.Sleep(2 * time.Minute)
		synctest.Wait()
		if !s.State().Running {
			t.Error("it did not come back")
		}
		// No new rules: the old ones go on.
		f.rulesOK.Store(false)
		time.Sleep(26 * time.Hour)
		synctest.Wait()
		if !s.State().Running {
			t.Errorf("%+v", s.State())
		}
		if err := s.Switch(false); err != nil {
			t.Fatal(err)
		}
		synctest.Wait()
		if s.State().Running {
			t.Error("still on")
		}
		stop()
		<-ended

		again, err := Open(dir, f, quiet)
		if x := again.State(); err != nil || x.On || len(x.Findings) != 2 || len(x.Quiet) != 1 {
			t.Errorf("after a restart: %+v %v", x, err)
		}
		again.now = func() time.Time { return time.Now().Add(40 * 24 * time.Hour) }
		again.tidy()
		if len(again.State().Findings) != 0 {
			t.Error("old findings stay")
		}
	})
}

func TestTooMany(t *testing.T) {
	s, _ := Open("", nil, quiet)
	at := time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC)
	for i := range maxFindings + 10 {
		s.take(Finding{Rule: i + 1, Last: at.Add(time.Duration(i) * time.Second)})
	}
	if f := s.State().Findings; len(f) != maxFindings || f[len(f)-1].Rule != 11 {
		t.Errorf("%d, the oldest is %d", len(f), f[len(f)-1].Rule)
	}
}

func TestReadEvents(t *testing.T) {
	var got []Finding
	err := readEvents(strings.NewReader(`{"timestamp":"2027-01-01T10:57:05.441655+0300","in_iface":"virbr0","event_type":"alert","src_ip":"192.168.122.20","src_port":80,"dest_ip":"2001:0db8:0000:0000:0000:0000:0000:0001","dest_port":39262,"proto":"TCP","alert":{"signature_id":2100498,"signature":"GPL ATTACK_RESPONSE id check returned root","category":"Potentially Bad Traffic","severity":2}}
half
{"event_type":"stats"}
`), func(f Finding) { got = append(got, f) })
	if err != nil || len(got) != 1 {
		t.Fatalf("%v %v", got, err)
	}
	if f := got[0]; f.Rule != 2100498 || f.Port != 80 || f.To != "2001:db8::1" || f.Protocol != "tcp" || f.Bridge != "virbr0" || f.Last.Hour() != 7 {
		t.Errorf("%+v", f)
	}
}

func archive(t *testing.T, files map[string]string) []byte {
	t.Helper()
	var b bytes.Buffer
	z := gzip.NewWriter(&b)
	w := tar.NewWriter(z)
	for n, s := range files {
		if err := w.WriteHeader(&tar.Header{Name: "rules/" + n, Mode: 0o644, Size: int64(len(s))}); err != nil {
			t.Fatal(err)
		}
		io.WriteString(w, s)
	}
	w.Close()
	z.Close()
	return b.Bytes()
}

func TestReadRules(t *testing.T) {
	rules, class, err := readRules(bytes.NewReader(archive(t, map[string]string{"emerging-scan.rules": "alert a", "emerging-games.rules": "alert b", "tor.rules": "alert c", "classification.config": "x", "sid-msg.map": "y"})))
	if err != nil || string(class) != "x" || !strings.Contains(string(rules), "alert a\n") || !strings.Contains(string(rules), "alert c\n") || strings.Contains(string(rules), "alert b") {
		t.Errorf("%q %q %v", rules, class, err)
	}
	if _, _, err := readRules(bytes.NewReader(archive(t, map[string]string{"tor.rules": "alert c"}))); err == nil {
		t.Error("an archive without classes is taken")
	}
}

func TestConfig(t *testing.T) {
	c, err := Suricata{Dir: "/x"}.config([]string{"br0", "vmbr1.20"})
	if err != nil || strings.Count(c, "- interface:") != 2 || !strings.Contains(c, "disable-offloading: false") || strings.Contains(c, "%!") {
		t.Errorf("%v\n%s", err, c)
	}
	if _, err := (Suricata{}).config([]string{"br0\"\n"}); !errors.Is(err, ErrInvalid) {
		t.Error(err)
	}
	for n, own := range map[string]bool{"docker0": true, "br-0123456789ab": true, "podman1": true, "br0": false, "virbr0": false, "br-lan": false} {
		if ofContainers.MatchString(n) != own {
			t.Error(n)
		}
	}
}

// TestLive runs the real Suricata as root on a throwaway machine: VIRTOMIR_LIVE_IDS=<interface>,
// one with the address VIRTOMIR_LIVE_IDS_ADDR (127.0.0.1 for lo).
func TestLive(t *testing.T) {
	dev := os.Getenv("VIRTOMIR_LIVE_IDS")
	if dev == "" {
		t.Skip("VIRTOMIR_LIVE_IDS is not set")
	}
	x := Suricata{Dir: DefaultDir, URL: RulesURL}
	if err := Prepare(t.Context()); err != nil {
		t.Fatal(err)
	}
	n, err := x.Rules(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("%d rules", n)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		io.WriteString(w, "uid=0(root) gid=0(root) groups=0(root)\n")
	}))
	defer srv.Close()
	ctx, stop := context.WithTimeout(t.Context(), 3*time.Minute)
	defer stop()
	found, up := make(chan Finding, 100), make(chan struct{})
	ended := make(chan error, 1)
	began := time.Now()
	go func() { ended <- x.Listen(ctx, []string{dev}, func() { close(up) }, func(f Finding) { found <- f }) }()
	select {
	case <-up:
		t.Logf("listens after %s", time.Since(began).Round(time.Second))
	case err := <-ended:
		t.Fatal(err)
	}
	for i := 0; ; i++ {
		if res, err := http.Get(srv.URL); err == nil {
			io.Copy(io.Discard, res.Body)
			res.Body.Close()
		}
		http.DefaultClient.CloseIdleConnections()
		select {
		case f := <-found:
			t.Logf("%+v", f)
			if f.Rule != 2100498 {
				continue
			}
			stop()
			if err := <-ended; err != nil {
				t.Error(err)
			}
			return
		case err := <-ended:
			t.Fatalf("ended: %v", err)
		case <-time.After(2 * time.Second):
			if i > 20 {
				t.Fatal("nothing was found")
			}
		}
	}
}
