package virt

// Machines that start straight from a backup. Each disk is a new qcow2 overlay in a storage pool
// with the backup's file below it: the machine runs within seconds, what it writes goes to the
// overlay, and the backup is only read. Compressed and incremental backups need nothing special,
// QEMU reads both through the same chain. The overlay names the backup by path, so the machine
// keeps running whatever happens to VirtoMir.
//
// Moving copies what is still only in the backup into the overlay (a block pull while the
// machine runs, qemu-img rebase while it is off); then the overlay stands alone. QEMU's user gets
// to read the backup's files through their group, never to write them.
//
// internal/instant keeps the list of these machines and decides when what happens.

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/digitalocean/go-libvirt"
	"libvirt.org/go/libvirtxml"
)

// What an instant machine is connected to.
const (
	InstantOff      = "off"      // its network cards are there with the cable pulled
	InstantBackup   = "backup"   // the networks of the backup
	InstantIsolated = "isolated" // networks of its own (InstantSpec.Networks)
)

// InstantSpec asks for a machine that runs from a backup.
type InstantSpec struct {
	Backup  string
	Name    string
	Pool    string // "": the roomiest one that keeps files
	Network string
	// Networks maps the networks in the backup (InstantNetworks) to isolated ones.
	Networks map[string]string
	// Throwaway machines are for a proof or a look: less memory, no host devices, and a
	// description that says they are deleted again.
	Throwaway bool
	// Force starts a backup that failed its check, or on the networks the original is on.
	Force bool
}

// InstantMachine is everything needed to finish or undo such a machine, also after a crash.
type InstantMachine struct {
	UUID    string        `json:"uuid"`
	Name    string        `json:"name"`
	Backup  string        `json:"backup"`
	Dir     string        `json:"dir"` // the backup location it is in
	Pool    string        `json:"pool"`
	Domain  string        `json:"domain"` // the backed-up machine
	Origin  string        `json:"origin"` // and its UUID
	Created time.Time     `json:"created"`
	Disks   []InstantDisk `json:"disks"`
	// Files are the backup's files as they were, to show that nothing changed them.
	Files []InstantFile `json:"files"`
	// NeedBytes is about what moving writes into the pool.
	NeedBytes uint64   `json:"needBytes"`
	Notes     []string `json:"notes"`
	XML       string   `json:"-"`
}

type InstantDisk struct {
	Target  string `json:"target"`
	Overlay string `json:"overlay"`
	Backing string `json:"backing"`
}

type InstantFile struct {
	Path     string `json:"path"`
	Size     int64  `json:"size"`
	Modified int64  `json:"modified"` // ns
}

const instantDescription = "Started from a backup by VirtoMir to look at it or to prove it; it is deleted again."

// InstantNetworks are the networks the machine in a backup was on, as "kind:name".
func (c *Client) InstantNetworks(dir BackupDir, id string) ([]string, error) {
	_, x, _, err := c.backupDefinition(dir, id)
	if err != nil {
		return nil, err
	}
	out := []string{}
	for _, n := range x.Devices.Interfaces {
		out = appendUnique(out, nicSource(n))
	}
	return out, nil
}

func nicSource(n libvirtxml.DomainInterface) string {
	s := n.Source
	switch {
	case s == nil:
	case s.Network != nil:
		return "network:" + s.Network.Network
	case s.Bridge != nil:
		return "bridge:" + s.Bridge.Bridge
	case s.Direct != nil:
		return "direct:" + s.Direct.Dev
	}
	return "other:"
}

