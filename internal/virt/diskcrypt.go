package virt

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/digitalocean/go-libvirt"
	"libvirt.org/go/libvirtxml"
)

// Encrypted machine disks: LUKS inside the image (qcow2 or raw), opened by QEMU. The disk names
// a libvirt secret by UUID; its value is never written to this host's disk by libvirt
// (ephemeral), but fetched from DiskKeys right before the machine starts and taken out of
// libvirt again when it is off. Passphrases reach qemu-img through a pipe, never an argument.

// DiskKeySource gives out the passphrases of encrypted disks (internal/diskkeys).
type DiskKeySource interface {
	DiskKey(ctx context.Context, id string) ([]byte, error)
	// DiskKeys has the earlier passphrases too, which older backups need.
	DiskKeys(ctx context.Context, id string) ([][]byte, error)
}

// DiskKeys is where the keys of encrypted disks come from; nil: none are encrypted.
var DiskKeys DiskKeySource

const diskSecretUsage = "virtomir/disk/"

// diskKeyID is the UUID of the secret that opens a disk; "" for a disk that is not encrypted.
func diskKeyID(d libvirtxml.DomainDisk) string {
	e := d.Encryption
	if e == nil && d.Source != nil {
		e = d.Source.Encryption
	}
	if e == nil {
		return ""
	}
	for _, s := range e.Secrets {
		if s.UUID != "" {
			return strings.ToLower(s.UUID)
		}
	}
	return "unknown"
}

func machineKeyIDs(x *libvirtxml.Domain) []string {
	var out []string
	if x.Devices != nil {
		for _, d := range x.Devices.Disks {
			if id := diskKeyID(d); id != "" && !slices.Contains(out, id) {
				out = append(out, id)
			}
		}
	}
	return out
}

func luks(keyID string) *libvirtxml.DomainDiskEncryption {
	return &libvirtxml.DomainDiskEncryption{Format: "luks", Secrets: []libvirtxml.DomainDiskSecret{{Type: "passphrase", UUID: keyID}}}
}

// refuseEncrypted is for operations that would write an encrypted disk out readable.
func refuseEncrypted(x *libvirtxml.Domain, what string) error {
	if len(machineKeyIDs(x)) == 0 {
		return nil
	}
	return refusedf("%s has encrypted disks, and %s would write them out unencrypted. That is not done.", x.Name, what)
}

// loadDiskKeys fetches the keys of a machine's disks and hands them to libvirt.
func (c *Client) loadDiskKeys(l *libvirt.Libvirt, x *libvirtxml.Domain) error {
	for _, d := range allDisks(x) {
		id := diskKeyID(d)
		if id == "" {
			continue
		}
		if _, err := parseUUID(id); err != nil || DiskKeys == nil {
			continue // encrypted by somebody else, with a secret of their own
		}
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		pass, err := DiskKeys.DiskKey(ctx, id)
		cancel()
		if err != nil {
			if ours, _ := l.SecretLookupByUUID(mustUUID(id)); ours.UsageID != "" && !strings.HasPrefix(ours.UsageID, diskSecretUsage) {
				continue // a secret somebody made with virsh
			}
			return refusedf("%s cannot start: disk %s is encrypted and its key is not available: %v. Nothing is lost; start it again when the key is there.", x.Name, targetOf(&d), err)
		}
		if err := putDiskSecret(l, id, keyThatOpens(d, id, pass)); err != nil {
			return err
		}
	}
	return nil
}

