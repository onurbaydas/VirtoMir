package workflows

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"
)

const (
	db  = "11111111-2222-3333-4444-555555555555"
	web = "22222222-2222-3333-4444-555555555555"
)

// fake is two machines whose programs run on this computer.
type fake struct {
	mu      sync.Mutex
	on      map[string]bool
	calls   []string
	notices []string
	snaps   []string
	fail    string // a part of the path that is refused
}

func (f *fake) Notice(s, t string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.notices = append(f.notices, s+" | "+t)
}

func (f *fake) Machine(_ context.Context, uuid string) (Machine, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	on, ok := f.on[uuid]
	if !ok {
		return Machine{}, errors.New("the machine does not exist any more")
	}
	return Machine{UUID: uuid, Name: map[string]string{db: "db", web: "web"}[uuid], Host: "h", On: on}, nil
}

func (f *fake) Call(ctx context.Context, by, host, method, path string, in, out any) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	part := strings.SplitN(strings.TrimPrefix(path, "/api/v1/"), "/", 3)
	rest := ""
	if len(part) == 3 {
		rest = part[2]
	}
	if method != http.MethodGet && rest != "guest/exec" {
		f.calls = append(f.calls, strings.TrimSpace(method+" "+map[string]string{db: "db", web: "web"}[part[1]]+" "+rest))
	}
	if f.fail != "" && strings.Contains(path, f.fail) {
		return errors.New("refused")
	}
	give := func(v any) error { raw, _ := json.Marshal(v); return json.Unmarshal(raw, out) }
	switch {
	case rest == "actions/start":
		f.on[part[1]] = true
	case rest == "actions/shutdown":
		f.on[part[1]] = false
	case rest == "guest/exec":
		if !f.on[part[1]] {
			return errors.New("the agent does not answer")
		}
		raw, _ := json.Marshal(in)
		var b struct{ Argv []string }
		_ = json.Unmarshal(raw, &b)
		cmd := exec.CommandContext(ctx, b.Argv[0], b.Argv[1:]...)
		var o, e strings.Builder
		cmd.Stdout, cmd.Stderr = &o, &e
		_ = cmd.Run()
		return give(map[string]any{"stdout": o.String(), "stderr": e.String(), "exitCode": cmd.ProcessState.ExitCode()})
	case rest == "snapshots" && method == http.MethodPost:
		f.snaps = append(f.snaps, in.(map[string]string)["name"])
	case rest == "snapshots":
		var l []map[string]string
		for _, s := range f.snaps {
			l = append(l, map[string]string{"name": s})
		}
		return give(map[string]any{"snapshots": l})
	case strings.HasPrefix(rest, "snapshots/"):
	case rest == "backup":
		return give(map[string]string{"id": "j1", "state": "running"})
	case part[0] == "jobs":
		return give(map[string]string{"id": "j1", "state": "succeeded", "result": "b1"})
	case rest == "":
		return give(map[string]any{"devices": []any{map[string]any{"addresses": []string{"fe80::1", "192.0.2.5/24"}}}})
	}
	return nil
}