// backupDefinition reads a backup's manifest and definition, for a virtual machine of this host.
func (c *Client) backupDefinition(dir BackupDir, id string) (Backup, *libvirtxml.Domain, string, error) {
	loc, p, err := c.locateBackup(dir, id)
	if err != nil {
		return Backup{}, nil, "", err
	}
	b, err := readManifest(filepath.Join(p, manifestName))
	if err != nil {
		return b, nil, "", err
	}
	b.ID, b.Location = id, string(loc)
	switch b.Kind {
	case "":
	case containerKind:
		return b, nil, "", refusedf("%s is a container: its backup is an archive that has to be unpacked. Restore it instead.", b.Domain)
	default:
		return b, nil, "", refusedf("%s is a machine of another platform, whose backups have to be converted first. Restore it instead.", b.Domain)
	}
	raw, err := os.ReadFile(filepath.Join(p, "domain.xml"))
	if err != nil {
		return b, nil, "", err
	}
	x := &libvirtxml.Domain{}
	if err := x.Unmarshal(string(raw)); err != nil {
		return b, nil, "", fmt.Errorf("the definition in the backup: %w", err)
	}
	if x.Devices == nil || len(b.Disks) == 0 {
		return b, nil, "", refusedf("This backup holds no disks.")
	}
	return b, x, p, nil
}

// BackupChain is each disk file of a backup with the files below it, checked to stay inside the
// machine's backup folder. For a full backup it is one file.
func (c *Client) BackupChain(ctx context.Context, dir BackupDir, id string) (Backup, [][]string, error) {
	b, _, p, err := c.backupDefinition(dir, id)
	if err != nil {
		return b, nil, err
	}
	chains, err := backupChains(ctx, p, b)
	if err != nil {
		return b, nil, err
	}
	out := make([][]string, len(chains))
	for i, ch := range chains {
		for _, img := range ch {
			out[i] = append(out[i], filepath.Clean(img.Filename))
		}
	}
	return b, out, nil
}

func backupChains(ctx context.Context, folder string, b Backup) ([][]imageInfo, error) {
	out := make([][]imageInfo, len(b.Disks))
	for i, bd := range b.Disks {
		if bd.File != filepath.Base(bd.File) {
			return nil, refusedf("The backup names a file outside its folder (%s).", bd.File)
		}
		if bd.KeyID != "" {
			return nil, refusedf("Disk %s of this backup is encrypted; it can be restored, not started from the backup itself.", bd.Target)
		}
		file := filepath.Join(folder, bd.File)
		chain, err := checkedImage(ctx, file, "qcow2", b.Incremental)
		if err == nil {
			err = chainInside(filepath.Dir(folder), chain)
		}
		if err != nil {
			return nil, fmt.Errorf("disk %s: %w", bd.Target, err)
		}
		for j := 1; j < len(chain); j++ {
			if chain[j-1].BackingFormat != "qcow2" {
				return nil, refusedf("%s builds on a file that is not qcow2.", bd.File)
			}
		}
		// A hash of all of it would take the minutes this is there to save; the size at least
		// has to be the one recorded.
		if st, err := os.Stat(file); err != nil {
			return nil, err
		} else if bd.SizeBytes > 0 && uint64(st.Size()) != bd.SizeBytes {
			return nil, refusedf("%s is not as large as when the backup was made, so it is damaged.", bd.File)
		}
		out[i] = chain
	}
	return out, nil
}