// keyThatOpens is pass, or the earlier passphrase of a key that opens the image: one that came
// back from elsewhere may be older than the last change of its key.
func keyThatOpens(d libvirtxml.DomainDisk, id string, pass []byte) []byte {
	if d.Source == nil || d.Source.File == nil || d.Source.File.File == "" {
		return pass
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	all, err := DiskKeys.DiskKeys(ctx, id)
	if err != nil || len(all) < 2 {
		return pass
	}
	for _, p := range all {
		if ok, err := (cryptImage{path: d.Source.File.File, format: diskFormat(d)}).opens(ctx, p); err == nil && ok {
			return p
		}
	}
	return pass
}

func mustUUID(s string) libvirt.UUID { u, _ := parseUUID(s); return u }

func allDisks(x *libvirtxml.Domain) []libvirtxml.DomainDisk {
	if x.Devices == nil {
		return nil
	}
	return x.Devices.Disks
}

func diskSecretXML(id string) (string, error) {
	s := libvirtxml.Secret{Ephemeral: "yes", Private: "yes", UUID: id, Description: "Key of an encrypted disk (VirtoMir)",
		Usage: &libvirtxml.SecretUsage{Type: "volume", Volume: diskSecretUsage + id}}
	return s.Marshal()
}

func putDiskSecret(l *libvirt.Libvirt, id string, pass []byte) error {
	doc, err := diskSecretXML(id)
	if err != nil {
		return err
	}
	sec, err := l.SecretDefineXML(doc, 0)
	if err != nil {
		return classify(err)
	}
	freshSecrets.Lock()
	freshSecrets.at[id] = time.Now()
	freshSecrets.Unlock()
	return classify(l.SecretSetValue(sec, pass, 0))
}

// freshSecrets are keys handed to libvirt lately: their machine may still be starting, or on its
// way here.
var freshSecrets = struct {
	sync.Mutex
	at map[string]time.Time
}{at: map[string]time.Time{}}

func isFresh(id string) bool {
	freshSecrets.Lock()
	defer freshSecrets.Unlock()
	return time.Since(freshSecrets.at[id]) < 30*time.Minute
}

// LoadDiskKeys gives libvirt the keys of a machine's disks: before it starts.
func (c *Client) LoadDiskKeys(uuid string) error {
	l, d, err := c.lookup(uuid)
	if err != nil {
		return err
	}
	x, err := c.parseDomain(l, d, true)
	if err != nil {
		return err
	}
	return c.loadDiskKeys(l, x)
}

// LoadDiskKey gives libvirt one key, for a machine that is about to arrive here.
func (c *Client) LoadDiskKey(ctx context.Context, id string) error {
	if DiskKeys == nil {
		return refusedf("Disk keys are not set up on this host.")
	}
	l, err := c.conn()
	if err != nil {
		return err
	}
	pass, err := DiskKeys.DiskKey(ctx, id)
	if err != nil {
		return err
	}
	return putDiskSecret(l, id, pass)
}

// DropIdleDiskKeys takes the keys of machines that are off out of libvirt.
func (c *Client) DropIdleDiskKeys(keep map[string]bool) error {
	l, err := c.conn()
	if err != nil {
		return err
	}
	secrets, _, err := l.ConnectListAllSecrets(1, 0)
	if err != nil {
		return classify(err)
	}
	for _, s := range secrets {
		if id, ours := strings.CutPrefix(s.UsageID, diskSecretUsage); ours && !keep[id] && !isFresh(id) {
			if err := l.SecretUndefine(s); err != nil {
				c.log.Warn("take an unused disk key out of libvirt", "key", id, "err", err)
			}
		}
	}
	return nil
}

// DiskPlace is where a machine's disk is and how it is kept.
type DiskPlace struct {
	Machine       string      `json:"machine"` // UUID
	Name          string      `json:"name"`
	Running       bool        `json:"running"`
	Target        string      `json:"target"`
	Path          string      `json:"path"`
	Pool          string      `json:"pool"` // "" when it is in none
	Format        string      `json:"format"`
	KeyID         string      `json:"keyId,omitempty"`
	CapacityBytes uint64      `json:"capacityBytes"`
	IoTune        *DiskIoTune `json:"iotune,omitempty"`
}

// DiskPlaces lists the writable disks of all virtual machines here.
func (c *Client) DiskPlaces() ([]DiskPlace, error) {
	l, err := c.conn()
	if err != nil {
		return nil, err
	}
	doms, _, err := l.ConnectListAllDomains(1, libvirt.ConnectListDomainsActive|libvirt.ConnectListDomainsInactive)
	if err != nil {
		return nil, classify(err)
	}
	out := []DiskPlace{}
	for _, d := range doms {
		sum, err := summary(l, d)
		if err != nil {
			continue
		}
		on := isOn(sum.State) || sum.State == StatePaused
		x, err := c.parseDomain(l, d, !on)
		if err != nil {
			continue
		}
		for _, disk := range backupDisks(x) {
			p := DiskPlace{Machine: formatUUID(d.UUID), Name: d.Name, Running: on, Target: disk.Target.Dev, Format: diskFormat(disk), KeyID: diskKeyID(disk)}
			p.Path, _ = diskSource(disk.Source)
			var vol libvirt.StorageVol
			verr := errors.New("no volume")
			if v := disk.Source.Volume; v != nil {
				p.Pool = v.Pool
				if sp, err := l.StoragePoolLookupByName(v.Pool); err == nil {
					vol, verr = l.StorageVolLookupByName(sp, v.Volume)
				}
			} else if strings.HasPrefix(p.Path, "/") {
				if vol, verr = l.StorageVolLookupByPath(p.Path); verr == nil {
					p.Pool = vol.Pool
				}
			}
			if verr == nil {
				_, p.CapacityBytes, _, _ = l.StorageVolGetInfo(vol)
			}
			if t := disk.IOTune; t != nil {
				p.IoTune = &DiskIoTune{TotalBytesSec: t.TotalBytesSec, ReadBytesSec: t.ReadBytesSec, WriteBytesSec: t.WriteBytesSec, TotalIopsSec: t.TotalIopsSec,
					ReadIopsSec: t.ReadIopsSec, WriteIopsSec: t.WriteIopsSec, TotalBytesSecMax: t.TotalBytesSecMax, TotalIopsSecMax: t.TotalIopsSecMax}
			}
			out = append(out, p)
		}
	}
	return out, nil
}

// SetDiskQoSLive limits a running machine's disk until it is switched off; its definition
// keeps its own limits.
func (c *Client) SetDiskQoSLive(uuid, target string, q DiskIoTune) error {
	l, d, err := c.lookup(uuid)
	if err != nil {
		return err
	}
	p := func(field string, v uint64) libvirt.TypedParam {
		return libvirt.TypedParam{Field: field, Value: *libvirt.NewTypedParamValueUllong(v)}
	}
	return classify(l.DomainSetBlockIOTune(d, target, []libvirt.TypedParam{
		p("total_bytes_sec", q.TotalBytesSec), p("read_bytes_sec", q.ReadBytesSec), p("write_bytes_sec", q.WriteBytesSec),
		p("total_iops_sec", q.TotalIopsSec), p("read_iops_sec", q.ReadIopsSec), p("write_iops_sec", q.WriteIopsSec),
		p("total_bytes_sec_max", q.TotalBytesSecMax), p("total_iops_sec_max", q.TotalIopsSecMax),
	}, uint32(libvirt.DomainAffectLive)))
}

// cryptImage is an image and the passphrase that opens it (nil: not encrypted).
type cryptImage struct {
	path, format string // qcow2 or raw
	pass         []byte
}

// opts names the image for qemu-img --image-opts; secret is the ID of its passphrase.
func (i cryptImage) opts(secret string) string {
	file := ",file.driver=file,file.filename=" + strings.ReplaceAll(i.path, ",", ",,")
	if strings.HasPrefix(i.path, "/dev/") {
		file = strings.Replace(file, "file.driver=file", "file.driver=host_device", 1)
	}
	switch {
	case i.pass == nil:
		return "driver=" + i.format + file
	case i.format == "raw":
		return "driver=luks,key-secret=" + secret + file
	}
	return "driver=qcow2,encrypt.key-secret=" + secret + file
}

// qemuImgSecret runs a qemu-img subcommand; the passphrases become the secrets s0, s1, …
func qemuImgSecret(ctx context.Context, passes [][]byte, sub string, args ...string) error {
	full := []string{sub}
	var files []*os.File
	defer func() {
		for _, f := range files {
			f.Close()
		}
	}()
	for i, p := range passes {
		if p == nil {
			continue
		}
		r, w, err := os.Pipe()
		if err != nil {
			return err
		}
		files = append(files, r)
		_, err = w.Write(p) // far below a pipe's buffer
		w.Close()
		if err != nil {
			return err
		}
		full = append(full, "--object", fmt.Sprintf("secret,id=s%d,file=/dev/fd/%d", i, 2+len(files)))
	}
	cmd := exec.CommandContext(ctx, "qemu-img", append(full, args...)...)
	cmd.ExtraFiles = files
	if out, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("qemu-img %s: %v: %s", sub, err, strings.TrimSpace(lastLines(string(out), 2)))
	}
	return nil
}

