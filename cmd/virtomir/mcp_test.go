package main

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"
)

type mcpReply struct {
	ID     any            `json:"id"`
	Result map[string]any `json:"result"`
	Error  *rpcError      `json:"error"`
}

func (r mcpReply) text() string {
	c, _ := r.Result["content"].([]any)
	if len(c) == 0 {
		return ""
	}
	s, _ := c[0].(map[string]any)["text"].(string)
	return s
}

// talk sends the messages to a new server and returns the answers by their ID.
func talk(t *testing.T, f *fake, args []string, messages ...string) map[any]mcpReply {
	t.Helper()
	t.Setenv("VIRTOMIR_URL", f.URL)
	t.Setenv("VIRTOMIR_TOKEN", "secret")
	t.Setenv("VIRTOMIR_FINGERPRINT", f.fingerprint())
	out, errs, code := runCLI(t, strings.Join(messages, "\n")+"\n", append([]string{"mcp"}, args...)...)
	if code != 0 {
		t.Fatalf("exit %d: %s", code, errs)
	}
	all := map[any]mcpReply{}
	for l := range strings.Lines(out) {
		var r mcpReply
		if err := json.Unmarshal([]byte(l), &r); err != nil {
			t.Fatalf("not a message: %s", l)
		}
		all[r.ID] = r
	}
	return all
}

func tool(id, name, args string) string {
	return `{"jsonrpc":"2.0","id":"` + id + `","method":"tools/call","params":{"name":"` + name + `","arguments":` + args + `}}`
}

func names(r mcpReply) (out []string) {
	for _, x := range r.Result["tools"].([]any) {
		out = append(out, x.(map[string]any)["name"].(string))
	}
	return out
}

func TestMCPProtocol(t *testing.T) {
	f := newFake(t)
	meta := `"_meta":{"io.modelcontextprotocol/protocolVersion":"2026-07-28","io.modelcontextprotocol/clientCapabilities":{}}`
	got := talk(t, f, nil,
		`{"jsonrpc":"2.0","id":1,"method":"server/discover","params":{`+meta+`}}`,
		`{"jsonrpc":"2.0","id":2,"method":"tools/list","params":{`+meta+`}}`,
		`{"jsonrpc":"2.0","id":3,"method":"tools/list","params":{"_meta":{"io.modelcontextprotocol/protocolVersion":"1900-01-01"}}}`,
		`{"jsonrpc":"2.0","id":4,"method":"initialize","params":{"protocolVersion":"2025-06-18","capabilities":{}}}`,
		`{"jsonrpc":"2.0","method":"notifications/initialized"}`,
		`{"jsonrpc":"2.0","id":5,"method":"tools/list"}`,
		`{"jsonrpc":"2.0","id":6,"method":"ping"}`,
		`{"jsonrpc":"2.0","id":7,"method":"resources/list"}`,
		`nonsense`,
	)
	if r := got[1.0].Result; r["resultType"] != "complete" || r["supportedVersions"].([]any)[0] != "2026-07-28" || r["ttlMs"] == nil || r["instructions"] == "" {
		t.Errorf("discover: %v", r)
	}
	if r := got[2.0].Result; r["resultType"] != "complete" || r["cacheScope"] != "private" || r["_meta"].(map[string]any)["io.modelcontextprotocol/serverInfo"] == nil {
		t.Errorf("list: %v", r)
	}
	if e := got[3.0].Error; e == nil || e.Code != -32022 {
		t.Errorf("version: %v", e)
	}
	if r := got[4.0].Result; r["protocolVersion"] != "2025-06-18" || r["serverInfo"] == nil {
		t.Errorf("initialize: %v", r)
	}
	if r := got[5.0].Result; r["resultType"] != nil {
		t.Errorf("an older client got the new fields: %v", r)
	}
	if got[6.0].Result == nil || got[7.0].Error == nil || got[7.0].Error.Code != -32601 || got[nil].Error == nil || got[nil].Error.Code != -32700 {
		t.Errorf("%v", got)
	}
}

