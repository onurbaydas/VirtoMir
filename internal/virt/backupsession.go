package virt

// Backup sessions (#79): the disks of a machine at one moment, for backup software to read
// over HTTPS, with a list of what changed since its last visit. A session of a running
// machine is a pull-mode backup job of libvirt; nothing is copied on this host. Restore
// sessions are the way back: empty disks to write to, and a machine made of them.
//
// Checkpoints of these sessions are named after the client that asked, so two products and
// VirtoMir's own incremental backups (checkpointPrefix) never delete each other's.

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"math"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/digitalocean/go-libvirt"
	"libvirt.org/go/libvirtxml"

	"github.com/onurbaydas/virtomir/internal/archive"
	"github.com/onurbaydas/virtomir/internal/nbd"
)

// SessionIdle is how long a session lives without a request: a client that died must not
// leave a machine with a backup job that grows, or one that cannot be started.
const SessionIdle = 30 * time.Minute

// maxExtents is the most one answer lists; the client goes on where it stopped.
const maxExtents = 50000

// BackupSession is a machine's disks, readable until the session ends.
type BackupSession struct {
	ID      string    `json:"id"`
	Machine string    `json:"machine"`
	UUID    string    `json:"uuid"`
	Client  string    `json:"client"`
	Started time.Time `json:"started"`
	// Expires moves with every request.
	Expires time.Time `json:"expires"`
	Live    bool      `json:"live"`
	// Consistency of a running machine: frozen (the guest agent paused its file systems) or crash.
	Consistency string `json:"consistency,omitempty"`
	// Incremental: the extents list what changed since From. Otherwise everything has to be
	// read, and FullReason says why when an incremental session was asked for.
	Incremental bool   `json:"incremental"`
	From        string `json:"from,omitempty"`
	FullReason  string `json:"fullReason,omitempty"`
	// Checkpoint to pass as from next time; empty when the machine cannot keep one now.
	Checkpoint     string `json:"checkpoint,omitempty"`
	CheckpointNote string `json:"checkpointNote,omitempty"`
	// DomainXML is what a restore session needs back.
	DomainXML string        `json:"domainXml,omitempty"`
	Disks     []SessionDisk `json:"disks"`
}

// SessionDisk is one disk of a session.
type SessionDisk struct {
	Target    string `json:"target"`
	SizeBytes int64  `json:"sizeBytes"`
	// Written so far, in a restore session.
	WrittenBytes int64 `json:"writtenBytes,omitempty"`
}

// SessionExtent is a run of bytes to back up. Zero: it reads as zeros, so there is no need
// to fetch it, but a restore has to have zeros there.
type SessionExtent struct {
	Offset int64 `json:"offset"`
	Length int64 `json:"length"`
	Zero   bool  `json:"zero,omitempty"`
}

// Checkpoint is a moment changes can be asked since.
type Checkpoint struct {
	Name    string    `json:"name"`
	Client  string    `json:"client"`
	Created time.Time `json:"created"`
}

type openDisk struct {
	conn *nbd.Conn
	done int64
	stop func() error // restore: ends the server and closes the image
	def  func(d *libvirtxml.DomainDisk)
	size int64
}

type session struct {
	mu    sync.Mutex // one request that ends or finishes the session at a time
	users sync.WaitGroup
	info  BackupSession
	disks map[string]*openDisk
	order []string
	close func(ok bool)
	timer *time.Timer
	// active requests; the idle time starts when the last one is done. Both under the set's lock.
	active int
	ended  bool
	// Restore sessions.
	restore *RestoreSpec
	xml     *libvirtxml.Domain
	notes   []string
}

// sessionSet holds the open sessions of this host.
type sessionSet struct {
	mu  sync.Mutex
	all map[string]*session
}