// PlanInstant checks everything and says what would be made; nothing is written yet.
func (c *Client) PlanInstant(ctx context.Context, dir BackupDir, spec InstantSpec) (InstantMachine, error) {
	var m InstantMachine
	if err := checkName("Machine", spec.Name); err != nil {
		return m, err
	}
	b, x, folder, err := c.backupDefinition(dir, spec.Backup)
	if err != nil {
		return m, err
	}
	if b.CheckError != "" && !spec.Force {
		return m, refusedf("This backup failed its last check (%s). Start it anyway only if you accept that it may be damaged.", b.CheckError)
	}
	l, err := c.conn()
	if err != nil {
		return m, err
	}
	if _, err := l.DomainLookupByName(spec.Name); err == nil {
		return m, refusedf("A machine named %s already exists.", spec.Name)
	}
	if spec.Network == InstantBackup && !spec.Force {
		if u, err := parseUUID(b.DomainUUID); err == nil {
			if d, err := l.DomainLookupByUUID(u); err == nil {
				if sum, err := summary(l, d); err == nil && isOn(sum.State) {
					return m, refusedf("%s is running: a copy of it on the same network has the same addresses and disturbs it. Start it anyway only if you accept that, or start it without a network.", d.Name)
				}
			}
		}
	}
	chains, err := backupChains(ctx, folder, b)
	if err != nil {
		return m, err
	}
	pool := spec.Pool
	if pool == "" {
		if pool, err = c.roomiestFilePool(); err != nil {
			return m, err
		}
	}
	target, err := c.filePoolPath(l, pool)
	if err != nil {
		return m, err
	}
	m = InstantMachine{UUID: newUUID(), Name: spec.Name, Backup: spec.Backup, Dir: b.Location, Pool: pool, Domain: b.Domain,
		Origin: b.DomainUUID, Created: b.Created, NeedBytes: restoreNeed(chains, false), Notes: []string{}}
	for i, bd := range b.Disks {
		disk := InstantDisk{Target: bd.Target, Backing: filepath.Join(folder, bd.File), Overlay: filepath.Join(target, spec.Name+"-"+bd.Target+".qcow2")}
		if !targetRE.MatchString(bd.Target) {
			return m, refusedf("The backup names a disk %q.", bd.Target)
		}
		if _, err := os.Lstat(disk.Overlay); !errors.Is(err, fs.ErrNotExist) {
			return m, refusedf("%s already exists in pool %s.", filepath.Base(disk.Overlay), pool)
		}
		m.Disks = append(m.Disks, disk)
		for _, img := range chains[i] {
			f, err := instantFile(filepath.Clean(img.Filename))
			if err != nil {
				return m, err
			}
			if !slices.Contains(m.Files, f) {
				m.Files = append(m.Files, f)
			}
		}
	}
	if free, _, ok := diskSpace(target); ok && !spec.Throwaway && free < m.NeedBytes {
		m.Notes = append(m.Notes, fmt.Sprintf("Pool %s has %s free; moving the machine out of the backup needs about %s.", pool, humanBytes(free), humanBytes(m.NeedBytes)))
	}
	_, _, dac := qemuUser(l)
	here := func(kind, name string) bool {
		switch kind {
		case "network":
			n, err := l.NetworkLookupByName(name)
			if err != nil {
				return false
			}
			on, err := l.NetworkIsActive(n)
			return err == nil && on == 1
		default:
			_, err := os.Stat("/sys/class/net/" + filepath.Base(name))
			return err == nil
		}
	}
	m.Notes = append(m.Notes, instantDefinition(x, m, spec, chainPaths(chains), dac, MemAvailableKiB(), here)...)
	if m.XML, err = x.Marshal(); err != nil {
		return m, err
	}
	return m, nil
}

func chainPaths(chains [][]imageInfo) [][]string {
	out := make([][]string, len(chains))
	for i, ch := range chains {
		for _, img := range ch {
			out[i] = append(out[i], filepath.Clean(img.Filename))
		}
	}
	return out
}

