package imports

// AWS: EC2 for the inventory, and the EBS direct APIs for the blocks of a snapshot, in both
// directions. So it takes no S3 bucket and no service role, only an access key that may do
// what docs/clouds.md lists.

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"encoding/xml"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"golang.org/x/sync/errgroup"

	"github.com/onurbaydas/virtomir/internal/s3"
	"github.com/onurbaydas/virtomir/internal/virt"
)

type awsCloud struct {
	sign   *s3.Client
	http   *http.Client
	domain string
	sizes  map[string]int64 // volume → bytes
}

func newAWS(c Cloud) *awsCloud {
	domain := "amazonaws.com"
	if strings.HasPrefix(c.Region, "cn-") {
		domain = "amazonaws.com.cn"
	}
	return &awsCloud{sign: &s3.Client{Region: c.Region, AccessKey: c.ID, SecretKey: strings.TrimSpace(c.Secret)}, http: cloudHTTP(), domain: domain}
}

func (a *awsCloud) close() { a.http.CloseIdleConnections() }

func (a *awsCloud) host(service string) string {
	return "https://" + service + "." + a.sign.Region + "." + a.domain
}

// ec2 calls one action; its answer is XML.
func (a *awsCloud) ec2(ctx context.Context, action string, params url.Values, into any) error {
	form := url.Values{"Action": {action}, "Version": {"2016-11-15"}}
	for k, v := range params {
		form[k] = v
	}
	body := form.Encode()
	return retry(ctx, func() error {
		ctx, cancel := context.WithTimeout(ctx, time.Minute)
		defer cancel()
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, a.host("ec2")+"/", strings.NewReader(body))
		if err != nil {
			return err
		}
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded; charset=utf-8")
		sum := sha256.Sum256([]byte(body))
		a.sign.Sign(req, "ec2", fmt.Sprintf("%x", sum))
		res, err := a.http.Do(req)
		if err != nil {
			return cleanHTTP(err, "AWS")
		}
		defer res.Body.Close()
		raw, err := io.ReadAll(io.LimitReader(res.Body, 64<<20))
		if err != nil {
			return sourcef("AWS broke off: %v", err)
		}
		if res.StatusCode != http.StatusOK {
			var e struct {
				Code    string `xml:"Errors>Error>Code"`
				Message string `xml:"Errors>Error>Message"`
			}
			_ = xml.Unmarshal(raw, &e)
			status := res.StatusCode
			if e.Code == "RequestLimitExceeded" {
				status = http.StatusTooManyRequests
			}
			return &answerError{status, fmt.Sprintf("AWS %s: %s %s", action, e.Code, e.Message)}
		}
		if into == nil {
			return nil
		}
		if err := xml.Unmarshal(raw, into); err != nil {
			return sourcef("The answer of AWS to %s cannot be read: %v", action, err)
		}
		return nil
	})
}

