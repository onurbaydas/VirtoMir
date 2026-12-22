package imports

// OpenStack: servers from Nova with their volumes (Cinder) and ports (Neutron). A root disk
// comes as an image of the server, a volume as one of a snapshot of it, both made for the copy
// and deleted again.

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/onurbaydas/virtomir/internal/virt"
)

type openstack struct {
	rest
	auth    map[string]any
	token   string
	until   time.Time
	url     map[string]string // service → endpoint
	region  string
	volumes map[string]stackVolume
}

func dialOpenStack(ctx context.Context, c Connection) (source, error) {
	at := strings.TrimSuffix(strings.TrimSpace(c.Address), "/")
	if !strings.Contains(at, "://") {
		at = "https://" + at
	}
	u, err := url.Parse(at)
	if err != nil || u.Scheme != "https" && u.Scheme != "http" || u.Host == "" || u.User != nil || u.RawQuery != "" {
		return nil, invalidf("The address is the cloud's auth_url, like https://cloud.example.com:5000/v3.")
	}
	if !strings.HasSuffix(at, "/v3") {
		at += "/v3"
	}
	if c.Username == "" || c.Password == "" {
		return nil, invalidf("Give the ID and the secret of an application credential.")
	}
	o := &openstack{rest: rest{name: "The cloud", base: at, http: pinned(c.Fingerprint)}, region: strings.TrimSpace(c.Region),
		auth: map[string]any{"auth": map[string]any{"identity": map[string]any{"methods": []string{"application_credential"},
			"application_credential": map[string]string{"id": c.Username, "secret": c.Password}}}}}
	if err := o.signIn(ctx); err != nil {
		return nil, err
	}
	return o, nil
}

func (o *openstack) close() { o.http.CloseIdleConnections() }

func (o *openstack) signIn(ctx context.Context) error {
	var got struct {
		Token struct {
			Expires time.Time `json:"expires_at"`
			Catalog []struct {
				Type      string `json:"type"`
				Endpoints []struct {
					Interface string `json:"interface"`
					Region    string `json:"region"`
					URL       string `json:"url"`
				} `json:"endpoints"`
			} `json:"catalog"`
		} `json:"token"`
	}
	o.head = nil
	h, err := o.do(ctx, http.MethodPost, "/auth/tokens", o.auth, &got)
	if err != nil {
		if statusOf(err) == http.StatusUnauthorized {
			return sourcef("The cloud refuses the application credential: its ID or secret is wrong, or it has expired.")
		}
		return err
	}
	o.token, o.until = h.Get("X-Subject-Token"), got.Token.Expires
	o.head = func(h http.Header) {
		h.Set("X-Auth-Token", o.token)
		h.Set("X-OpenStack-Nova-API-Version", "2.47") // flavours and image IDs in the answer
	}
	regions := map[string]bool{}
	service := map[string]string{"compute": "compute", "image": "image", "network": "network", "volumev3": "volume", "block-storage": "volume", "block-store": "volume"}
	o.url = map[string]string{}
	for _, s := range got.Token.Catalog {
		name := service[s.Type]
		for _, e := range s.Endpoints {
			if name == "" || e.Interface != "public" {
				continue
			}
			regions[e.Region] = true
			if o.region == "" || e.Region == o.region {
				o.url[name] = strings.TrimSuffix(e.URL, "/")
			}
		}
	}
	if len(regions) > 1 && o.region == "" || o.region != "" && !regions[o.region] {
		var all []string
		for r := range regions {
			all = append(all, r)
		}
		slices.Sort(all)
		return invalidf("Say which region: %s.", strings.Join(all, ", "))
	}
	for _, s := range []string{"compute", "image", "network"} {
		if o.url[s] == "" {
			return sourcef("The cloud's catalogue has no %s service.", s)
		}
	}
	for _, s := range []struct{ name, version string }{{"image", "/v2"}, {"network", "/v2.0"}} {
		if u := o.url[s.name]; !strings.HasSuffix(u, s.version) {
			o.url[s.name] = u + s.version
		}
	}
	return nil
}