// instantDefinition turns the backed-up definition into the instant machine's and says what it
// left out. chains are the backup's files per disk, nearest first; dac: QEMU has a user of its
// own, and the backup's files keep their owner; here answers whether a network exists.
func instantDefinition(x *libvirtxml.Domain, m InstantMachine, spec InstantSpec, chains [][]string, dac bool, freeKiB uint64, here func(kind, name string) bool) []string {
	var notes []string
	var macs []*libvirtxml.DomainInterfaceMAC
	for _, n := range x.Devices.Interfaces {
		macs = append(macs, n.MAC)
	}
	prepareClone(x, m.Name)
	x.UUID = m.UUID

	// Only what the backup holds may be written: a shared or left-out disk still belongs to the
	// original machine.
	disks := x.Devices.Disks[:0]
	for _, d := range x.Devices.Disks {
		i := slices.IndexFunc(m.Disks, func(b InstantDisk) bool { return d.Target != nil && b.Target == d.Target.Dev })
		dev := orDefault(d.Device, "disk")
		switch {
		case i >= 0:
			d.Source = &libvirtxml.DomainDiskSource{File: &libvirtxml.DomainDiskSourceFile{File: m.Disks[i].Overlay}}
			d.Driver = &libvirtxml.DomainDiskDriver{Name: "qemu", Type: "qcow2", Cache: driverCache(d.Driver), Discard: "unmap"}
			d.BackingStore = backingOf(chains[i], dac)
		case dev == "cdrom" || dev == "floppy":
			if src, _ := diskSource(d.Source); src != "" && filepath.IsAbs(src) && !fileExists(src) {
				d.Source = nil
			}
		default:
			notes = append(notes, fmt.Sprintf("Disk %s is not in the backup and was left out.", targetOf(&d)))
			continue
		}
		disks = append(disks, d)
	}
	x.Devices.Disks = disks

	if n := len(x.Devices.Hostdevs); n > 0 {
		notes = append(notes, "Devices of the host that were passed through were left out.")
	}
	if n := len(x.Devices.Filesystems); n > 0 {
		notes = append(notes, "Shared host folders were left out.")
	}
	if len(x.Devices.TPMs) > 0 {
		notes = append(notes, "Its TPM starts empty: a disk locked to the old one asks for its recovery key.")
	}
	nics := x.Devices.Interfaces
	if spec.Throwaway {
		isolateForTest(x, freeKiB)
		x.Description = instantDescription
	} else {
		x.Devices.Hostdevs, x.Devices.Filesystems = nil, nil
	}
	x.Devices.Interfaces = nil
	for i, n := range nics {
		switch spec.Network {
		case InstantIsolated:
			name := spec.Networks[nicSource(n)]
			if name == "" {
				continue
			}
			// The guest finds its own card again; nobody else is on that network.
			n = libvirtxml.DomainInterface{MAC: macs[i], Model: n.Model, Address: n.Address, Boot: n.Boot,
				Source: &libvirtxml.DomainInterfaceSource{Network: &libvirtxml.DomainInterfaceSourceNetwork{Network: name}}}
		default:
			kind, name, _ := strings.Cut(nicSource(n), ":")
			if kind == "other" || !here(kind, name) {
				notes = append(notes, fmt.Sprintf("The network card on %s was left out: that network is not on this host.", orDefault(name, "a special device")))
				continue
			}
			if spec.Network == InstantOff {
				n.Link = &libvirtxml.DomainInterfaceLink{State: "down"}
			}
		}
		x.Devices.Interfaces = append(x.Devices.Interfaces, n)
	}
	return notes
}

// backingOf spells the chain out, so nothing is probed, and keeps libvirt from giving the
// backup's files to QEMU's user (QEMU reads them through their group, see letQEMURead).
func backingOf(files []string, dac bool) *libvirtxml.DomainDiskBackingStore {
	b := &libvirtxml.DomainDiskBackingStore{} // ends the chain
	for _, f := range slices.Backward(files) {
		src := &libvirtxml.DomainDiskSourceFile{File: f}
		if dac {
			src.SecLabel = []libvirtxml.DomainDeviceSecLabel{{Model: "dac", Relabel: "no"}}
		}
		b = &libvirtxml.DomainDiskBackingStore{Format: &libvirtxml.DomainDiskFormat{Type: "qcow2"},
			Source: &libvirtxml.DomainDiskSource{File: src}, BackingStore: b}
	}
	return b
}