// The passphrases have 256 random bits, so a short key derivation (iter-time, ms) is enough.

// convertCrypt copies an image into a new one, encrypting or decrypting it on the way.
func convertCrypt(ctx context.Context, src, dst cryptImage) error {
	args := []string{"--image-opts"}
	switch {
	case dst.pass == nil:
		args = append(args, "-O", dst.format)
	case dst.format == "raw":
		args = append(args, "-O", "luks", "-o", "key-secret=s1,iter-time=200")
	default:
		args = append(args, "-O", "qcow2", "-o", "encrypt.format=luks,encrypt.key-secret=s1,encrypt.iter-time=200")
	}
	// The new file is closed to others from its first byte.
	f, err := os.OpenFile(dst.path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	f.Close()
	return qemuImgSecret(ctx, [][]byte{src.pass, dst.pass}, "convert", append(args, src.opts("s0"), dst.path)...)
}

// sameContents compares what two images hold.
func sameContents(ctx context.Context, a, b cryptImage) error {
	return qemuImgSecret(ctx, [][]byte{a.pass, b.pass}, "compare", "--image-opts", a.opts("s0"), b.opts("s1"))
}

// opens tells whether a passphrase opens an image.
func (i cryptImage) opens(ctx context.Context, pass []byte) (bool, error) {
	dir, err := os.MkdirTemp("", "virtomir-key-")
	if err != nil {
		return false, err
	}
	defer os.RemoveAll(dir)
	i.pass = pass
	err = qemuImgSecret(ctx, [][]byte{pass}, "dd", "--image-opts", "-O", "raw", "bs=512", "count=1", "if="+i.opts("s0"), "of="+filepath.Join(dir, "x"))
	if err != nil && strings.Contains(err.Error(), "Invalid password") {
		return false, nil
	}
	return err == nil, err
}

// rekeyImage puts next into the LUKS header and takes old out of it. It can run again after it
// was interrupted: old is only taken out when next is proven to open the image.
func rekeyImage(ctx context.Context, img cryptImage, old, next []byte) error {
	prefix := "encrypt."
	if img.format == "raw" {
		prefix = ""
	}
	hasNext, err := img.opens(ctx, next)
	if err != nil {
		return err
	}
	if !hasNext {
		img.pass = old
		if err := qemuImgSecret(ctx, [][]byte{old, next}, "amend", "-o", prefix+"state=active,"+prefix+"new-secret=s1,"+prefix+"iter-time=200", "--image-opts", img.opts("s0")); err != nil {
			return err
		}
		if ok, err := img.opens(ctx, next); err != nil || !ok {
			return errors.Join(errors.New("the new key does not open the disk; the old one still does"), err)
		}
	}
	if bytes.Equal(old, next) { // taking it out would leave nothing that opens the disk
		return nil
	}
	hasOld, err := img.opens(ctx, old)
	if err != nil || !hasOld {
		return err
	}
	img.pass = next
	return qemuImgSecret(ctx, [][]byte{next, old}, "amend", "-o", prefix+"state=inactive,"+prefix+"old-secret=s1", "--image-opts", img.opts("s0"))
}

// OldDisk is the image a disk had before it was encrypted or decrypted; it is kept.
type OldDisk struct {
	Path   string `json:"path"`
	Format string `json:"format"`
	KeyID  string `json:"keyId,omitempty"`
	New    string `json:"new"` // what took its place
}

// offDisk finds a disk of a machine that is off and has nothing that would break when the
// image changes underneath.
func (c *Client) offDisk(l *libvirt.Libvirt, d libvirt.Domain, target string) (*libvirtxml.Domain, *libvirtxml.DomainDisk, error) {
	sum, err := summary(l, d)
	if err != nil {
		return nil, nil, classify(err)
	}
	if sum.State != StateShutoff {
		return nil, nil, refusedf("Shut %s down first: its disk is only changed while the machine is off.", d.Name)
	}
	if n, err := l.DomainHasManagedSaveImage(d, 0); err == nil && n > 0 {
		return nil, nil, refusedf("%s is suspended to disk. Start it and shut it down first.", d.Name)
	}
	if n, err := l.DomainSnapshotNum(d, 0); err != nil || n > 0 {
		return nil, nil, refusedf("%s has snapshots. Delete them first: they would not survive the change.", d.Name)
	}
	if clones := c.linkedClones(l, formatUUID(d.UUID)); len(clones) > 0 {
		return nil, nil, refusedf("%s is the template of linked clones (%s); they read its disk.", d.Name, joinNames(clones))
	}
	raw, err := l.DomainGetXMLDesc(d, libvirt.DomainXMLInactive|libvirt.DomainXMLSecure)
	if err != nil {
		return nil, nil, classify(err)
	}
	var x libvirtxml.Domain
	if err := x.Unmarshal(raw); err != nil {
		return nil, nil, err
	}
	disk := findDisk(&x, target)
	if disk == nil {
		return nil, nil, fmt.Errorf("%w: no disk %s", ErrNotFound, target)
	}
	if disk.Shareable != nil || disk.ReadOnly != nil || orDefault(disk.Device, "disk") != "disk" {
		return nil, nil, refusedf("%s is shared, read-only or no disk.", target)
	}
	if disk.Source == nil || disk.Source.File == nil || disk.Source.File.File == "" {
		return nil, nil, refusedf("%s is not an image file. Only disks in directory, file system and NFS pools can be encrypted; move it to one first.", target)
	}
	if f := diskFormat(*disk); f != "qcow2" && f != "raw" {
		return nil, nil, refusedf("%s is a %s image; only qcow2 and raw can be encrypted.", target, f)
	}
	return &x, disk, nil
}

func (c *Client) define(l *libvirt.Libvirt, x *libvirtxml.Domain) error {
	doc, err := x.Marshal()
	if err != nil {
		return err
	}
	_, err = l.DomainDefineXMLFlags(doc, libvirt.DomainDefineValidate)
	return classify(err)
}

// CryptDisk rewrites the disk of a machine that is off as an encrypted image (keyID "" makes a
// readable one again) into pool ("" is the same folder), compares both, and points the machine at the new
// one. The old image stays where it is: RestoreDiskImage goes back to it.
func (c *Client) CryptDisk(ctx context.Context, uuid, target, pool, keyID string, report func(string)) (OldDisk, error) {
	if DiskKeys == nil {
		return OldDisk{}, refusedf("Disk keys are not set up on this host.")
	}
	l, d, err := c.lookup(uuid)
	if err != nil {
		return OldDisk{}, err
	}
	release, err := c.leases.take("disk encryption", true, machineKey(formatUUID(d.UUID)))
	if err != nil {
		return OldDisk{}, err
	}
	defer release()
	x, disk, err := c.offDisk(l, d, target)
	if err != nil {
		return OldDisk{}, err
	}
	src := cryptImage{path: disk.Source.File.File, format: diskFormat(*disk)}
	old := OldDisk{Path: src.path, Format: src.format, KeyID: diskKeyID(*disk)}
	if old.KeyID == keyID {
		return OldDisk{}, refusedf("Disk %s is like that already.", target)
	}
	if old.KeyID != "" {
		if src.pass, err = DiskKeys.DiskKey(ctx, old.KeyID); err != nil {
			return OldDisk{}, err
		}
	}
	dst := cryptImage{format: "qcow2"}
	word := "plain"
	if keyID != "" {
		word = "luks"
		if dst.pass, err = DiskKeys.DiskKey(ctx, keyID); err != nil {
			return OldDisk{}, err
		}
	}
	chain, err := checkedImage(ctx, src.path, map[bool]string{true: "luks", false: src.format}[src.pass != nil && src.format == "raw"], true)
	if err != nil {
		return OldDisk{}, err
	}
	dir := path.Dir(src.path)
	if pool != "" {
		if dir, err = c.filePoolPath(l, pool); err != nil {
			return OldDisk{}, err
		}
	}
	var need uint64
	for _, i := range chain {
		need += i.ActualSize
	}
	if free, _, ok := diskSpace(dir); ok && free < need+(256<<20) {
		return OldDisk{}, refusedf("The new image needs about %s next to the old one, and only %s are free there.", humanBytes(need), humanBytes(free))
	}
	dst.path = path.Join(dir, fmt.Sprintf("%s-%s-%s-%s.qcow2", d.Name, target, word, time.Now().UTC().Format("20060102150405")))
	defer inFlight.add(dst.path)()
	report("Writing the new image of " + target + "…")
	err = convertCrypt(ctx, src, dst)
	if err == nil {
		report("Comparing it with the old one…")
		err = sameContents(ctx, src, dst)
	}
	if err == nil {
		if sum, serr := summary(l, d); serr != nil || sum.State != StateShutoff {
			err = refusedf("%s was started meanwhile, so the new image was thrown away. Try again.", d.Name)
		}
	}
	if err == nil {
		setDiskImage(disk, dst.path)
		disk.Encryption = nil
		if keyID != "" {
			disk.Source.Encryption = luks(keyID)
		}
		err = c.define(l, x)
	}
	if err != nil {
		_ = os.Remove(dst.path)
		return OldDisk{}, err
	}
	refreshPoolOf(l, src.path)
	if pool != "" {
		c.refreshPool(l, pool)
	}
	old.New = dst.path
	c.log.Info("disk rewritten", "domain", d.Name, "target", target, "as", word, "image", dst.path, "kept", src.path)
	return old, nil
}

// RestoreDiskImage points a machine that is off back at the image a disk had before. What was
// written since is only in the newer image, which stays too.
func (c *Client) RestoreDiskImage(uuid, target string, old OldDisk) error {
	l, d, err := c.lookup(uuid)
	if err != nil {
		return err
	}
	release, err := c.leases.take("disk encryption", true, machineKey(formatUUID(d.UUID)))
	if err != nil {
		return err
	}
	defer release()
	x, disk, err := c.offDisk(l, d, target)
	if err != nil {
		return err
	}
	if disk.Source.File.File != old.New {
		return refusedf("Disk %s has another image by now.", target)
	}
	if _, err := os.Stat(old.Path); err != nil {
		return refusedf("The earlier image is gone: %v", err)
	}
	setDiskImage(disk, old.Path)
	disk.Driver.Type, disk.Encryption = old.Format, nil
	if old.KeyID != "" {
		disk.Source.Encryption = luks(old.KeyID)
	}
	return c.define(l, x)
}

// RemoveOldImage deletes an image no machine uses.
func (c *Client) RemoveOldImage(file string) error {
	l, err := c.conn()
	if err != nil {
		return err
	}
	if _, err := os.Stat(file); errors.Is(err, os.ErrNotExist) {
		return nil
	}
	refreshPoolOf(l, file)
	vol, err := l.StorageVolLookupByPath(file)
	if err != nil {
		return refusedf("%s is in no storage pool, so VirtoMir does not delete it.", file)
	}
	if err := c.checkVolumeUnused(l, vol, file, file); err != nil {
		return err
	}
	return classify(deleteVol(l, vol))
}

// RekeyDisk changes the passphrase in the LUKS header of a machine that is off. It can be run
// again after it was interrupted. touched: the disk may have been written to, also when it failed.
func (c *Client) RekeyDisk(ctx context.Context, uuid, target string, old, next []byte) (touched bool, err error) {
	l, d, err := c.lookup(uuid)
	if err != nil {
		return false, err
	}
	release, err := c.leases.take("key change", true, machineKey(formatUUID(d.UUID)))
	if err != nil {
		return false, err
	}
	defer release()
	_, disk, err := c.offDisk(l, d, target)
	if err != nil {
		return false, err
	}
	if diskKeyID(*disk) == "" {
		return false, refusedf("Disk %s is not encrypted.", target)
	}
	old = keyThatOpens(*disk, diskKeyID(*disk), old)
	return true, rekeyImage(ctx, cryptImage{path: disk.Source.File.File, format: diskFormat(*disk)}, old, next)
}

// BackupKeys names the keys a backup needs, from the definition kept with it.
func (c *Client) BackupKeys(dir BackupDir, id string) ([]string, error) {
	_, folder, err := c.locateBackup(dir, id)
	if err != nil {
		return nil, err
	}
	raw, err := os.ReadFile(filepath.Join(folder, "domain.xml"))
	if err != nil {
		return nil, err
	}
	var x libvirtxml.Domain
	if err := x.Unmarshal(string(raw)); err != nil {
		return nil, err
	}
	return machineKeyIDs(&x), nil
}

// copyCrypt copies an encrypted disk for a backup or out of one: the copy is encrypted with the
// same key's current passphrase. The source may still have an earlier one.
func copyCrypt(ctx context.Context, src, format, dst, keyID string) error {
	if DiskKeys == nil {
		return refusedf("The disk is encrypted, and disk keys are not set up on this host.")
	}
	all, err := DiskKeys.DiskKeys(ctx, keyID)
	if err != nil {
		return refusedf("The disk is encrypted and its key is not available: %v", err)
	}
	from := cryptImage{path: src, format: format}
	for _, p := range all {
		ok, err := from.opens(ctx, p)
		if err != nil {
			return err
		}
		if ok {
			from.pass = p
			return convertCrypt(ctx, from, cryptImage{path: dst, format: "qcow2", pass: all[0]})
		}
	}
	return refusedf("None of the known keys opens %s.", filepath.Base(src))
}

// ownDiskKey is the key of a disk VirtoMir encrypted, "" for a readable disk and for one that
// was encrypted with a libvirt secret somebody made themselves.
func (c *Client) ownDiskKey(l *libvirt.Libvirt, d libvirtxml.DomainDisk) string {
	id := diskKeyID(d)
	u, err := parseUUID(id)
	if id == "" || err != nil {
		return ""
	}
	if s, err := l.SecretLookupByUUID(u); err == nil && !strings.HasPrefix(s.UsageID, diskSecretUsage) {
		return ""
	}
	return id
}

// backupCheck checks an encrypted backup file. While its key is away the recorded checksum has
// to do: a backup is not damaged because a key service is down.
func backupCheck(keyID, sum string) func(ctx context.Context, path string) error {
	return func(ctx context.Context, path string) error {
		if sum != "" {
			if DiskKeys == nil {
				return nil
			}
			if _, err := DiskKeys.DiskKeys(ctx, keyID); err != nil {
				return nil
			}
		}
		return cryptCheck(keyID)(ctx, path)
	}
}

// cryptCheck is qemu-img check for an encrypted backup file.
func cryptCheck(keyID string) func(ctx context.Context, path string) error {
	return func(ctx context.Context, path string) error {
		if DiskKeys == nil {
			return refusedf("Disk keys are not set up on this host.")
		}
		all, err := DiskKeys.DiskKeys(ctx, keyID)
		if err != nil {
			return err
		}
		var last error
		for _, p := range all {
			i := cryptImage{path: path, format: "qcow2", pass: p}
			if last = qemuImgSecret(ctx, [][]byte{p}, "check", "--image-opts", i.opts("s0")); last == nil {
				return nil
			}
		}
		return last
	}
}

// encryptionXML is the <encryption> of a live backup's target or a live copy ("" for no key).
func encryptionXML(keyID string) string {
	if keyID == "" {
		return ""
	}
	return "<encryption format='luks'><secret type='passphrase' uuid='" + xmlEscape(keyID) + "'/></encryption>"
}