// api calls a service, with a new token when the old one is about to end (they last an hour).
func (o *openstack) api(ctx context.Context, method, service, path string, body, into any) (http.Header, error) {
	if !o.until.IsZero() && time.Until(o.until) < 2*time.Minute {
		if err := o.signIn(ctx); err != nil {
			return nil, err
		}
	}
	return o.do(ctx, method, o.url[service]+path, body, into)
}

// stackPages reads a list to its end.
func stackPages[T any](ctx context.Context, o *openstack, service, path, key string, id func(T) string) ([]T, error) {
	var all []T
	marker := ""
	sep := "?"
	if strings.Contains(path, "?") {
		sep = "&"
	}
	for range 1000 {
		q := path + sep + "limit=200"
		if marker != "" {
			q += "&marker=" + url.QueryEscape(marker)
		}
		got := map[string]json.RawMessage{}
		if _, err := o.api(ctx, http.MethodGet, service, q, nil, &got); err != nil {
			return nil, err
		}
		var page []T
		if raw := got[key]; raw != nil {
			if err := json.Unmarshal(raw, &page); err != nil {
				return nil, sourcef("The cloud's list of %s cannot be read: %v", key, err)
			}
		}
		if len(page) == 0 || id(page[len(page)-1]) == marker {
			break
		}
		all = append(all, page...)
		marker = id(page[len(page)-1])
	}
	return all, nil
}

type stackServer struct {
	ID     string `json:"id"`
	Name   string `json:"name"`
	Status string `json:"status"`
	Zone   string `json:"OS-EXT-AZ:availability_zone"`
	Image  any    `json:"image"` // "" when it boots from a volume
	Flavor struct {
		VCPUs int    `json:"vcpus"`
		RAM   uint64 `json:"ram"`
		Disk  uint64 `json:"disk"`
	} `json:"flavor"`
	Volumes []struct {
		ID string `json:"id"`
	} `json:"os-extended-volumes:volumes_attached"`
}

type stackVolume struct {
	ID          string            `json:"id"`
	Name        string            `json:"name"`
	SizeGiB     uint64            `json:"size"`
	Bootable    flag              `json:"bootable"`
	Image       map[string]string `json:"volume_image_metadata"`
	Attachments []struct {
		Server string `json:"server_id"`
		Device string `json:"device"`
	} `json:"attachments"`
}

type stackPort struct {
	ID      string `json:"id"`
	Device  string `json:"device_id"`
	Network string `json:"network_id"`
	MAC     string `json:"mac_address"`
}

type stackNamed struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

func (o *openstack) list(ctx context.Context) ([]Machine, error) {
	servers, err := stackPages(ctx, o, "compute", "/servers/detail", "servers", func(s stackServer) string { return s.ID })
	if err != nil {
		return nil, err
	}
	var volumes []stackVolume
	if o.url["volume"] != "" {
		if volumes, err = stackPages(ctx, o, "volume", "/volumes/detail", "volumes", func(v stackVolume) string { return v.ID }); err != nil {
			return nil, err
		}
	}
	ports, err := stackPages(ctx, o, "network", "/ports", "ports", func(p stackPort) string { return p.ID })
	if err != nil {
		return nil, err
	}
	networks, err := stackPages(ctx, o, "network", "/networks", "networks", func(n stackNamed) string { return n.ID })
	if err != nil {
		return nil, err
	}
	images := map[string]map[string]string{} // what the image says about firmware and system
	for _, s := range servers {
		id := stackImage(s)
		if id == "" || images[id] != nil {
			continue
		}
		images[id] = map[string]string{}
		var raw map[string]any
		if _, err := o.api(ctx, http.MethodGet, "image", "/images/"+url.PathEscape(id), nil, &raw); err == nil { // it may be deleted
			for k, v := range raw {
				if t, ok := v.(string); ok {
					images[id][k] = t
				}
			}
		} else if statusOf(err) == 0 {
			return nil, err
		}
	}
	o.volumes = map[string]stackVolume{}
	for _, v := range volumes {
		o.volumes[v.ID] = v
	}
	return stackMachines(servers, o.volumes, ports, networks, images), nil
}