// StartInstant makes the machine PlanInstant described and starts it. When it fails, nothing of
// it stays. The caller has marked the backup as used (HoldBackup).
func (c *Client) StartInstant(ctx context.Context, m InstantMachine, report func(string)) error {
	l, err := c.conn()
	if err != nil {
		return err
	}
	release, err := c.leases.take("start from a backup", false, nameKey(m.Name), machineKey(m.UUID))
	if err != nil {
		return err
	}
	err = func() error {
		if _, err := l.DomainLookupByName(m.Name); err == nil {
			return refusedf("A machine named %s already exists.", m.Name)
		}
		if uid, gid, ok := qemuUser(l); ok {
			if err := letQEMURead(BackupDir(m.Dir), m.Files, uid, gid); err != nil {
				return err
			}
		}
		report("Preparing the disks…")
		for _, d := range m.Disks {
			defer inFlight.add(d.Overlay)()
			if err := createOverlay(ctx, d); err != nil {
				return err
			}
		}
		c.refreshPool(l, m.Pool)
		if _, err := l.DomainDefineXMLFlags(m.XML, libvirt.DomainDefineValidate); err != nil {
			return classify(err)
		}
		report("Starting " + m.Name + "…")
		return nil
	}()
	release()
	if err == nil {
		err = c.DomainAction(m.UUID, ActionStart)
	}
	if err != nil {
		if derr := c.DiscardInstant(m); derr != nil {
			c.log.Warn("start from a backup: something of the machine stays", "machine", m.Name, "err", derr)
		}
		return err
	}
	c.log.Info("machine started from a backup", "backup", m.Backup, "as", m.Name)
	return nil
}