func sessionID() string {
	b := make([]byte, 12)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

func (s *sessionSet) add(x *session) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.all == nil {
		s.all = map[string]*session{}
	}
	s.all[x.info.ID] = x
	x.info.Expires = time.Now().Add(SessionIdle).UTC()
	x.timer = time.AfterFunc(SessionIdle, func() {
		s.mu.Lock()
		busy := x.active > 0
		s.mu.Unlock()
		if !busy {
			s.end(x, false)
		}
	})
}

// use finds a session and keeps it open until done is called.
func (s *sessionSet) use(id string, restore bool) (x *session, done func(), err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	x = s.all[id]
	if x == nil || x.ended || (x.restore != nil) != restore {
		return nil, nil, fmt.Errorf("%w: no such session (it ends %d minutes after the last request)", ErrNotFound, int(SessionIdle.Minutes()))
	}
	x.timer.Stop()
	x.users.Add(1)
	x.active++
	return x, sync.OnceFunc(func() {
		s.mu.Lock()
		defer s.mu.Unlock()
		x.info.Expires = time.Now().Add(SessionIdle).UTC()
		if x.active--; x.active == 0 && !x.ended {
			x.timer.Reset(SessionIdle)
		}
		x.users.Done()
	}), nil
}

// end closes a session once. ok says whether the client has everything it wanted.
func (s *sessionSet) end(x *session, ok bool) bool {
	s.mu.Lock()
	if x.ended {
		s.mu.Unlock()
		return false
	}
	x.ended = true
	x.timer.Stop()
	delete(s.all, x.info.ID)
	s.mu.Unlock()
	x.close(ok)
	return true
}

func (s *sessionSet) list(restore bool, uuid string) []BackupSession {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := []BackupSession{}
	for _, x := range s.all {
		if (x.restore != nil) == restore && (uuid == "" || strings.EqualFold(x.info.UUID, uuid)) {
			i := x.snapshot()
			i.DomainXML = ""
			out = append(out, i)
		}
	}
	slices.SortFunc(out, func(a, b BackupSession) int { return a.Started.Compare(b.Started) })
	return out
}

// snapshot is the session's description now; the caller holds the set's lock.
func (x *session) snapshot() BackupSession {
	i := x.info
	i.Disks = []SessionDisk{}
	for _, t := range x.order {
		i.Disks = append(i.Disks, SessionDisk{Target: t, SizeBytes: x.disks[t].size, WrittenBytes: x.disks[t].done})
	}
	return i
}

func (s *sessionSet) describe(x *session) BackupSession {
	s.mu.Lock()
	defer s.mu.Unlock()
	return x.snapshot()
}

func (x *session) disk(target string) (*openDisk, error) {
	d := x.disks[target]
	if d == nil {
		return nil, fmt.Errorf("%w: the session has no disk %s", ErrNotFound, target)
	}
	return d, nil
}

var clientRE = regexp.MustCompile(`[^a-z0-9]+`)

// clientSlug makes a client's name fit into a checkpoint's.
func clientSlug(name string) string {
	s := strings.Trim(clientRE.ReplaceAllString(strings.ToLower(name), "-"), "-")
	return orDefault(s[:min(len(s), 40)], "client")
}

const clientCheckpoint = "client-"

// clientOf is the client a session's checkpoint belongs to: client-<name>-<stamp>.
func clientOf(checkpoint string) (string, time.Time, bool) {
	rest, ok := strings.CutPrefix(checkpoint, clientCheckpoint)
	i := len(rest) - len("20060102-150405.000") - 1
	if !ok || i < 1 || rest[i] != '-' {
		return "", time.Time{}, false
	}
	t, err := time.Parse("20060102-150405.000", rest[i+1:])
	return rest[:i], t, err == nil
}

