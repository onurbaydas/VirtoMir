package admin

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// sandboxed: VirtoMir's own unit (NoNewPrivileges, a private /tmp and a read-only /home) would
// lie about the host, so programs run in a unit of their own.
func sandboxed() bool { return os.Getenv("INVOCATION_ID") != "" && os.Geteuid() == 0 }

// unitArgv is argv as systemd-run takes it: a dollar sign is doubled, or systemd would put in
// variables of its own.
func unitArgv(argv []string, opts ...string) []string {
	out := append([]string{"systemd-run", "--quiet", "--collect", "--setenv=HOME=/root"}, opts...)
	out = append(out, "--")
	for _, a := range argv {
		out = append(out, strings.ReplaceAll(a, "$", "$$"))
	}
	return out
}

// streamUnit runs c in a unit of its own. The unit opens named pipes itself: with SELinux,
// D-Bus refuses to hand over the pipes of a service, which systemd-run --pipe would need.
func streamUnit(ctx context.Context, c Cmd, out, errout io.Writer) (int, error) {
	dir, err := os.MkdirTemp("/run", "virtomir-cmd-")
	if err != nil {
		return 0, err
	}
	defer os.RemoveAll(dir)
	in := filepath.Join(dir, "in")
	if err := os.WriteFile(in, c.In, 0o600); err != nil {
		return 0, err
	}
	copied := make(chan error, 2)
	var ends, readers [2]*os.File
	for i, w := range []io.Writer{out, errout} {
		p := filepath.Join(dir, []string{"out", "err"}[i])
		if err := syscall.Mkfifo(p, 0o600); err != nil {
			return 0, err
		}
		// Reading first without waiting, then an end to write that keeps the pipe open.
		if readers[i], err = os.OpenFile(p, os.O_RDONLY|syscall.O_NONBLOCK, 0); err != nil {
			return 0, err
		}
		defer readers[i].Close()
		if ends[i], err = os.OpenFile(p, os.O_WRONLY|syscall.O_NONBLOCK, 0); err != nil {
			return 0, err
		}
		defer ends[i].Close()
		go func(r *os.File) {
			_, err := io.Copy(w, r)
			copied <- err
		}(readers[i])
	}
	id := make([]byte, 8)
	_, _ = rand.Read(id)
	unit := "virtomir-cmd-" + hex.EncodeToString(id) + ".service"
	// The program writes into pipes of the shell's, and cat into ours: programs with an SELinux
	// domain of their own (ip, mount, nft) may not write into a pipe that lies in /run.
	script := `i=$1; o=$2; e=$3; end=$4; shift 4; exec <"$i" 3>"$o" 4>"$e"
{ { "$@" 3>&- 4>&-; echo $? >"$end"; } 2>&1 1>&5 5>&- | cat >&4 3>&- 5>&-; } 5>&1 | cat >&3 4>&-`
	end := filepath.Join(dir, "end")
	argv := unitArgv(append([]string{"/bin/sh", "-c", script, "sh", in, filepath.Join(dir, "out"), filepath.Join(dir, "err"), end}, c.Argv...), "--unit="+unit, "--property=KillMode=process",
		// Without a dollar sign: a reload of systemd half way reads the unit again, and doubles it differently.
		"--property=ExecStopPost=/bin/sh -c '[ -s "+end+" ] || printenv EXIT_STATUS >"+end+"'")
	said, err := exec.CommandContext(ctx, argv[0], argv[1:]...).CombinedOutput()
	code := 0
	if err != nil {
		if ctx.Err() == nil {
			err = errors.New("systemd did not run the command: " + strings.TrimSpace(string(said)+" "+err.Error()))
		}
	} else {
		code, err = unitEnd(ctx, unit, end)
	}
	if ctx.Err() != nil {
		stop, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
		defer cancel()
		_ = exec.CommandContext(stop, "systemctl", "kill", unit).Run()
		_ = exec.CommandContext(stop, "systemctl", "stop", unit).Run()
	}
	for i := range ends {
		ends[i].Close()
		// What a program left running in the background still writes is not waited for.
		_ = readers[i].SetReadDeadline(time.Now().Add(2 * time.Second))
	}
	var lost error
	for range ends {
		if e := <-copied; e != nil && !errors.Is(e, os.ErrDeadlineExceeded) {
			lost = e
		}
	}
	if err == nil {
		err = lost
	}
	return code, err
}

// unitEnd waits until a unit wrote its exit status to a file. Not systemd-run --wait: it misses
// the end, and waits for ever, when systemd is reloaded meanwhile, as packages do.
func unitEnd(ctx context.Context, unit, file string) (int, error) {
	gone, pause := 0, 5*time.Millisecond
	for {
		if b, _ := os.ReadFile(file); len(b) > 0 {
			if code, err := strconv.Atoi(strings.TrimSpace(string(b))); err == nil {
				return code, nil
			}
			return 0, errors.New("the command was stopped: " + strings.TrimSpace(string(b)))
		}
		select {
		case <-ctx.Done():
			return 0, ctx.Err()
		case <-time.After(pause):
		}
		if pause = min(pause*2, 250*time.Millisecond); pause < 250*time.Millisecond {
			continue
		}
		b, _ := exec.CommandContext(ctx, "systemctl", "show", "--value", "-p", "ActiveState", "--", unit).Output()
		if a := strings.TrimSpace(string(b)); a != "inactive" && a != "failed" {
			gone = 0
		} else if gone++; gone == 5 {
			return 0, errors.New("the command ended without a result")
		}
	}
}