func stackImage(s stackServer) string {
	m, _ := s.Image.(map[string]any)
	id, _ := m["id"].(string)
	return id
}

func stackMachines(servers []stackServer, volumes map[string]stackVolume, ports []stackPort, networks []stackNamed, images map[string]map[string]string) []Machine {
	var ms []Machine
	for _, s := range servers {
		m := Machine{ID: s.ID, Name: s.Name, Host: s.Zone, VCPUs: max(1, s.Flavor.VCPUs), MemoryMiB: max(512, s.Flavor.RAM), State: map[string]string{"SHUTOFF": "off", "ACTIVE": "running"}[s.Status]}
		if m.State == "" {
			m.State = "other"
		}
		props := images[stackImage(s)]
		if stackImage(s) != "" {
			m.Disks = append(m.Disks, Disk{Name: "root disk", CapacityBytes: s.Flavor.Disk << 30, ref: "server:" + s.ID, bus: stackBus(props)})
		}
		var attached []stackVolume
		for _, a := range s.Volumes {
			v, ok := volumes[a.ID]
			if !ok {
				m.Blocked = "The volume " + a.ID + " cannot be seen with this application credential."
				v.ID = a.ID
			}
			attached = append(attached, v)
		}
		device := func(v stackVolume) string {
			for _, a := range v.Attachments {
				if a.Server == s.ID {
					return a.Device
				}
			}
			return "~"
		}
		slices.SortStableFunc(attached, func(a, b stackVolume) int {
			x, y := device(a), device(b)
			if len(x) != len(y) { // vdb before vdaa
				return len(x) - len(y)
			}
			return strings.Compare(x, y)
		})
		for i, v := range attached {
			if i == 0 && props == nil {
				props = v.Image
			}
			name := v.Name
			if name == "" {
				name = v.ID
			}
			m.Disks = append(m.Disks, Disk{Name: name, CapacityBytes: v.SizeGiB << 30, ref: "volume:" + v.ID, bus: stackBus(props)})
		}
		m.UEFI = props["hw_firmware_type"] == "uefi"
		m.SecureBoot = m.UEFI && props["os_secure_boot"] == "required"
		m.TPM = props["hw_tpm_version"] != ""
		if t := props["os_type"] + props["os_distro"]; t != "" {
			m.OS = guestOS(t)
		}
		if a := props["architecture"] + props["hw_architecture"]; a != "" && a != hostArch && (a == "aarch64" || a == "x86_64") {
			m.Blocked = wrongArch(a)
		}
		for _, p := range ports {
			if p.Device != s.ID {
				continue
			}
			n := NIC{Network: p.Network, MAC: macFrom(p.MAC), virtio: props["hw_vif_model"] == "" || props["hw_vif_model"] == "virtio"}
			for _, x := range networks {
				if x.ID == p.Network && x.Name != "" {
					n.Network = x.Name
				}
			}
			m.NICs = append(m.NICs, n)
		}
		m.Notes = append(m.Notes, "It was set up for the cloud: cloud-init may take its first start here for one of a new machine, and look for the cloud's metadata.")
		desktopNotes(&m)
		ms = append(ms, m)
	}
	return ms
}

func stackBus(props map[string]string) string {
	switch props["hw_disk_bus"] {
	case "scsi":
		return "scsi"
	case "", "virtio":
		return "virtio"
	}
	return "sata"
}

// ready waits for a resource; its status reads "available" or "active" then.
func (o *openstack) ready(ctx context.Context, what, service, path, key string) error {
	return wait(ctx, what, 6*time.Hour, func() (bool, error) {
		var got map[string]any
		if _, err := o.api(ctx, http.MethodGet, service, path, nil, &got); err != nil {
			return false, err
		}
		if key != "" {
			got, _ = got[key].(map[string]any)
		}
		s, _ := got["status"].(string)
		s = strings.ToLower(s)
		if strings.Contains(s, "error") || s == "killed" || s == "deleted" {
			return false, sourcef("%s failed in the cloud (%s).", what, s)
		}
		return s == "available" || s == "active", nil
	})
}