// StartBackupSession opens a machine's disks for client. from is the checkpoint of an
// earlier session of the same client, or empty for everything.
func (c *Client) StartBackupSession(uuid, client, from string) (BackupSession, error) {
	client = clientSlug(client)
	l, d, err := c.lookup(uuid)
	if err != nil {
		return BackupSession{}, err
	}
	id := formatUUID(d.UUID)
	if who, _, ok := clientOf(from); from != "" && (!ok || who != client) {
		return BackupSession{}, invalidf("%q is no checkpoint of %s. Pass the checkpoint an earlier session of the same token returned.", from, client)
	}
	release, err := c.leases.take("backup session", true, machineKey(id))
	if err != nil {
		return BackupSession{}, err
	}
	ctx, cancel := context.WithCancel(context.Background())
	var src *diskStreams
	fail := func(err error) (BackupSession, error) {
		if src != nil {
			src.Close()
		}
		cancel()
		release()
		return BackupSession{}, err
	}
	raw, err := l.DomainGetXMLDesc(d, libvirt.DomainXMLInactive)
	if err != nil {
		return fail(classify(err))
	}
	x, err := c.parseDomain(l, d, true)
	if err != nil {
		return fail(err)
	}
	if x.Type == "lxc" || c.meta(l, d).Kind == "container" {
		return fail(refusedf("%s is a system container; backup sessions are for virtual machines.", d.Name))
	}
	disks := backupDisks(x)
	if len(disks) == 0 {
		return fail(refusedf("%s has no disks to back up.", d.Name))
	}
	sum, err := summary(l, d)
	if err != nil {
		return fail(classify(err))
	}
	running := isOn(sum.State) || sum.State == StatePaused
	s := &session{disks: map[string]*openDisk{}, info: BackupSession{ID: sessionID(), Machine: d.Name, UUID: id, Client: client,
		Started: time.Now().UTC(), DomainXML: raw}}
	qcow2 := !slices.ContainsFunc(disks, func(d libvirtxml.DomainDisk) bool { return diskFormat(d) != "qcow2" })
	var cp libvirt.OptString
	switch {
	case !running:
		s.info.CheckpointNote = "The machine is off, so no new checkpoint could be made. Changes since the last one stay recorded: keep using it."
	case !qcow2:
		s.info.CheckpointNote = "Only qcow2 disks can record what changes; every session reads this machine in full."
	default:
		s.info.Checkpoint = clientCheckpoint + client + "-" + s.info.Started.Format("20060102-150405.000")
		var bd []BackupDisk
		for _, disk := range disks {
			bd = append(bd, BackupDisk{Target: disk.Target.Dev})
		}
		cp = libvirt.OptString{checkpointXML(s.info.Checkpoint, bd)}
	}
	if from != "" {
		switch {
		case !running:
			s.info.FullReason = "The machine is off; what changed can only be read while it runs."
		case !slices.Contains(checkpointNames(l, d), from):
			s.info.FullReason = "The checkpoint is gone (the machine was restored, moved or its disks changed)."
		default:
			s.info.Incremental, s.info.From = true, from
		}
	}
	base := ""
	if s.info.Incremental {
		base = from
	}
	src, err = c.openDisks(ctx, l, d, disks, base, cp)
	if err != nil && base != "" {
		// libvirt refuses a base whose record is damaged, or that lacks a disk added since.
		c.log.Warn("incremental backup session not possible, reading in full", "domain", d.Name, "from", from, "err", err)
		s.info.Incremental, s.info.From = false, ""
		s.info.FullReason = "What changed since the checkpoint is not known: " + err.Error()
		base = ""
		src, err = c.openDisks(ctx, l, d, disks, "", cp)
	}
	if err != nil {
		return fail(err)
	}
	if src.Live {
		s.info.Live = true
		s.info.Consistency, _ = consistencyOf(src.FreezeErr)
	}
	dropCP := func(name string) {
		if name == "" {
			return
		}
		if o, err := l.DomainCheckpointLookupByName(d, name, 0); err == nil {
			if err := l.DomainCheckpointDelete(o, 0); err != nil {
				c.log.Warn("backup checkpoint kept", "domain", d.Name, "checkpoint", name, "err", err)
			}
		}
	}
	for _, disk := range disks {
		contexts := []string{nbd.Allocation}
		if base != "" {
			contexts = append(contexts, nbd.DirtyBitmap("backup-"+disk.Target.Dev))
		}
		conn, err := src.open(ctx, disk.Target.Dev, contexts...)
		if err != nil {
			src.Close()
			src = nil
			dropCP(s.info.Checkpoint)
			return fail(fmt.Errorf("open disk %s: %w", disk.Target.Dev, err))
		}
		s.disks[disk.Target.Dev] = &openDisk{conn: conn, size: conn.Size()}
		s.order = append(s.order, disk.Target.Dev)
	}
	s.close = func(ok bool) {
		cancel() // ends requests under way
		s.users.Wait()
		for _, o := range s.disks {
			_ = o.conn.Close()
		}
		src.Close()
		if !ok {
			dropCP(s.info.Checkpoint) // the next session starts from the old one again
		} else if s.info.Checkpoint != "" {
			for _, name := range checkpointNames(l, d) {
				if who, _, mine := clientOf(name); mine && who == client && name != s.info.Checkpoint {
					dropCP(name) // libvirt merges its record into the newer one's
				}
			}
		}
		release()
		c.log.Info("backup session ended", "domain", d.Name, "client", client, "ok", ok)
	}
	c.sessions.add(s)
	c.log.Info("backup session started", "domain", d.Name, "client", client, "incremental", s.info.Incremental, "live", s.info.Live)
	return c.sessions.describe(s), nil
}