func TestMCPLevels(t *testing.T) {
	f := newFake(t)
	list := `{"jsonrpc":"2.0","id":1,"method":"tools/list"}`
	read := names(talk(t, f, nil, list)[1.0])
	change := names(talk(t, f, []string{"--allow-changes"}, list)[1.0])
	all := names(talk(t, f, []string{"--allow-destructive"}, list)[1.0])
	has := slices.Contains[[]string]
	if !has(read, "list_machines") || has(read, "machine_power") || !has(change, "machine_power") || has(change, "delete_machine") || has(change, "run_command") || !has(all, "delete_machine") {
		t.Fatalf("read %v\nchange %v\nall %v", read, change, all)
	}
	got := talk(t, f, nil, tool("a", "delete_machine", `{"machine":"web"}`), tool("b", "machine_power", `{"machine":"web","action":"start"}`))
	if got["a"].Error == nil || got["b"].Error == nil || len(f.calls) != 0 {
		t.Fatalf("a read-only server did something: %v %v", got, f.calls)
	}
	seen := map[string]bool{}
	for _, x := range mcpTools() {
		d := x.describe()
		hints := d["annotations"].(map[string]any)
		if seen[x.name] || x.about == "" || (hints["readOnlyHint"] == true) != (x.level == mcpRead) || x.level == mcpDestroy && hints["destructiveHint"] != true {
			t.Errorf("%s is described wrongly: %v", x.name, d)
		}
		seen[x.name] = true
	}
	t.Setenv("VIRTOMIR_MCP_ALLOW", "changes")
	if got := names(talk(t, f, nil, list)[1.0]); !slices.Equal(got, change) {
		t.Errorf("VIRTOMIR_MCP_ALLOW: %v", got)
	}
}

func TestMCPTools(t *testing.T) {
	f := newFake(t)
	got := talk(t, f, []string{"--allow-destructive"},
		tool("list", "list_machines", `{}`),
		tool("busy", "machine_power", `{"machine":"web","action":"start"}`),
		tool("twin", "machine_info", `{"machine":"twin"}`),
		tool("none", "machine_info", `{"machine":"nobody"}`),
		tool("dash", "delete_machine", `{"machine":"--disks"}`),
		tool("enum", "machine_power", `{"machine":"web","action":"explode"}`),
		tool("type", "delete_machine", `{"machine":"web","disks":"no"}`),
		tool("extra", "machine_info", `{"machine":"web","x":1}`),
		tool("missing", "machine_info", `{}`),
		tool("failed", "server_services", `{"server":"web","failed":true}`),
		tool("run", "run_command", `{"server":"web","command":"ls -l"}`),
	)
	want := map[string]struct {
		text string
		bad  bool
	}{
		"list": {`"hv-02"`, false}, "busy": {"already running", true}, "twin": {"hv-01/twin, hv-02/twin", true}, "none": {"no machine named nobody", true},
		"dash": {"dash", true}, "enum": {"one of: start", true}, "type": {"boolean", true}, "extra": {"no argument", true}, "missing": {"machine is missing", true},
		"failed": {"certbot.service", false}, "run": {"exit code 3", false},
	}
	for id, w := range want {
		r := got[id]
		if r.Result == nil || !strings.Contains(r.text(), w.text) || r.Result["isError"] != w.bad {
			t.Errorf("%s: %q %v", id, r.text(), r)
		}
	}
	if strings.Contains(got["failed"].text(), "ssh.service") {
		t.Error("services that run were listed as failed")
	}
	for _, c := range f.calls {
		if strings.HasPrefix(c, "DELETE") {
			t.Errorf("something was deleted: %s", c)
		}
	}
	got = talk(t, f, []string{"--allow-destructive"}, tool("d", "delete_machine", `{"machine":"web","disks":true}`))
	if !strings.Contains(got["d"].text(), "also used by b") || !slices.Contains(f.calls, "DELETE /domains/u1?storage=remove") {
		t.Errorf("%q %v", got["d"].text(), f.calls)
	}
	got = talk(t, f, []string{"--allow-changes"}, tool("c", "create_machine", `{"name":"new","image":"debian-13","cpus":4,"sshKey":"ssh-ed25519 AAAA me"}`))
	if !strings.Contains(got["c"].text(), "new-uuid") || f.body["vcpus"] != 4.0 || !strings.Contains(string(must(json.Marshal(f.body))), "ssh-ed25519 AAAA me") {
		t.Errorf("%q %v", got["c"].text(), f.body)
	}
}

func must[T any](v T, err error) T {
	if err != nil {
		panic(err)
	}
	return v
}

// A job that takes longer than a client waits is left alone, with what is needed to ask again.
func TestMCPPatience(t *testing.T) {
	f := newFake(t)
	c := newClient(Remote{URL: f.URL, Token: "secret", Fingerprint: f.fingerprint()})
	c.patience = time.Nanosecond
	s := &mcpServer{client: c}
	i := slices.IndexFunc(mcpTools(), func(x mcpTool) bool { return x.name == "server_update" })
	text, bad := s.call(t.Context(), mcpTools()[i], mcpArgs{"server": "web", "security": true})
	if bad || !strings.Contains(text, "job j1") || !strings.Contains(text, "host hv-01") {
		t.Fatalf("%v %q", bad, text)
	}
}
