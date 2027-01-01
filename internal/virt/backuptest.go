package virt

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/digitalocean/go-libvirt"
	"libvirt.org/go/libvirtxml"
)

// testPrefix names the machines a restore test makes; one that a crash left behind is
// removed by the next test.
const testPrefix = "restore-test-"

const testDescription = "Made by a VirtoMir restore test; it is deleted when the test ends."

// How long a restored machine gets to come up, and how long one that cannot tell must run.
var (
	testBootTime = 10 * time.Minute
	testQuiet    = 2 * time.Minute
)

// TestBackup proves that the newest backup of a machine can be restored (#85): it is
// restored under another name, started without any network, asked through its guest agent
// whether its system came up, and deleted again. The machine itself is not touched. The
// answer is a sentence for the user.
func (c *Client) TestBackup(ctx context.Context, dir BackupDir, uuid string, report func(string)) (string, error) {
	list, err := c.ListBackups(dir, uuid)
	if err != nil {
		return "", err
	}
	if len(list) == 0 {
		return "", refusedf("There is no backup of this machine to test.")
	}
	newest := list[0]
	for _, b := range list {
		if b.Created.After(newest.Created) {
			newest = b
		}
	}
	if newest.Kind == containerKind {
		return c.testContainerBackup(ctx, dir, newest, report)
	}
	name := testPrefix + newest.Domain
	if err := c.dropTestMachine(name); err != nil {
		return "", err
	}
	l, err := c.conn()
	if err != nil {
		return "", err
	}
	pools, err := c.ListPools()
	if err != nil {
		return "", err
	}
	pool, room := "", uint64(0)
	for _, p := range pools {
		if p.Active && (p.Type == "dir" || p.Type == "netfs" || p.Type == "fs") && p.AvailableBytes > room {
			pool, room = p.Name, p.AvailableBytes
		}
	}
	if pool == "" {
		return "", refusedf("There is no directory or NFS pool to restore into.")
	}
	id, err := c.RestoreBackup(ctx, dir, newest.ID, name, pool, false, report)
	if err != nil {
		return "", fmt.Errorf("the backup of %s cannot be restored: %w", newest.Created.Local().Format("2 Jan 15:04"), err)
	}
	defer func() {
		if err := c.dropTestMachine(name); err != nil {
			slog.Warn("restore test: the test machine stays", "machine", name, "err", err)
		}
	}()
	_, d, err := c.lookup(id)
	if err != nil {
		return "", err
	}
	x, err := c.parseDomain(l, d, true)
	if err != nil {
		return "", err
	}
	hasAgent := isolateForTest(x, MemAvailableKiB())
	doc, err := x.Marshal()
	if err != nil {
		return "", err
	}
	if d, err = l.DomainDefineXMLFlags(doc, libvirt.DomainDefineValidate); err != nil {
		return "", classify(err)
	}
	if err := c.loadDiskKeys(l, x); err != nil {
		return "", err
	}
	report("Starting the restored machine without a network…")
	if err := l.DomainCreate(d); err != nil {
		return "", fmt.Errorf("the restored machine does not start: %w", classify(err))
	}
	from := newest.Created.Local().Format("2 Jan 15:04")
	started := time.Now()
	for {
		select {
		case <-ctx.Done():
			return "", ctx.Err()
		case <-time.After(3 * time.Second):
		}
		ran := time.Since(started).Round(time.Second)
		state, _, err := l.DomainGetState(d, 0)
		if err != nil {
			return "", classify(err)
		}
		if s := libvirt.DomainState(state); s != libvirt.DomainRunning && s != libvirt.DomainBlocked {
			return "", fmt.Errorf("the restored machine stopped by itself after %s", ran)
		}
		if live, err := c.parseDomain(l, d, false); err == nil && agentConnected(live) {
			return fmt.Sprintf("the backup of %s was restored and its system came up in %s", from, ran), nil
		}
		if !hasAgent && ran >= testQuiet {
			return fmt.Sprintf("the backup of %s was restored and ran for %s; without a guest agent VirtoMir cannot tell whether its system came up", from, ran), nil
		}
		if ran >= testBootTime {
			if c.answers(uuid) {
				return "", fmt.Errorf("the restored machine started, but its guest agent did not answer within %s", testBootTime)
			}
			return fmt.Sprintf("the backup of %s was restored and ran for %s; its guest agent does not answer, and neither does the original's", from, ran), nil
		}
		report(fmt.Sprintf("Waiting for the system to come up (%s)…", ran))
	}
}

func (c *Client) answers(uuid string) bool {
	l, d, err := c.lookup(uuid)
	if err != nil {
		return false
	}
	x, err := c.parseDomain(l, d, false)
	return err == nil && agentConnected(x)
}

