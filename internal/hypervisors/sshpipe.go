package hypervisors

import (
	"context"
	"fmt"
	"io"
	"os/exec"
	"strings"
	"time"

	"github.com/onurbaydas/virtomir/internal/imports"
)

// sshPipe runs command at user@host[:port] with root's key, feeding it in and writing what it
// prints to out. A variable for the tests.
var sshPipe = func(ctx context.Context, address, command string, in io.Reader, out io.Writer) error {
	args := imports.SSHCommand(address, command)
	cmd := exec.CommandContext(ctx, args[0], args[1:]...)
	said := &tail{}
	cmd.Stdin, cmd.Stdout, cmd.Stderr, cmd.WaitDelay = in, out, said, 3*time.Second
	if err := cmd.Run(); err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return refusedf("%s", imports.Explain(said.String(), err))
	}
	return nil
}

// sshText is sshPipe for a short answer.
func sshText(ctx context.Context, address, command, in string) (string, error) {
	var b strings.Builder
	err := sshPipe(ctx, address, command, strings.NewReader(in), &b)
	return b.String(), err
}

// counted says how much was written, where nobody knows how much there will be.
type counted struct {
	w      io.Writer
	n      int64
	what   string
	last   time.Time
	report func(string)
}

func (c *counted) Write(p []byte) (int, error) {
	n, err := c.w.Write(p)
	c.n += int64(n)
	if time.Since(c.last) > time.Second {
		c.last = time.Now()
		c.report(fmt.Sprintf("%s: %.1f GiB", c.what, float64(c.n)/(1<<30)))
	}
	return n, err
}

// sftpGet fetches a folder.
var sftpGet = func(ctx context.Context, address, from, dir string) error {
	args, dest := imports.SSHOptions(address, "-P")
	cmd := exec.CommandContext(ctx, "sftp", append(args, "-b", "-", "--", dest)...)
	said := &tail{}
	cmd.Stdin = strings.NewReader(fmt.Sprintf("get -r \"%s\" \"%s\"\n", from, dir))
	cmd.Stderr, cmd.WaitDelay = said, 3*time.Second
	if err := cmd.Run(); err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return refusedf("%s", imports.Explain(said.String(), err))
	}
	return nil
}
