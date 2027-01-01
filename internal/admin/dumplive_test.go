package admin

import (
	"bytes"
	"compress/gzip"
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"slices"
	"strings"
	"testing"
	"time"
)

type podHost struct{ name string }

func (podHost) Carrier() []string { return nil }
func (p podHost) Do(ctx context.Context, c Cmd) (Result, error) {
	cmd := exec.CommandContext(ctx, "podman", append([]string{"exec", "-i", "-u", "0", p.name}, c.Argv...)...)
	var out, errb bytes.Buffer
	cmd.Stdin, cmd.Stdout, cmd.Stderr = bytes.NewReader(c.In), &out, &errb
	err := cmd.Run()
	var e *exec.ExitError
	if errors.As(err, &e) {
		err = nil
	}
	return Result{Out: out.Bytes(), Err: errb.Bytes(), Code: cmd.ProcessState.ExitCode()}, err
}

// TestLiveTables takes single tables out of real servers in podman containers:
// VIRTOMIR_LIVE_DB="mysql=<container> postgresql=<container>".
func TestLiveTables(t *testing.T) {
	env := os.Getenv("VIRTOMIR_LIVE_DB")
	if env == "" {
		t.Skip("VIRTOMIR_LIVE_DB is not set")
	}
	for _, f := range strings.Fields(env) {
		engine, name, _ := strings.Cut(f, "=")
		t.Run(engine, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
			defer cancel()
			h := podHost{name}
			if got, err := ServersIn(ctx, h); err != nil || !slices.Equal(got, []string{engine}) {
				t.Fatalf("servers %v %v", got, err)
			}
			if err := ChangeDatabase(ctx, h, engine, DatabaseChange{Action: "create", Database: "shop"}); err != nil {
				t.Fatal(err)
			}
			defer ChangeDatabase(context.WithoutCancel(ctx), h, engine, DatabaseChange{Action: "drop", Database: "shop"}) //nolint:errcheck // a test container
			q := map[string][3]string{"mysql": {"`", "`", ""}, "postgresql": {`"`, `"`, "public."}}[engine]
			for _, s := range []string{"CREATE TABLE orders (id int)", "INSERT INTO orders VALUES (4711)", "CREATE TABLE " + q[0] + "Odd Name" + q[1] + " (x int)", "INSERT INTO " + q[0] + "Odd Name" + q[1] + " VALUES (815)"} {
				if _, err := Query(ctx, h, engine, "shop", s+";"); err != nil {
					t.Fatal(s, err)
				}
			}
			if got, err := TablesOf(ctx, h, engine, "shop"); err != nil || len(got) != 2 || !slices.Contains(got, q[2]+"Odd Name") || !slices.Contains(got, q[2]+"orders") {
				t.Fatalf("tables %q %v", got, err)
			}
			for table, want := range map[string][2]bool{"": {true, true}, q[2] + "orders": {true, false}, q[2] + "Odd Name": {false, true}} {
				var buf bytes.Buffer
				if err := DumpTable(ctx, h, engine, "shop", table, &buf); err != nil {
					t.Fatal(table, err)
				}
				z, err := gzip.NewReader(&buf)
				if err != nil {
					t.Fatal(err)
				}
				sql, _ := io.ReadAll(z)
				if strings.Contains(string(sql), "4711") != want[0] || strings.Contains(string(sql), "815") != want[1] {
					t.Errorf("%q: %s", table, sql)
				}
			}
			if err := DumpTable(ctx, h, engine, "shop", q[2]+"nothing", io.Discard); err == nil {
				t.Error("a table that is not there")
			}
		})
	}
}

func TestTableNames(t *testing.T) {
	for _, bad := range []string{"-x", `a"b`, "a'b", "a`b", "a*", "a\nb", `a\b`, ""} {
		if checkTable("mysql", bad) == nil {
			t.Errorf("%q passed", bad)
		}
	}
	if checkTable("postgresql", "orders") == nil || checkTable("postgresql", "public.Odd Name") != nil || checkTable("mysql", "orders") != nil {
		t.Error("ordinary names")
	}
}