// BackupSessions lists the open ones, of one machine or all.
func (c *Client) BackupSessions(uuid string) []BackupSession { return c.sessions.list(false, uuid) }

// BackupSessionOf answers one session of a machine; asking also keeps it open.
func (c *Client) BackupSessionOf(uuid, id string) (BackupSession, error) {
	s, done, err := c.sessionOf(uuid, id)
	if err != nil {
		return BackupSession{}, err
	}
	done()
	return c.sessions.describe(s), nil
}

func (c *Client) sessionOf(uuid, id string) (*session, func(), error) {
	s, done, err := c.sessions.use(id, false)
	if err == nil && !strings.EqualFold(s.info.UUID, uuid) {
		done()
		return nil, nil, fmt.Errorf("%w: no such session of this machine", ErrNotFound)
	}
	return s, done, err
}

// EndBackupSession closes a session. ok: the client has stored it, so its checkpoint takes
// the place of the older ones; otherwise the checkpoint goes and the older one stays.
func (c *Client) EndBackupSession(uuid, id string, ok bool) error {
	s, done, err := c.sessionOf(uuid, id)
	if err != nil {
		return err
	}
	done()
	c.sessions.end(s, ok)
	return nil
}

// SessionExtents lists what a client has to store of a disk, from offset on. next is where to
// go on, -1 at the end.
func (c *Client) SessionExtents(uuid, id, target string, offset int64) (extents []SessionExtent, next int64, err error) {
	s, done, err := c.sessionOf(uuid, id)
	if err != nil {
		return nil, 0, err
	}
	defer done()
	o, err := s.disk(target)
	if err != nil {
		return nil, 0, err
	}
	if offset < 0 || offset > o.size {
		return nil, 0, invalidf("The disk has %d bytes.", o.size)
	}
	extents = []SessionExtent{}
	for at := offset; at < o.size; {
		n := min(o.size-at, 64<<30)
		data, err := o.conn.Extents(nbd.Allocation, at, n)
		if err != nil {
			return nil, 0, s.lost(err)
		}
		var dirty []nbd.Extent
		if s.info.Incremental {
			if dirty, err = o.conn.Extents(nbd.DirtyBitmap("backup-"+target), at, n); err != nil {
				return nil, 0, s.lost(err)
			}
		} else {
			dirty = []nbd.Extent{{Offset: at, Length: n, Flags: 1}}
		}
		for _, e := range changed(data, dirty) {
			if k := len(extents) - 1; k >= 0 && extents[k].Zero == e.Zero && extents[k].Offset+extents[k].Length == e.Offset {
				extents[k].Length += e.Length
				continue
			}
			if len(extents) == maxExtents {
				return extents, e.Offset, nil
			}
			extents = append(extents, e)
		}
		at += n
	}
	return extents, -1, nil
}

