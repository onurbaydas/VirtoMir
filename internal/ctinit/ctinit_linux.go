package ctinit

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"
)

// stopTime is how long the program may take to end before it is killed.
const stopTime = 30 * time.Second

// Main runs as the container's init and never returns normally.
func Main() {
	code, err := run()
	if err != nil {
		fmt.Fprintln(os.Stderr, "virtomir: "+err.Error())
		if code == 0 {
			code = 1
		}
	}
	os.Exit(code)
}

type tee struct {
	mu   sync.Mutex
	file *os.File
	size int64
}

// Write keeps the output on the console and in the log, which starts a new file when full.
func (t *tee) Write(b []byte) (int, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	_, _ = os.Stdout.Write(b)
	if t.size+int64(len(b)) > LogKeep || t.file == nil {
		if t.file != nil {
			t.file.Close()
			_ = os.Rename(Log, Log+".1")
		}
		f, err := os.OpenFile(Log, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
		if err != nil {
			return len(b), nil
		}
		t.file, t.size = f, 0
		if st, err := f.Stat(); err == nil {
			t.size = st.Size()
		}
	}
	n, _ := t.file.Write(b)
	t.size += int64(n)
	return len(b), nil
}

func (t *tee) say(f string, args ...any) {
	fmt.Fprintf(t, "[virtomir] "+f+"\n", args...)
}

func run() (int, error) {
	raw, err := os.ReadFile(Spec)
	if err != nil {
		return 1, err
	}
	var r Run
	if err := json.Unmarshal(raw, &r); err != nil {
		return 1, fmt.Errorf("%s: %w", Spec, err)
	}
	if len(r.Args) == 0 {
		return 1, errors.New("the image names no program to run")
	}
	sigs := make(chan os.Signal, 16)
	signal.Notify(sigs, syscall.SIGTERM, syscall.SIGINT, syscall.SIGHUP, syscall.SIGUSR1, syscall.SIGUSR2, syscall.SIGPWR, syscall.SIGCHLD)
	out := &tee{}
	wait := time.Second
	for {
		started := time.Now()
		code, stopping, reboot, err := once(r, out, sigs)
		switch {
		case err != nil:
			out.say("%s does not start: %v", r.Args[0], err)
		case !stopping:
			out.say("%s ended with code %d", r.Args[0], code)
		}
		if reboot {
			return code, syscall.Reboot(syscall.LINUX_REBOOT_CMD_RESTART)
		}
		if stopping || r.Restart != RestartAlways && (r.Restart != RestartOnFailure || code == 0 && err == nil) {
			return code, nil
		}
		if time.Since(started) > time.Minute {
			wait = time.Second
		}
		if stop, reboot := pause(wait, sigs); reboot {
			return code, syscall.Reboot(syscall.LINUX_REBOOT_CMD_RESTART)
		} else if stop {
			return code, nil
		}
		wait = min(wait*2, time.Minute)
	}
}

// pause waits before the next start, unless the container is told to stop meanwhile.
func pause(d time.Duration, sigs <-chan os.Signal) (stop, reboot bool) {
	t := time.After(d)
	for {
		select {
		case <-t:
			return false, false
		case s := <-sigs:
			switch s {
			case syscall.SIGCHLD:
				reap(0)
			case syscall.SIGHUP:
				return true, true
			case syscall.SIGTERM, syscall.SIGINT, syscall.SIGPWR:
				return true, false
			}
		}
	}
}

// reap collects ended processes; done is true when child was among them.
func reap(child int) (status syscall.WaitStatus, done bool) {
	for {
		var ws syscall.WaitStatus
		pid, err := syscall.Wait4(-1, &ws, syscall.WNOHANG, nil)
		if errors.Is(err, syscall.EINTR) {
			continue
		}
		if err != nil || pid <= 0 {
			return status, done
		}
		if pid == child {
			status, done = ws, true
		}
	}
}

// once runs the program until it ends. SIGHUP (libvirt's reboot) and SIGTERM (its shutdown)
// end it; everything else goes to the program.
func once(r Run, out io.Writer, sigs <-chan os.Signal) (code int, stopping, reboot bool, err error) {
	path, err := look(r.Args[0], r.Env, r.Dir)
	if err != nil {
		return 127, false, false, err
	}
	pr, pw, err := os.Pipe()
	if err != nil {
		return 1, false, false, err
	}
	copied := make(chan struct{})
	go func() {
		_, _ = io.Copy(out, pr)
		close(copied)
	}()
	null, err := os.Open(os.DevNull)
	if err != nil {
		return 1, false, false, err
	}
	defer null.Close()
	groups := make([]uint32, len(r.Groups))
	for i, g := range r.Groups {
		groups[i] = uint32(g)
	}
	dir := r.Dir
	if dir == "" {
		dir = "/"
	}
	p, err := os.StartProcess(path, r.Args, &os.ProcAttr{Dir: dir, Env: r.Env, Files: []*os.File{null, pw, pw}, Sys: &syscall.SysProcAttr{
		Setsid: true, Credential: &syscall.Credential{Uid: uint32(r.UID), Gid: uint32(r.GID), Groups: groups}}})
	pw.Close()
	if err != nil {
		pr.Close()
		return 126, false, false, err
	}
	stop := syscall.Signal(r.Stop)
	if stop == 0 {
		stop = syscall.SIGTERM
	}
	var kill <-chan time.Time
	for {
		// Its end may have been announced before this loop began.
		if ws, done := reap(p.Pid); done {
			select {
			case <-copied:
			case <-time.After(time.Second): // something it left running still holds its output
			}
			if ws.Signaled() {
				return 128 + int(ws.Signal()), stopping, reboot, nil
			}
			return ws.ExitStatus(), stopping, reboot, nil
		}
		select {
		case <-kill:
			_ = syscall.Kill(-1, syscall.SIGKILL)
		case s := <-sigs:
			switch s {
			case syscall.SIGCHLD:
			case syscall.SIGTERM, syscall.SIGINT, syscall.SIGPWR, syscall.SIGHUP:
				stopping, reboot = true, s == syscall.SIGHUP
				_ = syscall.Kill(p.Pid, stop)
				if kill == nil {
					kill = time.After(stopTime)
				}
			default:
				_ = syscall.Kill(p.Pid, s.(syscall.Signal))
			}
		}
	}
}

// look finds a program in the image's own PATH.
func look(name string, env []string, dir string) (string, error) {
	if strings.Contains(name, "/") {
		if !filepath.IsAbs(name) {
			name = filepath.Join("/", dir, name)
		}
		return name, nil
	}
	path := "/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin"
	for _, e := range env {
		if v, ok := strings.CutPrefix(e, "PATH="); ok {
			path = v
		}
	}
	for d := range strings.SplitSeq(path, ":") {
		p := filepath.Join("/", d, name)
		if st, err := os.Stat(p); err == nil && !st.IsDir() && st.Mode()&0o111 != 0 {
			return p, nil
		}
	}
	return "", fmt.Errorf("%w in %s", exec.ErrNotFound, path)
}