// createOverlay makes an empty qcow2 on top of the backup's file; one that exists is refused.
func createOverlay(ctx context.Context, d InstantDisk) error {
	f, err := os.OpenFile(d.Overlay, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	f.Close()
	out, err := exec.CommandContext(ctx, "qemu-img", "create", "-q", "-f", "qcow2", "-F", "qcow2", "-b", d.Backing, d.Overlay).CombinedOutput()
	if err != nil {
		return fmt.Errorf("prepare disk %s: %v: %s", d.Target, err, strings.TrimSpace(string(out)))
	}
	return nil
}

// InstantState is where such a machine stands.
type InstantState struct {
	Gone    bool // it is no longer defined
	Running bool
	Agent   bool // its guest agent answers
	Channel bool // it has a guest agent channel at all
	// Reads: a disk still needs the backup.
	Reads bool
}

func (c *Client) InstantState(m InstantMachine) (InstantState, error) {
	l, d, err := c.lookup(m.UUID)
	if errors.Is(err, ErrNotFound) {
		return InstantState{Gone: true}, nil
	}
	if err != nil {
		return InstantState{}, err
	}
	sum, err := summary(l, d)
	if err != nil {
		return InstantState{}, classify(err)
	}
	st := InstantState{Running: isOn(sum.State) || sum.State == StatePaused}
	live, err := c.parseDomain(l, d, false)
	if err != nil {
		return st, err
	}
	st.Agent = st.Running && agentConnected(live)
	st.Channel = live.Devices != nil && slices.ContainsFunc(live.Devices.Channels, func(ch libvirtxml.DomainChannel) bool {
		return ch.Target != nil && ch.Target.VirtIO != nil && ch.Target.VirtIO.Name == "org.qemu.guest_agent.0"
	})
	inactive, err := c.parseDomain(l, d, true)
	if err != nil {
		return st, err
	}
	st.Reads = len(readsBackup(live, m)) > 0 || len(readsBackup(inactive, m)) > 0
	return st, nil
}

// AgentAnswers reports whether the guest agent of a machine is connected right now.
func (c *Client) AgentAnswers(uuid string) bool { return c.answers(uuid) }

// readsBackup are the disks that still have a file of the backup below them.
func readsBackup(x *libvirtxml.Domain, m InstantMachine) []string {
	var out []string
	if x.Devices == nil {
		return out
	}
	for _, d := range x.Devices.Disks {
		if slices.ContainsFunc(backingImages(d), func(p string) bool {
			return slices.ContainsFunc(m.Files, func(f InstantFile) bool { return f.Path == filepath.Clean(p) })
		}) {
			out = append(out, targetOf(&d))
		}
	}
	return out
}

// MoveInstant copies what is still only in the backup into the machine's own disks. A running
// machine keeps running. When ctx ends a copy in a running machine goes on by itself; the next
// call picks it up. limitMiB caps the copy per second (0: no cap).
func (c *Client) MoveInstant(ctx context.Context, m InstantMachine, limitMiB uint64, report func(string)) error {
	l, d, err := c.lookup(m.UUID)
	if err != nil {
		return err
	}
	release, err := c.leases.take("move out of a backup", true, machineKey(m.UUID))
	if err != nil {
		return err
	}
	defer release()
	// Snapshots inside a qcow2 count on the file below it as much as the disk does, and neither
	// a pull nor a rebase copies for them.
	if n, err := l.DomainSnapshotNum(d, 0); err != nil {
		return classify(err)
	} else if n > 0 {
		return refusedf("%s has snapshots, which need the backup too. Delete them first.", d.Name)
	}
	if len(checkpointNames(l, d)) > 0 {
		return refusedf("%s was backed up already and has checkpoints, which a move would break. Delete those backups, or let the machine run from its backup.", d.Name)
	}
	sum, err := summary(l, d)
	if err != nil {
		return classify(err)
	}
	on := isOn(sum.State) || sum.State == StatePaused
	x, err := c.parseDomain(l, d, !on)
	if err != nil {
		return err
	}
	todo := readsBackup(x, m)
	if free, _, ok := diskSpace(filepath.Dir(m.Disks[0].Overlay)); ok && len(todo) > 0 {
		var have uint64
		for _, dk := range m.Disks {
			if chain, err := qemuImgInfo(ctx, dk.Overlay, "qcow2"); err == nil && len(chain) > 0 {
				have += chain[0].ActualSize
			}
		}
		if need := m.NeedBytes - min(have, m.NeedBytes); free < need {
			return refusedf("Pool %s has %s free; moving the machine out of the backup needs about %s. Free some space first; until then it runs from the backup.", m.Pool, humanBytes(free), humanBytes(need))
		}
	}
	for i, target := range todo {
		step := fmt.Sprintf("disk %s (%d of %d)", target, i+1, len(todo))
		if on {
			err = c.pullDisk(ctx, l, d, m, target, limitMiB, step, report)
		} else {
			disk := findDisk(x, target)
			src, _ := diskSource(disk.Source)
			if b, _ := qcow2Backing(src); b != "" {
				report("Copying " + step + "…")
				err = standAlone(ctx, src)
			}
		}
		if err != nil {
			return err
		}
	}
	if err := c.forgetBacking(l, d, m); err != nil {
		return err
	}
	c.refreshPool(l, m.Pool)
	c.log.Info("machine moved out of its backup", "domain", d.Name, "backup", m.Backup)
	return nil
}

// standAlone copies everything an overlay reads from below into it. The old chain stays valid
// until the last step, so an interrupted run is simply done again.
func standAlone(ctx context.Context, overlay string) error {
	if out, err := exec.CommandContext(ctx, "qemu-img", "rebase", "-f", "qcow2", "-b", "", overlay).CombinedOutput(); err != nil {
		return fmt.Errorf("copy %s: %v: %s", filepath.Base(overlay), err, strings.TrimSpace(string(out)))
	}
	return nil
}

func (c *Client) pullDisk(ctx context.Context, l *libvirt.Libvirt, d libvirt.Domain, m InstantMachine, target string, limitMiB uint64, step string, report func(string)) error {
	found, _, _, _, _, err := l.DomainGetBlockJobInfo(d, target, 0)
	if err != nil {
		return classify(err)
	}
	if found == 0 { // else: started before a restart of VirtoMir
		if err := l.DomainBlockPull(d, target, limitMiB, 0); err != nil {
			return classify(err)
		}
	}
	report("Copying " + step + "…")
	t := time.NewTicker(time.Second)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-t.C:
		}
		found, _, _, cur, end, err := l.DomainGetBlockJobInfo(d, target, 0)
		if err != nil {
			return classify(err)
		}
		if found == 0 {
			break
		}
		if end > 0 {
			report(fmt.Sprintf("Copying %s: %d %%", step, cur*100/end))
		}
	}
	x, err := c.parseDomain(l, d, false)
	if err != nil {
		return err
	}
	if slices.Contains(readsBackup(x, m), target) {
		return refusedf("The copy of disk %s stopped before it was complete (is the pool full, or was the machine switched off?). The machine still runs from the backup; start the move again.", target)
	}
	return nil
}

