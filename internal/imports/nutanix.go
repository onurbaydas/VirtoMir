package imports

// Nutanix AHV through Prism (Central or Element, API v3): the inventory, and each disk as an
// image that is made for the copy, downloaded, and deleted again.

import (
	"context"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/onurbaydas/virtomir/internal/virt"
)

type nutanix struct{ rest }

func dialNutanix(ctx context.Context, c Connection) (source, error) {
	at, err := httpsHost(c.Address, "9440")
	if err != nil {
		return nil, err
	}
	if c.Username == "" || c.Password == "" {
		return nil, invalidf("Give the user of Prism and the password.")
	}
	n := &nutanix{rest{name: "Prism", base: at + "/api/nutanix/v3", http: pinned(c.Fingerprint)}}
	n.head = func(h http.Header) {
		r := http.Request{Header: h}
		r.SetBasicAuth(c.Username, c.Password)
	}
	if _, err := n.do(ctx, http.MethodPost, "/vms/list", map[string]any{"kind": "vm", "length": 1}, nil); err != nil {
		if statusOf(err) == http.StatusUnauthorized || statusOf(err) == http.StatusForbidden {
			return nil, sourcef("Prism refuses the user or the password.")
		}
		return nil, err
	}
	return n, nil
}

func (n *nutanix) close() { n.http.CloseIdleConnections() }

type nutanixDisk struct {
	UUID  string `json:"uuid"`
	Bytes uint64 `json:"disk_size_bytes"`
	MiB   uint64 `json:"disk_size_mib"`
	Group *struct {
		UUID string `json:"uuid"`
	} `json:"volume_group_reference"`
	Properties struct {
		Type    string         `json:"device_type"`
		Address nutanixAddress `json:"disk_address"`
	} `json:"device_properties"`
}

type nutanixVM struct {
	Metadata struct {
		UUID string `json:"uuid"`
	} `json:"metadata"`
	Status struct {
		Name    string `json:"name"`
		Cluster struct {
			Name string `json:"name"`
		} `json:"cluster_reference"`
		Resources struct {
			Sockets    int    `json:"num_sockets"`
			PerSocket  int    `json:"num_vcpus_per_socket"`
			Threads    int    `json:"num_threads_per_core"`
			MemoryMiB  uint64 `json:"memory_size_mib"`
			Power      string `json:"power_state"`
			Hypervisor string `json:"hypervisor_type"`
			GuestOS    string `json:"guest_os_id"`
			Boot       struct {
				Type   string `json:"boot_type"`
				Device struct {
					Address nutanixAddress `json:"disk_address"`
				} `json:"boot_device"`
			} `json:"boot_config"`
			VTPM struct {
				Enabled bool `json:"vtpm_enabled"`
			} `json:"vtpm_config"`
			Tools struct {
				NGT struct {
					OS string `json:"guest_os_version"`
				} `json:"nutanix_guest_tools"`
			} `json:"guest_tools"`
			Disks []nutanixDisk `json:"disk_list"`
			NICs  []struct {
				MAC    string `json:"mac_address"`
				Model  string `json:"model"`
				Subnet struct {
					Name string `json:"name"`
				} `json:"subnet_reference"`
			} `json:"nic_list"`
			GPUs []any `json:"gpu_list"`
		} `json:"resources"`
	} `json:"status"`
}

type nutanixAddress struct {
	Adapter string `json:"adapter_type"`
	Index   int    `json:"device_index"`
}

func (n *nutanix) list(ctx context.Context) ([]Machine, error) {
	var vms []nutanixVM
	const page = 250
	for offset := 0; offset < 100000; offset += page {
		var got struct {
			Entities []nutanixVM `json:"entities"`
			Metadata struct {
				Total int `json:"total_matches"`
			} `json:"metadata"`
		}
		if _, err := n.do(ctx, http.MethodPost, "/vms/list", map[string]any{"kind": "vm", "length": page, "offset": offset}, &got); err != nil {
			return nil, err
		}
		vms = append(vms, got.Entities...)
		if len(got.Entities) == 0 || offset+page >= got.Metadata.Total {
			break
		}
	}
	return nutanixMachines(vms), nil
}