// drop deletes what was made for the copy; a resource in use needs a moment.
func (o *openstack) drop(ctx context.Context, service, path string) {
	tidy(ctx, func(ctx context.Context) {
		_ = wait(ctx, "", time.Minute, func() (bool, error) {
			_, err := o.api(ctx, http.MethodDelete, service, path, nil, nil)
			return err == nil || statusOf(err) == http.StatusNotFound || statusOf(err) == http.StatusForbidden, nil
		})
	})
}

func (o *openstack) fetch(ctx context.Context, ref, dir string, report func(string)) (virt.ImportSource, error) {
	kind, id, _ := strings.Cut(ref, ":")
	name := "virtomir-copy-" + id
	image := ""
	report("The cloud prepares it")
	if kind == "server" {
		var made struct {
			Image string `json:"image_id"`
		}
		h, err := o.api(ctx, http.MethodPost, "compute", "/servers/"+url.PathEscape(id)+"/action", map[string]any{"createImage": map[string]string{"name": name}}, &made)
		if err != nil {
			return virt.ImportSource{}, err
		}
		image = made.Image
		if image == "" { // before 2.45
			image = base(h.Get("Location"))
		}
	} else {
		v := o.volumes[id]
		var snap struct {
			S stackNamed `json:"snapshot"`
		}
		if _, err := o.api(ctx, http.MethodPost, "volume", "/snapshots", map[string]any{"snapshot": map[string]any{"volume_id": id, "name": name, "force": true}}, &snap); err != nil {
			return virt.ImportSource{}, err
		}
		at := "/snapshots/" + url.PathEscape(snap.S.ID)
		defer o.drop(ctx, "volume", at)
		if err := o.ready(ctx, "The snapshot of the volume", "volume", at, "snapshot"); err != nil {
			return virt.ImportSource{}, err
		}
		var clone struct {
			V stackNamed `json:"volume"`
		}
		if _, err := o.api(ctx, http.MethodPost, "volume", "/volumes", map[string]any{"volume": map[string]any{"snapshot_id": snap.S.ID, "size": v.SizeGiB, "name": name}}, &clone); err != nil {
			return virt.ImportSource{}, err
		}
		at = "/volumes/" + url.PathEscape(clone.V.ID)
		defer o.drop(ctx, "volume", at)
		if err := o.ready(ctx, "The copy of the volume", "volume", at, "volume"); err != nil {
			return virt.ImportSource{}, err
		}
		var up struct {
			I struct {
				Image string `json:"image_id"`
			} `json:"os-volume_upload_image"`
		}
		if _, err := o.api(ctx, http.MethodPost, "volume", at+"/action", map[string]any{"os-volume_upload_image": map[string]any{"image_name": name, "disk_format": "raw", "container_format": "bare"}}, &up); err != nil {
			return virt.ImportSource{}, err
		}
		image = up.I.Image
	}
	if image == "" {
		return virt.ImportSource{}, sourcef("The cloud does not say which image it makes.")
	}
	at := "/images/" + url.PathEscape(image)
	defer o.drop(ctx, "image", at)
	if err := o.ready(ctx, "The image of the disk", "image", at, ""); err != nil {
		return virt.ImportSource{}, err
	}
	var made struct {
		Format string `json:"disk_format"`
	}
	if _, err := o.api(ctx, http.MethodGet, "image", at, nil, &made); err != nil {
		return virt.ImportSource{}, err
	}
	format := map[string]string{"raw": "raw", "qcow2": "qcow2", "vmdk": "vmdk", "vhd": "vpc", "vhdx": "vhdx"}[made.Format]
	if format == "" {
		return virt.ImportSource{}, sourcef("The cloud made an image of the format %q, which VirtoMir does not read.", made.Format)
	}
	res, err := o.send(ctx, http.MethodGet, o.url["image"]+at+"/file", nil, http.Header{"Accept": {"*/*"}})
	if err != nil {
		return virt.ImportSource{}, err
	}
	return saveBody(res, dir, format, report)
}
