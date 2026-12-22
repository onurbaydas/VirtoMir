package virt

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
)

// MaxGuestFile bounds one file copied through the guest agent: it is a slow, base64 channel
// meant for configuration files and logs.
const MaxGuestFile = 256 << 20

// How much of a file one agent message carries. The agent takes small messages in far better
// than large ones: 256 KiB in one write left the agent of an Ubuntu 24.04 guest silent until
// libvirt gave up on it, 64 KiB took a fraction of a second even without KVM.
const (
	guestWriteChunk = 64 << 10
	guestReadChunk  = 256 << 10
)

// agentCall sends one guest agent command and returns its answer.
type agentCall func(cmd string) (string, error)

func (c *Client) guestAgentCall(uuid string) (agentCall, string, error) {
	l, d, err := c.lookup(uuid)
	if err != nil {
		return nil, "", err
	}
	x, err := c.parseDomain(l, d, false)
	if err != nil {
		return nil, "", err
	}
	if !agentConnected(x) {
		return nil, "", refusedf("%s has no connected guest agent: start the machine and install qemu-guest-agent in it.", d.Name)
	}
	return func(cmd string) (string, error) {
		a, err := l.QEMUDomainAgentCommand(d, cmd, 30, 0)
		if err != nil {
			return "", agentError(d.Name, classify(err))
		}
		if len(a) == 0 {
			return "", fmt.Errorf("%s: the guest agent gave no answer", d.Name)
		}
		return a[0], nil
	}, d.Name, nil
}

// agentError explains an agent that was told not to do this (block-rpcs in qemu-ga.conf; the
// default for programs and files on RHEL and its relatives).
func agentError(name string, err error) error {
	if s := err.Error(); strings.Contains(s, "has been disabled") || strings.Contains(s, "CommandNotFound") {
		return refusedf("The guest agent of %s does not allow this: its own settings turn it off (block-rpcs or allow-rpcs in /etc/qemu-ga/qemu-ga.conf, or /etc/sysconfig/qemu-ga on Red Hat systems).", name)
	} else if _, reason, ok := strings.Cut(s, "unable to execute QEMU agent command '"); ok {
		if _, reason, ok = strings.Cut(reason, "': "); ok { // the guest's own words, without libvirt's around them
			return refusedf("%s answered: %s", name, reason)
		}
	}
	return err
}

func (call agentCall) do(execute string, args map[string]any, out any) error {
	raw, err := json.Marshal(map[string]any{"execute": execute, "arguments": args})
	if err != nil {
		return err
	}
	answer, err := call(string(raw))
	if err != nil {
		return err
	}
	if err := json.Unmarshal([]byte(answer), &struct {
		Return any `json:"return"`
	}{out}); err != nil {
		return fmt.Errorf("%s: %w", execute, err)
	}
	return nil
}

func checkGuestPath(p string) error {
	windows := len(p) > 3 && p[1] == ':' && (p[2] == '\\' || p[2] == '/')
	if !windows && !strings.HasPrefix(p, "/") || strings.ContainsAny(p, "\x00\r\n") || strings.HasSuffix(p, "/") || strings.HasSuffix(p, `\`) {
		return invalidf("Give the file's full path inside the machine, for example /etc/hosts or C:\\Windows\\win.ini.")
	}
	return nil
}

// readFile copies path to w.
func (call agentCall) readFile(ctx context.Context, path string, w io.Writer) error {
	var h int64
	if err := call.do("guest-file-open", map[string]any{"path": path, "mode": "rb"}, &h); err != nil {
		return err
	}
	defer func() { _ = call.do("guest-file-close", map[string]any{"handle": h}, nil) }()
	for total := 0; ; {
		if err := ctx.Err(); err != nil {
			return err
		}
		var part struct {
			Count int    `json:"count"`
			Data  string `json:"buf-b64"`
			EOF   bool   `json:"eof"`
		}
		if err := call.do("guest-file-read", map[string]any{"handle": h, "count": guestReadChunk}, &part); err != nil {
			return err
		}
		data, err := base64.StdEncoding.DecodeString(part.Data)
		if err != nil {
			return fmt.Errorf("guest-file-read: %w", err)
		}
		if total += len(data); total > MaxGuestFile {
			return refusedf("%s is larger than %d MiB: copy it over the network instead.", path, MaxGuestFile>>20)
		}
		if _, err := w.Write(data); err != nil {
			return err
		}
		if part.EOF || part.Count == 0 {
			return nil
		}
	}
}

// writeFile copies r to path. A file that is already there is kept unless overwrite is set.
func (call agentCall) writeFile(ctx context.Context, path string, r io.Reader, overwrite bool) (err error) {
	if !overwrite {
		var h int64
		if e := call.do("guest-file-open", map[string]any{"path": path, "mode": "rb"}, &h); e == nil {
			_ = call.do("guest-file-close", map[string]any{"handle": h}, nil)
			return fmt.Errorf("%w: %s is already in the machine", ErrGuestFileExists, path)
		}
	}
	var h int64
	if err := call.do("guest-file-open", map[string]any{"path": path, "mode": "wb"}, &h); err != nil {
		return err
	}
	defer func() {
		// Closing writes out what is buffered: a full disk can show up only here.
		if e := call.do("guest-file-close", map[string]any{"handle": h}, nil); err == nil {
			err = e
		}
		if err != nil {
			err = fmt.Errorf("%s was written only in part: %w", path, err)
		}
	}()
	buf := make([]byte, guestWriteChunk)
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		n, readErr := io.ReadFull(r, buf)
		for data := buf[:n]; len(data) > 0; {
			var wrote struct {
				Count int `json:"count"`
			}
			if err := call.do("guest-file-write", map[string]any{"handle": h, "buf-b64": base64.StdEncoding.EncodeToString(data)}, &wrote); err != nil {
				return err
			}
			if wrote.Count <= 0 || wrote.Count > len(data) {
				return errors.New("the guest agent wrote nothing")
			}
			data = data[wrote.Count:]
		}
		if errors.Is(readErr, io.EOF) || errors.Is(readErr, io.ErrUnexpectedEOF) {
			return nil
		}
		if readErr != nil {
			return readErr
		}
	}
}

// ErrGuestFileExists: the upload would replace a file and was not told to.
var ErrGuestFileExists = errors.New("the file exists")

// GuestReadFile copies a file out of a running machine.
func (c *Client) GuestReadFile(ctx context.Context, uuid, path string, w io.Writer) error {
	if err := checkGuestPath(path); err != nil {
		return err
	}
	call, _, err := c.guestAgentCall(uuid)
	if err != nil {
		return err
	}
	return call.readFile(ctx, path, w)
}

// GuestWriteFile copies a file into a running machine.
func (c *Client) GuestWriteFile(ctx context.Context, uuid, path string, r io.Reader, overwrite bool) error {
	if err := checkGuestPath(path); err != nil {
		return err
	}
	call, _, err := c.guestAgentCall(uuid)
	if err != nil {
		return err
	}
	return call.writeFile(ctx, path, r, overwrite)
}