// changed is the dirty parts of a disk, split into data and zeros. Both lists are sorted.
func changed(data, dirty []nbd.Extent) []SessionExtent {
	var out []SessionExtent
	i := 0
	for _, d := range dirty {
		if !d.Dirty() {
			continue
		}
		at, end := d.Offset, d.Offset+d.Length
		for at < end {
			for i < len(data) && data[i].Offset+data[i].Length <= at {
				i++
			}
			e := SessionExtent{Offset: at, Length: end - at}
			if i < len(data) {
				if a := data[i]; a.Offset > at {
					e.Length = min(e.Length, a.Offset-at)
				} else {
					e.Length = min(e.Length, a.Offset+a.Length-at)
					e.Zero = a.Zero()
				}
			}
			out = append(out, e)
			at += e.Length
		}
	}
	return out
}

func (s *session) lost(err error) error {
	return refusedf("The disks cannot be read any more (was the machine shut down?). End the session and start a new one. %v", err)
}

// SessionDisk opens a disk of a session for reading; the caller closes it.
func (c *Client) SessionDisk(uuid, id, target string) (io.ReadSeekCloser, error) {
	s, done, err := c.sessionOf(uuid, id)
	if err != nil {
		return nil, err
	}
	o, err := s.disk(target)
	if err != nil {
		done()
		return nil, err
	}
	return &diskReader{SectionReader: io.NewSectionReader(o.conn, 0, o.size), done: done}, nil
}

// diskReader reads ahead: HTTP copies in small pieces, and each would be a request to QEMU.
type diskReader struct {
	*io.SectionReader
	buf  []byte
	have []byte
	done func()
}

func (r *diskReader) Read(p []byte) (int, error) {
	if len(r.have) == 0 {
		if r.buf == nil {
			r.buf = make([]byte, 1<<20)
		}
		n, err := r.SectionReader.Read(r.buf)
		if n == 0 {
			return 0, err
		}
		r.have = r.buf[:n]
	}
	n := copy(p, r.have)
	r.have = r.have[n:]
	return n, nil
}

func (r *diskReader) Seek(off int64, whence int) (int64, error) {
	if whence == io.SeekCurrent {
		off -= int64(len(r.have))
	}
	r.have = nil
	return r.SectionReader.Seek(off, whence)
}

func (r *diskReader) Close() error { r.done(); return nil }

// Checkpoints lists the moments backup clients can ask changes since.
func (c *Client) Checkpoints(uuid string) ([]Checkpoint, error) {
	l, d, err := c.lookup(uuid)
	if err != nil {
		return nil, err
	}
	out := []Checkpoint{}
	for _, n := range checkpointNames(l, d) {
		if who, t, ok := clientOf(n); ok {
			out = append(out, Checkpoint{Name: n, Client: who, Created: t})
		}
	}
	slices.SortFunc(out, func(a, b Checkpoint) int { return b.Created.Compare(a.Created) })
	return out, nil
}

// DeleteCheckpoint removes a client's checkpoint: a retired backup product must not leave the
// machine recording changes for it for ever.
func (c *Client) DeleteCheckpoint(uuid, name string) error {
	l, d, err := c.lookup(uuid)
	if err != nil {
		return err
	}
	if _, _, ok := clientOf(name); !ok {
		return invalidf("%q is no checkpoint of a backup client.", name)
	}
	release, err := c.leases.take("checkpoint", false, machineKey(formatUUID(d.UUID)))
	if err != nil {
		return err
	}
	defer release()
	cp, err := l.DomainCheckpointLookupByName(d, name, 0)
	if err != nil {
		return classify(err)
	}
	return classify(l.DomainCheckpointDelete(cp, 0))
}