func nutanixMachines(vms []nutanixVM) []Machine {
	var ms []Machine
	for _, v := range vms {
		r := v.Status.Resources
		m := Machine{ID: v.Metadata.UUID, Name: v.Status.Name, Host: v.Status.Cluster.Name, State: map[string]string{"OFF": "off", "ON": "running"}[r.Power],
			VCPUs: max(1, r.Sockets) * max(1, r.PerSocket) * max(1, r.Threads), MemoryMiB: r.MemoryMiB,
			UEFI: r.Boot.Type == "UEFI" || r.Boot.Type == "SECURE_BOOT", SecureBoot: r.Boot.Type == "SECURE_BOOT", TPM: r.VTPM.Enabled}
		if m.State == "" {
			m.State = "other"
		}
		if r.Hypervisor != "" && r.Hypervisor != "AHV" {
			m.Blocked = "It runs on " + r.Hypervisor + ": use that hypervisor's own import."
		}
		if s := r.Tools.NGT.OS + r.GuestOS; s != "" {
			m.OS = guestOS(s)
		}
		disks := slices.Clone(r.Disks)
		boot := r.Boot.Device.Address
		order := []string{"SCSI", "PCI", "SATA", "IDE"}
		slices.SortStableFunc(disks, func(a, b nutanixDisk) int {
			rank := func(x nutanixAddress) int {
				if boot.Adapter != "" && x == boot {
					return -1
				}
				return slices.Index(order, x.Adapter)*1000 + x.Index
			}
			return rank(a.Properties.Address) - rank(b.Properties.Address)
		})
		for _, d := range disks {
			if d.Properties.Type == "CDROM" {
				continue
			}
			name := strings.ToLower(d.Properties.Address.Adapter) + "." + strconv.Itoa(d.Properties.Address.Index)
			if d.Group != nil && d.Group.UUID != "" {
				m.Blocked = "The disk " + name + " is in a volume group, which other machines may use too: detach it first."
			}
			bus := map[string]string{"SCSI": "scsi", "PCI": "virtio"}[d.Properties.Address.Adapter]
			if bus == "" {
				bus = "sata"
			}
			size := d.Bytes
			if size == 0 {
				size = d.MiB << 20
			}
			m.Disks = append(m.Disks, Disk{Name: name, CapacityBytes: size, ref: d.UUID, bus: bus})
		}
		for _, x := range r.NICs {
			m.NICs = append(m.NICs, NIC{Network: x.Subnet.Name, MAC: macFrom(x.MAC), virtio: x.Model == "" || strings.Contains(strings.ToLower(x.Model), "virtio")})
		}
		if len(r.GPUs) > 0 {
			m.Notes = append(m.Notes, "Its GPU stays behind; give it one of this host's.")
		}
		desktopNotes(&m)
		ms = append(ms, m)
	}
	return ms
}

func (n *nutanix) fetch(ctx context.Context, ref, dir string, report func(string)) (virt.ImportSource, error) {
	var image struct {
		Metadata struct {
			UUID string `json:"uuid"`
		} `json:"metadata"`
		Status struct {
			State    string `json:"state"`
			Messages any    `json:"message_list"`
		} `json:"status"`
	}
	_, err := n.do(ctx, http.MethodPost, "/images", map[string]any{
		"api_version": "3.1.0",
		"metadata":    map[string]any{"kind": "image"},
		"spec": map[string]any{
			"name":        "virtomir-copy-" + ref,
			"description": "Made by VirtoMir to copy a machine; it is deleted afterwards.",
			"resources":   map[string]any{"image_type": "DISK_IMAGE", "data_source_reference": map[string]string{"kind": "vm_disk", "uuid": ref}},
		},
	}, &image)
	if err != nil {
		return virt.ImportSource{}, err
	}
	if image.Metadata.UUID == "" {
		return virt.ImportSource{}, sourcef("Prism does not say which image it makes.")
	}
	at := "/images/" + url.PathEscape(image.Metadata.UUID)
	defer tidy(ctx, func(ctx context.Context) {
		_ = wait(ctx, "", time.Minute, func() (bool, error) { // one still being made cannot be deleted
			_, err := n.do(ctx, http.MethodDelete, at, nil, nil)
			return err == nil || statusOf(err) == http.StatusNotFound, nil
		})
	})
	report("Prism prepares it")
	err = wait(ctx, "The image of the disk", 6*time.Hour, func() (bool, error) {
		if _, err := n.do(ctx, http.MethodGet, at, nil, &image); err != nil {
			return false, err
		}
		if image.Status.State == "ERROR" {
			return false, sourcef("Prism cannot make an image of the disk: %s", sentence(image.Status.Messages))
		}
		return image.Status.State == "COMPLETE", nil
	})
	if err != nil {
		return virt.ImportSource{}, err
	}
	res, err := n.send(ctx, http.MethodGet, at+"/file", nil, http.Header{"Accept": {"*/*"}})
	if err != nil {
		return virt.ImportSource{}, err
	}
	return saveBody(res, dir, "raw", report)
}