// isolateForTest makes a restored machine harmless: no network, no host devices or shared
// folders, no autostart, and at most half of the host's free memory. It answers whether the
// machine has a guest agent channel.
func isolateForTest(x *libvirtxml.Domain, freeKiB uint64) (hasAgent bool) {
	x.Description = testDescription
	if m := freeKiB / 2; m > 0 && x.Memory != nil {
		mem := uint64(x.Memory.Value)
		switch strings.ToLower(x.Memory.Unit) {
		case "b", "bytes":
			mem /= 1024
		case "mib", "m":
			mem *= 1024
		case "gib", "g":
			mem *= 1 << 20
		}
		if mem > m {
			x.Memory = &libvirtxml.DomainMemory{Value: uint(m), Unit: "KiB"}
			x.CurrentMemory = &libvirtxml.DomainCurrentMemory{Value: uint(m), Unit: "KiB"}
			x.MaximumMemory = nil
			if x.CPU != nil {
				x.CPU.Numa = nil
			}
		}
	}
	x.MemoryBacking, x.NUMATune = nil, nil
	if x.CPUTune != nil {
		x.CPUTune = nil
	}
	if x.Devices == nil {
		return false
	}
	x.Devices.Interfaces = nil
	x.Devices.Hostdevs = nil
	x.Devices.Filesystems = nil
	x.Devices.RedirDevs = nil
	x.Devices.Shmems = nil
	for _, ch := range x.Devices.Channels {
		if t := ch.Target; t != nil && t.VirtIO != nil && t.VirtIO.Name == "org.qemu.guest_agent.0" {
			hasAgent = true
		}
	}
	return hasAgent
}

// dropTestMachine deletes a test machine with its disks, and nothing that only has its name.
func (c *Client) dropTestMachine(name string) error {
	l, err := c.conn()
	if err != nil {
		return err
	}
	d, err := l.DomainLookupByName(name)
	if err != nil {
		if libvirt.IsNotFound(err) {
			return nil
		}
		return classify(err)
	}
	x, err := c.parseDomain(l, d, true)
	if err != nil {
		return err
	}
	if x.Description != testDescription {
		return refusedf("There is a machine named %s that VirtoMir did not make; rename or delete it, the test needs the name.", name)
	}
	if err := l.DomainDestroyFlags(d, libvirt.DomainDestroyDefault); err != nil && !libvirt.IsNotFound(err) {
		var le libvirt.Error
		if !errors.As(err, &le) || libvirt.ErrorNumber(le.Code) != libvirt.ErrOperationInvalid {
			return classify(err)
		}
	}
	_, err = c.Delete(formatUUID(d.UUID), true)
	return err
}

// testContainerBackup restores a container's backup, runs it for a while without a network
// and deletes it again.
func (c *Client) testContainerBackup(ctx context.Context, dir BackupDir, b Backup, report func(string)) (string, error) {
	name := testPrefix + b.Domain
	drop := func() error {
		l, err := c.lxc()
		if err != nil {
			return err
		}
		d, err := l.DomainLookupByName(name)
		if err != nil {
			return nil
		}
		x, err := c.parseDomain(l, d, true)
		if err != nil {
			return err
		}
		if x.Description != testDescription {
			return refusedf("%s exists and is not a restore test's container.", name)
		}
		_ = l.DomainDestroy(d)
		_, err = c.Delete(formatUUID(d.UUID), true)
		return err
	}
	if err := drop(); err != nil {
		return "", err
	}
	from := b.Created.Local().Format("2 Jan 15:04")
	id, err := c.RestoreBackup(ctx, dir, b.ID, name, "", false, report)
	if err != nil {
		return "", fmt.Errorf("the backup of %s cannot be restored: %w", from, err)
	}
	defer func() {
		if err := drop(); err != nil {
			slog.Warn("restore test: the test container stays", "container", name, "err", err)
		}
	}()
	l, d, err := c.lookup(id)
	if err != nil {
		return "", err
	}
	x, err := c.parseDomain(l, d, true)
	if err != nil {
		return "", err
	}
	c.dropAddress(x)
	isolated := x.Devices.Filesystems // only its own files: isolateForTest takes every shared folder off
	isolateForTest(x, MemAvailableKiB())
	for _, f := range isolated {
		if f.Target != nil && f.Target.Dir == "/" {
			x.Devices.Filesystems = append(x.Devices.Filesystems, f)
		}
	}
	doc, err := x.Marshal()
	if err != nil {
		return "", err
	}
	if d, err = l.DomainDefineXML(doc); err != nil {
		return "", classify(err)
	}
	report("Starting the restored container without a network…")
	if err := c.startContainer(l, d); err != nil {
		return "", fmt.Errorf("the restored container does not start: %w", classify(err))
	}
	select {
	case <-ctx.Done():
		return "", ctx.Err()
	case <-time.After(15 * time.Second):
	}
	if on, err := l.DomainIsActive(d); err != nil {
		return "", classify(err)
	} else if on != 1 {
		return "", errors.New("the restored container stopped by itself within 15 s")
	}
	return fmt.Sprintf("the backup of %s was restored and ran for 15 s", from), nil
}