// ---- Restore ---------------------------------------------------------------------------------

// RestoreSpec is a machine to make from a backup client's copy.
type RestoreSpec struct {
	// DomainXML as a backup session returned it.
	DomainXML string `json:"domainXml"`
	ArchiveImport
	Disks []SessionDisk `json:"disks"`
}

// StartRestoreSession makes empty disks for the machine. It exists once the session finishes.
func (c *Client) StartRestoreSession(client string, o RestoreSpec) (BackupSession, error) {
	var x libvirtxml.Domain
	if err := x.Unmarshal(o.DomainXML); err != nil {
		return BackupSession{}, invalidf("The machine definition is not valid: %v", err)
	}
	name := orDefault(strings.TrimSpace(o.Name), x.Name)
	if err := checkName("Machine", name); err != nil {
		return BackupSession{}, err
	}
	if len(o.Disks) == 0 {
		return BackupSession{}, invalidf("Name at least one disk to restore.")
	}
	m := archive.Manifest{UUID: x.UUID}
	var need uint64
	for _, d := range o.Disks {
		if !diskTargetRE.MatchString(d.Target) || d.SizeBytes <= 0 || d.SizeBytes > math.MaxInt64/2 || d.SizeBytes%512 != 0 ||
			slices.ContainsFunc(m.Disks, func(a archive.Disk) bool { return a.Target == d.Target }) {
			return BackupSession{}, invalidf("Give each disk once, with its target (vda) and its size in bytes, as the backup session listed it.")
		}
		m.Disks = append(m.Disks, archive.Disk{Target: d.Target, SizeBytes: d.SizeBytes})
		need += uint64(d.SizeBytes)
	}
	l, err := c.conn()
	if err != nil {
		return BackupSession{}, err
	}
	keep, err := parseUUID(x.UUID)
	if o.KeepIdentity {
		if err != nil {
			return BackupSession{}, invalidf("The definition has no usable machine ID; restore it as a new machine.")
		}
		if other, err := l.DomainLookupByUUID(keep); err == nil {
			return BackupSession{}, refusedf("The original (%s) is on this host; restore it as a new machine.", other.Name)
		}
	}
	notes, err := foreignDomain(&x, m, o.ArchiveImport, func(n string) bool { return networkHere(l, n) })
	if err != nil {
		return BackupSession{}, err
	}
	if o.KeepIdentity {
		x.UUID = m.UUID
	}
	x.Name = name
	if x.Title != "" {
		x.Title = name
	}
	if note := knownMachineType(l, &x); note != "" {
		notes = append(notes, note)
	}
	sp, err := l.StoragePoolLookupByName(o.Pool)
	if err != nil {
		return BackupSession{}, classify(err)
	}
	kind := poolTypeOf(l, sp)
	files := kind == "dir" || kind == "fs" || kind == "netfs"
	if !files && kind != "logical" && kind != "zfs" {
		return BackupSession{}, invalidf("Restore into a directory, NFS, file system, LVM or ZFS pool (pool %s is %s).", o.Pool, kind)
	}
	// A thin file may stay smaller than the disk, a logical volume may not.
	if _, _, _, avail, err := l.StoragePoolGetInfo(sp); err == nil && !files && need > avail {
		return BackupSession{}, refusedf("Pool %s has %s free; the disks take %s.", o.Pool, humanBytes(avail), humanBytes(need))
	}
	release, err := c.leases.take("restore session", false, nameKey(name))
	if err != nil {
		return BackupSession{}, err
	}
	if c.nameTaken(l, name) {
		release()
		return BackupSession{}, refusedf("A machine named %s already exists. Give this one another name.", name)
	}
	ctx, cancel := context.WithCancel(context.Background())
	s := &session{disks: map[string]*openDisk{}, restore: &o, xml: &x, notes: notes,
		info: BackupSession{ID: sessionID(), Machine: name, Client: clientSlug(client), Started: time.Now().UTC()}}
	var volumes []libvirt.StorageVol
	var inUse []func()
	s.close = func(ok bool) {
		if !ok {
			cancel()
		}
		s.users.Wait()
		for _, d := range s.disks {
			_ = d.conn.Close()
			if err := d.stop(); err != nil && ok {
				c.log.Error("restore: closing a disk", "machine", name, "err", err)
			}
		}
		cancel()
		for _, f := range inUse {
			f()
		}
		if !ok {
			for _, v := range volumes {
				dropVolume(c.log, l, v)
			}
		}
		_ = l.StoragePoolRefresh(sp, 0)
		release()
	}
	for _, d := range o.Disks {
		volName, format := name+"-"+d.Target, "raw"
		if files {
			volName, format = volName+".qcow2", "qcow2"
		}
		vol, dst, err := createVolume(l, o.Pool, volName, uint64(d.SizeBytes), format)
		if err != nil {
			s.close(false)
			return BackupSession{}, err
		}
		volumes = append(volumes, vol)
		inUse = append(inUse, inFlight.add(dst))
		sock, stop, err := nbd.Serve(ctx, dst, format, true)
		if err != nil {
			s.close(false)
			return BackupSession{}, err
		}
		conn, err := nbd.Dial(ctx, sock, "disk")
		if err == nil && conn.Size() < d.SizeBytes {
			err = fmt.Errorf("the new volume is smaller than the disk (%d < %d bytes)", conn.Size(), d.SizeBytes)
		}
		if err == nil && !files { // it may hold old data
			err = conn.Zero(0, conn.Size())
		}
		if err != nil {
			_ = stop()
			s.close(false)
			return BackupSession{}, err
		}
		s.order = append(s.order, d.Target)
		s.disks[d.Target] = &openDisk{conn: conn, size: d.SizeBytes, stop: sync.OnceValue(stop), def: func(def *libvirtxml.DomainDisk) {
			def.Driver = &libvirtxml.DomainDiskDriver{Name: "qemu", Type: format, Cache: driverCache(def.Driver), Discard: "unmap"}
			if files {
				def.Source = &libvirtxml.DomainDiskSource{File: &libvirtxml.DomainDiskSourceFile{File: dst}}
			} else {
				def.Source = &libvirtxml.DomainDiskSource{Block: &libvirtxml.DomainDiskSourceBlock{Dev: dst}}
			}
		}}
	}
	c.sessions.add(s)
	return c.sessions.describe(s), nil
}