func engine(t *testing.T) (*Engine, *fake) {
	t.Helper()
	t.Setenv("TMPDIR", t.TempDir())
	f := &fake{on: map[string]bool{db: false, web: true}}
	e, err := Open(t.TempDir(), f, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	e.ctx, e.Poll, e.Dial = ctx, 2*time.Millisecond, func(context.Context, string) error { return nil }
	t.Cleanup(func() { cancel(); e.wg.Wait() })
	return e, f
}

func save(t *testing.T, e *Engine, w Workflow) Workflow {
	t.Helper()
	if w.When.Kind == "" {
		w.When.Kind = "manual"
	}
	w.Name, w.Enabled = orStr(w.Name, "test"), true
	w, err := e.Save(w)
	if err != nil {
		t.Fatal(err)
	}
	return w
}

func until(t *testing.T, e *Engine, want State) Run {
	t.Helper()
	for range 2000 {
		if v := e.List()[0]; len(v.Runs) > 0 && v.Runs[0].State == want {
			return v.Runs[0]
		}
		time.Sleep(2 * time.Millisecond)
	}
	t.Fatalf("not %s: %+v", want, e.List()[0].Runs)
	return Run{}
}

func TestStepsInOrder(t *testing.T) {
	e, f := engine(t)
	w := save(t, e, Workflow{Steps: []Step{
		{Kind: Power, Machines: []string{db, web}, Action: "start"},
		{Kind: Until, Machines: []string{db}, Check: "agent"},
		{Kind: Until, Machines: []string{db}, Check: "port", Port: 5432},
		{Kind: Snapshot, Machines: []string{db}, Keep: 1},
		{Kind: Command, Machines: []string{db}, Script: "echo \"on $VIRTOMIR_MACHINE\"; sleep 0.05; echo it\\'s done >&2"},
		{Kind: Backup, Machines: []string{db}},
		{Kind: Power, Machines: []string{db}, Action: "shutdown"},
		{Kind: Tell, Text: "{workflow} is through"},
	}})
	f.snaps = []string{"mine", "wf-" + w.ID + "-20200101-000000"}
	if _, err := e.Start(w.ID, "onur", "", ""); err != nil {
		t.Fatal(err)
	}
	r := until(t, e, Done)
	if out := r.Steps[4].Output; out != "db: on db\nit's done" {
		t.Errorf("script: %q", out)
	}
	if r.Steps[0].Output != "web: runs already" || r.Steps[2].Output != "db: 192.0.2.5:5432" || r.Steps[5].Output != "db: b1" {
		t.Errorf("%+v", r.Steps)
	}
	want := "POST db actions/start,POST db snapshots,DELETE db snapshots/wf-" + w.ID + "-20200101-000000,POST db backup,POST db actions/shutdown"
	if got := strings.Join(f.calls, ","); got != want {
		t.Errorf("%s", got)
	}
	if len(f.notices) != 1 || f.notices[0] != "test | test is through" {
		t.Errorf("%q", f.notices)
	}
	if left, _ := os.ReadDir(os.Getenv("TMPDIR")); len(left) > 0 {
		t.Errorf("left in the machine: %v", left)
	}
}

func TestFailure(t *testing.T) {
	e, f := engine(t)
	w := save(t, e, Workflow{
		Steps:     []Step{{Kind: Command, Machines: []string{web}, Script: "exit 3", GoOn: true}, {Kind: Command, Machines: []string{web}, Script: "echo no; exit 4"}, {Kind: Power, Machines: []string{web}, Action: "shutdown"}},
		OnFailure: []Step{{Kind: Tell, Text: "broken: {error}"}},
	})
	if _, err := e.Start(w.ID, "onur", "", ""); err != nil {
		t.Fatal(err)
	}
	r := until(t, e, Failed)
	var states []string
	for _, s := range r.Steps {
		states = append(states, string(s.State))
	}
	if strings.Join(states, " ") != "failed failed skipped done" || len(f.calls) > 0 || len(f.notices) != 1 || !strings.Contains(f.notices[0], "broken: web: the script ended with 4") {
		t.Fatalf("%v %q %q", states, f.calls, f.notices)
	}
}

func TestAskStopAndLate(t *testing.T) {
	e, f := engine(t)
	w := save(t, e, Workflow{Steps: []Step{{Kind: Ask, Text: "Go?"}, {Kind: Ask, Text: "Really?"}, {Kind: Power, Machines: []string{web}, Action: "shutdown"}}})
	r, err := e.Start(w.ID, "onur", "", "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.Start(w.ID, "onur", "", ""); err == nil {
		t.Fatal("two at once")
	}
	until(t, e, Waiting)
	if err := e.Remove(w.ID); err == nil {
		t.Fatal("removed while it runs")
	}
	if err := e.Answer(r.ID, "bo", true); err != nil {
		t.Fatal(err)
	}
	for range 1000 { // the second question
		if e.List()[0].Runs[0].Steps[1].State == Waiting {
			break
		}
		time.Sleep(time.Millisecond)
	}
	if got := e.List()[0].Runs[0].Steps[0].Output; got != "bo let it go on" {
		t.Fatalf("%q", got)
	}
	if err := e.Stop(r.ID); err != nil {
		t.Fatal(err)
	}
	until(t, e, Stopped)
	if len(f.calls) > 0 || e.Answer(r.ID, "bo", true) == nil {
		t.Fatalf("%q", f.calls)
	}

	w.Steps = []Step{{Kind: Until, Machines: []string{db}, Check: "agent", Seconds: 1}}
	save(t, e, w)
	if _, err := e.Start(w.ID, "onur", "", ""); err != nil {
		t.Fatal(err)
	}
	if r := until(t, e, Failed); !strings.Contains(r.Steps[0].Output, "not done within 1s") {
		t.Fatalf("%q", r.Steps[0].Output)
	}
}

func TestAlertsStartOnce(t *testing.T) {
	e, f := engine(t)
	now := time.Now()
	e.Now = func() time.Time { return now }
	w := save(t, e, Workflow{When: When{Kind: "alert", Alerts: []string{"vm.down"}, Machines: []string{db}}, Steps: []Step{{Kind: Power, Machines: []string{Trigger}, Action: "start"}}})
	e.Alert("vm.crashed", db, "db", "x")
	e.Alert("vm.down", web, "web", "x")
	if len(e.List()[0].Runs) != 0 {
		t.Fatal("started by another alert")
	}
	if _, err := e.Start(w.ID, "onur", "", ""); err == nil {
		t.Fatal("started without the machine it works on")
	}
	e.Alert("vm.down", db, "db", "db is down")
	until(t, e, Done)
	e.Alert("vm.down", db, "db", "db is down") // it did not help: no circle
	if n := len(e.List()[0].Runs); n != 1 || strings.Join(f.calls, "") != "POST db actions/start" {
		t.Fatalf("%d %q", n, f.calls)
	}
	now = now.Add(quiet + time.Second)
	e.Alert("vm.down", db, "db", "db is down")
	if n := len(e.List()[0].Runs); n != 2 {
		t.Fatal(n)
	}
}

func TestTimeAndCall(t *testing.T) {
	e, _ := engine(t)
	now := time.Date(2027, 1, 1, 12, 0, 0, 0, time.Local)
	e.Now = func() time.Time { return now }
	w := save(t, e, Workflow{When: When{Kind: "time", Every: "daily", At: "13:00"}, Steps: []Step{{Kind: Tell, Text: "x"}}})
	e.tick()
	if len(e.List()[0].Runs) != 0 {
		t.Fatal("too early")
	}
	now = now.Add(61 * time.Minute)
	e.tick()
	e.tick()
	until(t, e, Done)
	if n := len(e.List()[0].Runs); n != 1 {
		t.Fatal(n)
	}

	w.When = When{Kind: "call"}
	save(t, e, w)
	if _, ok, _ := e.Called(w.ID, ""); ok {
		t.Fatal("no secret was made yet")
	}
	secret, err := e.NewSecret(w.ID)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok, _ := e.Called(w.ID, "x"+secret); ok {
		t.Fatal("a wrong secret")
	}
	if _, ok, err := e.Called(w.ID, secret); !ok || err != nil {
		t.Fatal(ok, err)
	}
	until(t, e, Done)
}

func TestRestartRepeatsNothing(t *testing.T) {
	e, _ := engine(t)
	w := save(t, e, Workflow{Steps: []Step{{Kind: Ask, Text: "Go?"}}})
	if _, err := e.Start(w.ID, "onur", "", ""); err != nil {
		t.Fatal(err)
	}
	until(t, e, Waiting)
	again, err := Open(strings.TrimSuffix(e.path, "/workflows.json"), &fake{}, e.Log)
	if err != nil {
		t.Fatal(err)
	}
	if r := again.List()[0].Runs[0]; r.State != Stopped || r.Finished == nil || r.Steps[0].State != Stopped {
		t.Fatalf("%+v", r)
	}
}

func TestCallStep(t *testing.T) {
	e, _ := engine(t)
	var mu sync.Mutex
	var got map[string]string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		_ = json.NewDecoder(r.Body).Decode(&got)
		if r.URL.Path == "/bad" {
			w.WriteHeader(http.StatusTeapot)
		}
	}))
	defer srv.Close()
	w := save(t, e, Workflow{Steps: []Step{{Kind: Call, URL: srv.URL + "/ok", Text: "from {workflow}"}, {Kind: Call, URL: srv.URL + "/bad"}}})
	if _, err := e.Start(w.ID, "onur", "", ""); err != nil {
		t.Fatal(err)
	}
	r := until(t, e, Failed)
	mu.Lock()
	defer mu.Unlock()
	if r.Steps[0].State != Done || !strings.Contains(r.Steps[1].Output, "418") || got["workflow"] != "test" {
		t.Fatalf("%+v %v", r.Steps, got)
	}
}