// ebs sends one request of the EBS direct APIs.
func (a *awsCloud) ebs(ctx context.Context, method, path string, q url.Values, head http.Header, body []byte) (*http.Response, error) {
	address := a.host("ebs") + path
	if len(q) > 0 {
		address += "?" + q.Encode()
	}
	req, err := http.NewRequestWithContext(ctx, method, address, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	for k, v := range head {
		req.Header[k] = v
	}
	hash := fmt.Sprintf("%x", sha256.Sum256(body))
	if method == http.MethodPut {
		hash = "UNSIGNED-PAYLOAD" // the block has a checksum of its own
		req.Header.Set("X-Amz-Content-Sha256", hash)
	}
	a.sign.Sign(req, "ebs", hash)
	res, err := a.http.Do(req)
	if err != nil {
		return nil, cleanHTTP(err, "AWS")
	}
	if res.StatusCode >= 300 {
		defer res.Body.Close()
		raw, _ := io.ReadAll(io.LimitReader(res.Body, 64<<10))
		status := res.StatusCode
		if strings.Contains(res.Header.Get("X-Amzn-Errortype")+string(raw), "Throttl") {
			status = http.StatusTooManyRequests
		}
		return nil, &answerError{status, "AWS EBS: " + plain(raw)}
	}
	return res, nil
}

type ec2Volume struct {
	Device string `xml:"deviceName"`
	Volume string `xml:"ebs>volumeId"`
}

type ec2Instance struct {
	ID       string      `xml:"instanceId"`
	State    string      `xml:"instanceState>name"`
	Type     string      `xml:"instanceType"`
	Arch     string      `xml:"architecture"`
	Platform string      `xml:"platform"`
	Details  string      `xml:"platformDetails"`
	Boot     string      `xml:"currentInstanceBootMode"`
	TPM      string      `xml:"tpmSupport"`
	Root     string      `xml:"rootDeviceName"`
	Zone     string      `xml:"placement>availabilityZone"`
	Cores    int         `xml:"cpuOptions>coreCount"`
	Threads  int         `xml:"cpuOptions>threadsPerCore"`
	Volumes  []ec2Volume `xml:"blockDeviceMapping>item"`
	NICs     []struct {
		MAC    string `xml:"macAddress"`
		Subnet string `xml:"subnetId"`
	} `xml:"networkInterfaceSet>item"`
	Tags []struct {
		Key   string `xml:"key"`
		Value string `xml:"value"`
	} `xml:"tagSet>item"`
}

func (a *awsCloud) list(ctx context.Context) ([]Machine, error) {
	var all []ec2Instance
	for next := ""; ; {
		q := url.Values{"MaxResults": {"500"}}
		if next != "" {
			q.Set("NextToken", next)
		}
		var got struct {
			Next      string        `xml:"nextToken"`
			Instances []ec2Instance `xml:"reservationSet>item>instancesSet>item"`
		}
		if err := a.ec2(ctx, "DescribeInstances", q, &got); err != nil {
			return nil, err
		}
		all = append(all, got.Instances...)
		if next = got.Next; next == "" {
			break
		}
	}
	a.sizes = map[string]int64{}
	for next := ""; ; {
		q := url.Values{"MaxResults": {"500"}}
		if next != "" {
			q.Set("NextToken", next)
		}
		var got struct {
			Next    string `xml:"nextToken"`
			Volumes []struct {
				ID  string `xml:"volumeId"`
				GiB int64  `xml:"size"`
			} `xml:"volumeSet>item"`
		}
		if err := a.ec2(ctx, "DescribeVolumes", q, &got); err != nil {
			return nil, err
		}
		for _, v := range got.Volumes {
			a.sizes[v.ID] = v.GiB << 30
		}
		if next = got.Next; next == "" {
			break
		}
	}
	memory := map[string]uint64{}
	var types []string
	for _, i := range all {
		if !slices.Contains(types, i.Type) {
			types = append(types, i.Type)
		}
	}
	for some := range slices.Chunk(types, 100) {
		q := url.Values{}
		for n, t := range some {
			q.Set("InstanceType."+strconv.Itoa(n+1), t)
		}
		var got struct {
			Types []struct {
				Name string `xml:"instanceType"`
				MiB  uint64 `xml:"memoryInfo>sizeInMiB"`
			} `xml:"instanceTypeSet>item"`
		}
		if err := a.ec2(ctx, "DescribeInstanceTypes", q, &got); err != nil {
			return nil, err
		}
		for _, t := range got.Types {
			memory[t.Name] = t.MiB
		}
	}
	return ec2Machines(all, a.sizes, memory), nil
}

func ec2Machines(all []ec2Instance, sizes map[string]int64, memory map[string]uint64) []Machine {
	var ms []Machine
	for _, i := range all {
		if i.State == "terminated" || i.State == "shutting-down" {
			continue
		}
		m := Machine{ID: i.ID, Name: i.ID, Host: i.Zone, State: map[string]string{"stopped": "off", "running": "running"}[i.State], OS: "linux",
			VCPUs: max(1, i.Cores*max(1, i.Threads)), MemoryMiB: max(1024, memory[i.Type]), UEFI: i.Boot == "uefi", TPM: i.TPM == "v2.0"}
		if m.State == "" {
			m.State = "other"
		}
		if i.Platform == "windows" || strings.Contains(i.Details, "Windows") {
			m.OS = "windows"
			m.Notes = append(m.Notes, "Its licence belongs to AWS, and it activates against a server there: it needs a licence of yours here.")
		}
		for _, t := range i.Tags {
			if t.Key == "Name" && t.Value != "" {
				m.Name = t.Value
			}
		}
		switch i.Arch {
		case "arm64":
			m.Blocked = wrongArch("aarch64")
			m.UEFI = true
		case "x86_64", "i386":
			m.Blocked = wrongArch("x86_64")
		default:
			m.Blocked = "It is a machine for " + i.Arch + "."
		}
		slices.SortStableFunc(i.Volumes, func(a, b ec2Volume) int {
			if (a.Device == i.Root) != (b.Device == i.Root) {
				if a.Device == i.Root {
					return -1
				}
				return 1
			}
			return strings.Compare(a.Device, b.Device)
		})
		for _, v := range i.Volumes {
			m.Disks = append(m.Disks, Disk{Name: v.Device, CapacityBytes: uint64(sizes[v.Volume]), ref: v.Volume, bus: "sata"})
		}
		for _, n := range i.NICs {
			m.NICs = append(m.NICs, NIC{Network: n.Subnet, MAC: macFrom(n.MAC)})
		}
		desktopNotes(&m)
		ms = append(ms, m)
	}
	return ms
}

const ebsBlock = 512 << 10

func (a *awsCloud) snapshotDone(ctx context.Context, id, what string) error {
	return wait(ctx, what, 24*time.Hour, func() (bool, error) {
		var got struct {
			Status string `xml:"snapshotSet>item>status"`
			Why    string `xml:"snapshotSet>item>statusMessage"`
		}
		if err := a.ec2(ctx, "DescribeSnapshots", url.Values{"SnapshotId.1": {id}}, &got); err != nil {
			return false, err
		}
		if got.Status == "error" {
			return false, sourcef("%s failed: %s", what, got.Why)
		}
		return got.Status == "completed", nil
	})
}

func (a *awsCloud) dropSnapshot(ctx context.Context, id string) {
	tidy(ctx, func(ctx context.Context) {
		_ = a.ec2(ctx, "DeleteSnapshot", url.Values{"SnapshotId": {id}}, nil)
	})
}

func (a *awsCloud) fetch(ctx context.Context, ref, dir string, report func(string)) (virt.ImportSource, error) {
	size := a.sizes[ref]
	if size <= 0 {
		return virt.ImportSource{}, sourcef("AWS does not say how large the volume %s is.", ref)
	}
	var snap struct {
		ID string `xml:"snapshotId"`
	}
	if err := a.ec2(ctx, "CreateSnapshot", url.Values{"VolumeId": {ref}, "Description": {"Made by VirtoMir to copy a machine; it is deleted afterwards."}}, &snap); err != nil {
		return virt.ImportSource{}, err
	}
	defer a.dropSnapshot(ctx, snap.ID)
	report("AWS makes a snapshot")
	if err := a.snapshotDone(ctx, snap.ID, "The snapshot"); err != nil {
		return virt.ImportSource{}, err
	}
	file := filepath.Join(dir, "disk.raw")
	f, err := os.OpenFile(file, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return virt.ImportSource{}, err
	}
	err = a.download(ctx, snap.ID, f, size, progress("From AWS", size, report))
	if err == nil {
		err = f.Truncate(size)
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		_ = os.Remove(file)
		return virt.ImportSource{}, err
	}
	return virt.ImportSource{Path: file, Format: "raw", Done: func() { _ = os.Remove(file) }}, nil
}

func (a *awsCloud) download(ctx context.Context, snapshot string, f *os.File, size int64, done func(int64)) error {
	for next := ""; ; {
		q := url.Values{"maxResults": {"1000"}}
		if next != "" {
			q.Set("pageToken", next)
		}
		var page struct {
			Blocks []struct {
				Index int64  `json:"BlockIndex"`
				Token string `json:"BlockToken"`
			}
			NextToken string
			BlockSize int64
		}
		err := retry(ctx, func() error {
			res, err := a.ebs(ctx, http.MethodGet, "/snapshots/"+snapshot+"/blocks", q, nil, nil)
			if err != nil {
				return err
			}
			defer res.Body.Close()
			return json.NewDecoder(io.LimitReader(res.Body, 64<<20)).Decode(&page)
		})
		if err != nil {
			return err
		}
		if len(page.Blocks) > 0 && page.BlockSize != ebsBlock {
			return sourcef("AWS uses blocks of %d bytes, which this version does not know.", page.BlockSize)
		}
		g, ctx := errgroup.WithContext(ctx)
		g.SetLimit(16)
		for _, b := range page.Blocks {
			if b.Index < 0 || b.Index*ebsBlock >= size {
				return sourcef("AWS lists a block behind the end of the volume.")
			}
			g.Go(func() error {
				return retry(ctx, func() error {
					res, err := a.ebs(ctx, http.MethodGet, fmt.Sprintf("/snapshots/%s/blocks/%d", snapshot, b.Index), url.Values{"blockToken": {b.Token}}, nil, nil)
					if err != nil {
						return err
					}
					defer res.Body.Close()
					buf := make([]byte, ebsBlock)
					if _, err := io.ReadFull(res.Body, buf); err != nil {
						return &answerError{http.StatusServiceUnavailable, "AWS broke off a block: " + err.Error()}
					}
					if sum := sha256.Sum256(buf); res.Header.Get("X-Amz-Checksum") != base64.StdEncoding.EncodeToString(sum[:]) {
						return &answerError{http.StatusServiceUnavailable, "A block from AWS arrived damaged."}
					}
					if allZero(buf) {
						return nil
					}
					_, err = f.WriteAt(buf[:min(ebsBlock, size-b.Index*ebsBlock)], b.Index*ebsBlock)
					return err
				})
			})
		}
		if err := g.Wait(); err != nil {
			return err
		}
		if n := len(page.Blocks); n > 0 {
			done(page.Blocks[n-1].Index * ebsBlock)
		}
		if next = page.NextToken; next == "" {
			return nil
		}
	}
}

func (a *awsCloud) export(ctx context.Context, m Outgoing, before map[string]*Known, report func(string)) (Made, error) {
	if m.Arch != "x86_64" && m.Arch != "aarch64" {
		return Made{}, invalidf("AWS has no machines for %s.", m.Arch)
	}
	name := cloudName(m.Name)
	var snaps []string
	known := map[string]*Known{}
	drop := func() {
		for _, s := range snaps {
			a.dropSnapshot(ctx, s)
		}
	}
	for i, d := range m.Disks {
		say := progress(fmt.Sprintf("Disk %d of %d to AWS", i+1, len(m.Disks)), dataBytes(d.Data), report)
		old := before[d.Name]
		if old != nil && old.GiB > gib(d.Size) {
			old = nil
		}
		id, now, err := a.upload(ctx, name, d, old, say)
		if err != nil && old != nil && ctx.Err() == nil { // the last copy is gone there: send everything
			if id != "" {
				a.dropSnapshot(ctx, id)
			}
			id, now, err = a.upload(ctx, name+"-all", d, nil, say)
		}
		known[d.Name] = now
		if id != "" {
			snaps = append(snaps, id)
		}
		if err == nil {
			report("AWS finishes the snapshot")
			err = a.snapshotDone(ctx, id, "The snapshot")
		}
		if err != nil {
			drop()
			return Made{}, err
		}
	}
	arch := map[string]string{"aarch64": "arm64"}[m.Arch]
	if arch == "" {
		arch = m.Arch
	}
	boot := "legacy-bios"
	if m.UEFI || arch == "arm64" {
		boot = "uefi"
	}
	q := url.Values{"Name": {name}, "Description": {"From VirtoMir"}, "Architecture": {arch}, "VirtualizationType": {"hvm"}, "EnaSupport": {"true"}, "BootMode": {boot}, "RootDeviceName": {"/dev/sda1"}}
	if m.TPM && m.UEFI {
		q.Set("TpmSupport", "v2.0")
	}
	for i, s := range snaps {
		p := "BlockDeviceMapping." + strconv.Itoa(i+1) + "."
		dev := "/dev/sda1"
		if i > 0 {
			dev = "/dev/sd" + string(rune('e'+i))
		}
		q.Set(p+"DeviceName", dev)
		q.Set(p+"Ebs.SnapshotId", s)
		q.Set(p+"Ebs.VolumeType", "gp3")
		q.Set(p+"Ebs.DeleteOnTermination", "true")
	}
	var ami struct {
		ID string `xml:"imageId"`
	}
	if err := a.ec2(ctx, "RegisterImage", q, &ami); err != nil {
		drop()
		return Made{}, err
	}
	return Made{Text: "AMI " + ami.ID + " (" + name + ")", Image: ami.ID, Parts: append([]string{ami.ID}, snaps...), Known: known}, nil
}

// upload fills a new snapshot, with old only with what is different from there. It returns the
// snapshot's ID also when it fails later.
func (a *awsCloud) upload(ctx context.Context, name string, d OutgoingDisk, old *Known, done func(int64)) (string, *Known, error) {
	var snap struct {
		SnapshotId string //nolint:revive // as AWS writes it
		BlockSize  int64
	}
	ask := map[string]any{"VolumeSize": gib(d.Size), "Description": "From VirtoMir: " + name, "Timeout": 60, "ClientToken": name + "-" + d.Name,
		"Tags": []map[string]string{{"Key": "Name", "Value": name}}}
	now := &Known{GiB: gib(d.Size), Sums: map[int64][16]byte{}}
	had := map[int64][16]byte{}
	if old != nil {
		ask["ParentSnapshotId"], had = old.Snapshot, old.Sums
	}
	body, _ := json.Marshal(ask)
	err := retry(ctx, func() error {
		res, err := a.ebs(ctx, http.MethodPost, "/snapshots", nil, http.Header{"Content-Type": {"application/json"}}, body)
		if err != nil {
			return err
		}
		defer res.Body.Close()
		return json.NewDecoder(io.LimitReader(res.Body, 1<<20)).Decode(&snap)
	})
	if err != nil {
		return "", nil, err
	}
	now.Snapshot = snap.SnapshotId
	if snap.BlockSize != ebsBlock {
		return snap.SnapshotId, nil, sourcef("AWS uses blocks of %d bytes, which this version does not know.", snap.BlockSize)
	}
	var count, sent atomic.Int64
	pool := sync.Pool{New: func() any { b := make([]byte, ebsBlock); return &b }}
	g, up := errgroup.WithContext(ctx)
	g.SetLimit(16)
	put := func(p *[]byte, i int64) {
		g.Go(func() error {
			defer pool.Put(p)
			sum := sha256.Sum256(*p)
			err := retry(up, func() error {
				res, err := a.ebs(up, http.MethodPut, fmt.Sprintf("/snapshots/%s/blocks/%d", snap.SnapshotId, i), nil, http.Header{
					"X-Amz-Data-Length": {strconv.Itoa(ebsBlock)}, "X-Amz-Checksum": {base64.StdEncoding.EncodeToString(sum[:])}, "X-Amz-Checksum-Algorithm": {"SHA256"}, "Content-Type": {"application/octet-stream"}}, *p)
				if err == nil {
					res.Body.Close()
				}
				return err
			})
			if err == nil {
				count.Add(1)
			}
			return err
		})
	}
	err = blocks(d.Data, d.Size, ebsBlock, func(i int64) error {
		if up.Err() != nil {
			return up.Err()
		}
		p := pool.Get().(*[]byte)
		if err := d.readBlock(*p, i); err != nil {
			return err
		}
		done(sent.Add(ebsBlock))
		if allZero(*p) { // when it held something before, it is emptied below
			pool.Put(p)
			return nil
		}
		sum := short(*p)
		now.Sums[i] = sum
		if had[i] == sum { // never the sum of nothing: that is not all zeros
			pool.Put(p)
			return nil
		}
		put(p, i)
		return nil
	})
	for i := range had {
		if _, still := now.Sums[i]; err == nil && !still && up.Err() == nil {
			p := pool.Get().(*[]byte)
			clear(*p)
			put(p, i)
		}
	}
	if werr := g.Wait(); werr != nil {
		err = werr
	}
	if err != nil {
		return snap.SnapshotId, nil, err
	}
	return snap.SnapshotId, now, retry(ctx, func() error {
		res, err := a.ebs(ctx, http.MethodPost, "/snapshots/completion/"+snap.SnapshotId, nil, http.Header{"X-Amz-Changedblockscount": {strconv.FormatInt(count.Load(), 10)}}, nil)
		if err == nil {
			res.Body.Close()
		}
		return err
	})
}