var diskTargetRE = regexp.MustCompile(`^[a-z]{2,4}[a-z]{0,2}$`)

// RestoreSessions lists the open ones.
func (c *Client) RestoreSessions() []BackupSession { return c.sessions.list(true, "") }

// RestoreSession answers one, and keeps it open.
func (c *Client) RestoreSession(id string) (BackupSession, error) {
	s, done, err := c.sessions.use(id, true)
	if err != nil {
		return BackupSession{}, err
	}
	done()
	return c.sessions.describe(s), nil
}

// WriteRestoreDisk writes length bytes of r at offset. length -1: until r ends.
func (c *Client) WriteRestoreDisk(id, target string, offset, length int64, r io.Reader) (int64, error) {
	s, done, err := c.sessions.use(id, true)
	if err != nil {
		return 0, err
	}
	defer done()
	o, err := s.disk(target)
	if err != nil {
		return 0, err
	}
	if offset < 0 || offset > o.size || length > o.size-offset {
		return 0, invalidf("That is past the end of the disk (%d bytes).", o.size)
	}
	buf := make([]byte, 1<<20)
	var n int64
	for length < 0 || n < length {
		b := buf
		if length >= 0 {
			b = b[:min(int64(len(b)), length-n)]
		}
		k, rerr := io.ReadFull(r, b)
		if int64(k) > o.size-offset-n {
			return n, invalidf("That is past the end of the disk (%d bytes).", o.size)
		}
		if k > 0 {
			if _, err := o.conn.WriteAt(b[:k], offset+n); err != nil {
				return n, fmt.Errorf("write disk %s: %w", target, err)
			}
			n += int64(k)
			c.sessions.mu.Lock()
			o.done += int64(k)
			c.sessions.mu.Unlock()
		}
		if errors.Is(rerr, io.EOF) || errors.Is(rerr, io.ErrUnexpectedEOF) {
			if length >= 0 && n < length {
				return n, invalidf("Only %d of %d bytes arrived. Send the rest again.", n, length)
			}
			break
		}
		if rerr != nil {
			return n, rerr
		}
	}
	return n, nil
}