// forgetBacking takes the backup out of the stored definition of disks that no longer need it.
func (c *Client) forgetBacking(l *libvirt.Libvirt, d libvirt.Domain, m InstantMachine) error {
	x, err := c.parseDomain(l, d, true)
	if err != nil {
		return err
	}
	changed := false
	for i := range x.Devices.Disks {
		dk := &x.Devices.Disks[i]
		if dk.BackingStore == nil || !slices.ContainsFunc(m.Disks, func(b InstantDisk) bool { return b.Target == targetOf(dk) }) {
			continue
		}
		if src, _ := diskSource(dk.Source); src != "" {
			if b, _ := qcow2Backing(src); b != "" {
				return refusedf("Disk %s still needs the backup.", targetOf(dk))
			}
		}
		dk.BackingStore, changed = nil, true
	}
	if !changed {
		return nil
	}
	doc, err := x.Marshal()
	if err != nil {
		return err
	}
	_, err = l.DomainDefineXMLFlags(doc, libvirt.DomainDefineValidate)
	return classify(err)
}

// DiscardInstant switches the machine off and deletes it with its overlays, also one that was
// only half made. The backup stays as it is.
func (c *Client) DiscardInstant(m InstantMachine) error {
	l, err := c.conn()
	if err != nil {
		return err
	}
	u, err := parseUUID(m.UUID)
	if err != nil {
		return err
	}
	own := map[string]bool{}
	if d, err := l.DomainLookupByUUID(u); err == nil {
		if x, err := c.parseDomain(l, d, true); err == nil && x.Devices != nil {
			for _, dk := range x.Devices.Disks {
				if src, _ := diskSource(dk.Source); src != "" {
					own[src] = true
				}
			}
		}
		if err := l.DomainDestroyFlags(d, libvirt.DomainDestroyDefault); err != nil && !libvirt.IsNotFound(err) {
			var le libvirt.Error
			if !errors.As(err, &le) || libvirt.ErrorNumber(le.Code) != libvirt.ErrOperationInvalid {
				return classify(err)
			}
		}
		// Without its storage: only the overlays below go, never a disk or a seed image that
		// belongs to the original machine.
		if _, err := c.Delete(m.UUID, false); err != nil {
			return err
		}
	} else if err = classify(err); !errors.Is(err, ErrNotFound) {
		return err
	}
	users, err := c.diskUsers(l)
	if err != nil {
		return err
	}
	for _, dk := range m.Disks {
		if len(users[dk.Overlay]) > 0 || !own[dk.Overlay] && !ownOverlay(dk) {
			continue
		}
		if err := os.Remove(dk.Overlay); err != nil && !errors.Is(err, fs.ErrNotExist) {
			vol, verr := l.StorageVolLookupByPath(dk.Overlay) // a share root may not write on
			if verr != nil || deleteVol(l, vol) != nil {
				return err
			}
		}
	}
	c.refreshPool(l, m.Pool)
	return nil
}

// ownOverlay: the file is the overlay made for this disk (or the empty file before it), and not
// something that took its name.
func ownOverlay(d InstantDisk) bool {
	st, err := os.Lstat(d.Overlay)
	if err != nil || !st.Mode().IsRegular() {
		return false
	}
	b, _ := qcow2Backing(d.Overlay)
	return b == filepath.Clean(d.Backing) || st.Size() == 0
}