func TestCheck(t *testing.T) {
	ok := []Step{{Kind: Tell, Text: "x"}}
	for name, w := range map[string]Workflow{
		"name":    {When: When{Kind: "manual"}, Steps: ok},
		"when":    {Name: "a", Steps: ok},
		"time":    {Name: "a", When: When{Kind: "time", Every: "daily", At: "25:00"}, Steps: ok},
		"alerts":  {Name: "a", When: When{Kind: "alert"}, Steps: ok},
		"steps":   {Name: "a", When: When{Kind: "manual"}},
		"kind":    {Name: "a", When: When{Kind: "manual"}, Steps: []Step{{Kind: "rm"}}},
		"machine": {Name: "a", When: When{Kind: "manual"}, Steps: []Step{{Kind: Backup, Machines: []string{"../x"}}}},
		"trigger": {Name: "a", When: When{Kind: "manual"}, Steps: []Step{{Kind: Backup, Machines: []string{Trigger}}}},
		"action":  {Name: "a", When: When{Kind: "manual"}, Steps: []Step{{Kind: Power, Machines: []string{db}, Action: "delete"}}},
		"url":     {Name: "a", When: When{Kind: "manual"}, Steps: []Step{{Kind: Call, URL: "file:///etc/passwd"}}},
		"onfail":  {Name: "a", When: When{Kind: "manual"}, Steps: ok, OnFailure: []Step{{Kind: Command, Machines: []string{db}}}},
	} {
		var bad *Invalid
		if err := w.check(); !errors.As(err, &bad) {
			t.Errorf("%s: %v", name, err)
		}
	}
	if q := quote("a'b; $(id)"); !regexp.MustCompile(`^'a'\\''b; \$\(id\)'$`).MatchString(q) {
		t.Error(q)
	}
}