// ZeroRestoreDisk makes a part of a disk zeros without sending them.
func (c *Client) ZeroRestoreDisk(id, target string, offset, length int64) error {
	s, done, err := c.sessions.use(id, true)
	if err != nil {
		return err
	}
	defer done()
	o, err := s.disk(target)
	if err != nil {
		return err
	}
	if offset < 0 || length <= 0 || offset > o.size || length > o.size-offset {
		return invalidf("That is past the end of the disk (%d bytes).", o.size)
	}
	return o.conn.Zero(offset, length)
}

// EndRestoreSession finishes a session, which defines the machine (not started), or gives it
// up, which deletes its disks.
func (c *Client) EndRestoreSession(id string, finish bool) (ArchiveResult, error) {
	s, done, err := c.sessions.use(id, true)
	if err != nil {
		return ArchiveResult{}, err
	}
	done()
	if !finish {
		c.sessions.end(s, false)
		return ArchiveResult{}, nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, done, err = c.sessions.use(id, true); err != nil { // two finishes at once
		return ArchiveResult{}, err
	}
	defer done()
	l, err := c.conn()
	if err != nil {
		return ArchiveResult{}, err
	}
	for _, t := range s.order {
		o := s.disks[t]
		if err := o.conn.Flush(); err != nil {
			return ArchiveResult{}, fmt.Errorf("write disk %s: %w", t, err)
		}
		def := findDisk(s.xml, t)
		if def == nil {
			return ArchiveResult{}, invalidf("The definition has no disk %s.", t)
		}
		o.def(def)
	}
	doc, err := s.xml.Marshal()
	if err != nil {
		return ArchiveResult{}, err
	}
	giveUp := func(err error) (ArchiveResult, error) { // the disks are closed: nothing to go on with
		done()
		c.sessions.end(s, false)
		return ArchiveResult{}, err
	}
	for _, t := range s.order {
		_ = s.disks[t].conn.Close()
		if err := s.disks[t].stop(); err != nil {
			return giveUp(fmt.Errorf("write disk %s: %w", t, err))
		}
	}
	d, err := l.DomainDefineXMLFlags(doc, libvirt.DomainDefineValidate)
	if err != nil {
		return giveUp(classify(err))
	}
	if err := c.writeMeta(l, d, vmMeta{}); err != nil {
		c.log.Warn("metadata of a restored machine", "domain", s.info.Machine, "err", err)
	}
	done()
	c.sessions.end(s, true)
	c.log.Info("machine restored by a backup client", "domain", s.info.Machine, "client", s.info.Client)
	return ArchiveResult{UUID: formatUUID(d.UUID), Name: s.info.Machine, Notes: append([]string{}, s.notes...)}, nil
}

// EndSessions gives up every open session, when the daemon stops.
func (c *Client) EndSessions() {
	c.sessions.mu.Lock()
	var all []*session
	for _, s := range c.sessions.all {
		all = append(all, s)
	}
	c.sessions.mu.Unlock()
	for _, s := range all {
		c.sessions.end(s, false)
	}
}