// CloseBackup gives the backup's files back to root alone and reports whether they are as they
// were when the machine started. last: nothing else reads this machine's backups.
func (c *Client) CloseBackup(m InstantMachine, last bool) (untouched bool) {
	untouched = true
	for _, f := range m.Files {
		now, err := instantFile(f.Path)
		if err != nil || now != f {
			untouched = false
			c.log.Error("a backup file changed while a machine ran from it", "file", f.Path, "err", err)
		}
		if last && os.Geteuid() == 0 {
			for _, p := range []string{f.Path, filepath.Dir(f.Path)} {
				_ = os.Chown(p, 0, 0)
			}
		}
	}
	return untouched
}

func instantFile(p string) (InstantFile, error) {
	st, err := os.Stat(p)
	if err != nil {
		return InstantFile{}, err
	}
	return InstantFile{Path: p, Size: st.Size(), Modified: st.ModTime().UnixNano()}, nil
}

// qemuUser is the user and group QEMU runs machines as; ok is false for root or when unknown.
func qemuUser(l *libvirt.Libvirt) (uid, gid int, ok bool) {
	raw, err := l.ConnectGetCapabilities()
	if err != nil {
		return 0, 0, false
	}
	return parseQEMUUser(string(raw))
}

func parseQEMUUser(caps string) (uid, gid int, ok bool) {
	var x libvirtxml.Caps
	if x.Unmarshal(caps) != nil {
		return 0, 0, false
	}
	for _, s := range x.Host.SecModel {
		if s.Name != "dac" {
			continue
		}
		for _, b := range s.Labels {
			if b.Type == "kvm" || b.Type == "qemu" {
				return parseDACLabel(b.Value)
			}
		}
	}
	return 0, 0, false
}

// letQEMURead lets QEMU's group read the files and pass their folders; the owner stays root and
// the group gets no right to write.
func letQEMURead(dir BackupDir, files []InstantFile, uid, gid int) error {
	root := filepath.Clean(string(dir))
	folders := map[string]bool{}
	for _, f := range files {
		folders[filepath.Dir(f.Path)] = true
		if err := grantRead(f.Path, gid, 0o640); err != nil {
			return err
		}
	}
	for folder := range folders {
		if err := grantRead(folder, gid, 0o750); err != nil {
			return err
		}
		for p := filepath.Dir(folder); ; p = filepath.Dir(p) {
			st, err := os.Stat(p)
			if err != nil {
				return err
			}
			if !canPass(st, uid, gid) {
				if p != root && !strings.HasPrefix(p, root+string(filepath.Separator)) {
					return refusedf("QEMU (user %d) cannot reach the backups because it may not pass through %s. Allow it with: chmod o+x %s", uid, p, p)
				}
				if err := os.Chmod(p, st.Mode().Perm()|0o001); err != nil {
					return err
				}
			}
			if filepath.Dir(p) == p {
				break
			}
		}
	}
	return nil
}

func grantRead(p string, gid int, mode fs.FileMode) error {
	if err := os.Chown(p, 0, gid); err != nil {
		// A network share that maps root to nobody: fine if everyone may read there.
		st, serr := os.Stat(p)
		if serr == nil && st.Mode().Perm()&0o004 != 0 {
			return nil
		}
		return refusedf("QEMU may not read %s, and VirtoMir cannot allow it (%v). Restore the backup instead, or let the share keep root's rights (no_root_squash).", p, err)
	}
	return os.Chmod(p, mode)
}

// roomiestFilePool is the active pool that keeps files and has the most room.
func (c *Client) roomiestFilePool() (string, error) {
	pools, err := c.ListPools()
	if err != nil {
		return "", err
	}
	name, room := "", uint64(0)
	for _, p := range pools {
		if p.Active && (p.Type == "dir" || p.Type == "netfs" || p.Type == "fs") && !isBlockPool(p.Name) && p.AvailableBytes > room {
			name, room = p.Name, p.AvailableBytes
		}
	}
	if name == "" {
		return "", refusedf("There is no started directory or NFS pool. Create one under Storage first.")
	}
	return name, nil
}
