package virt

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"libvirt.org/go/libvirtxml"
)

func TestThinPools(t *testing.T) {
	list, err := parseThinPools([]byte(`{"report":[{"lv":[
		{"lv_name":"thin","lv_attr":"twi-aotz--","lv_size":"1000","data_percent":"40.00","metadata_percent":"90.00","pool_lv":""},
		{"lv_name":"web","lv_attr":"Vwi-a-tz--","lv_size":"800","data_percent":"10.00","metadata_percent":"","pool_lv":"thin"},
		{"lv_name":"db","lv_attr":"Vwi-a-tz--","lv_size":"900","data_percent":"","metadata_percent":"","pool_lv":"thin"},
		{"lv_name":"root","lv_attr":"-wi-ao----","lv_size":"500","data_percent":"","metadata_percent":"","pool_lv":""}]}]}`))
	if err != nil || len(list) != 1 || list[0].Name != "thin" || list[0].VirtualBytes != 1700 {
		t.Fatalf("%+v %v", list, err)
	}
	if f := list[0].free(); f != 100 { // metadata that is full stops the pool, too
		t.Errorf("free %d", f)
	}
	path := filepath.Join(t.TempDir(), "thin.json")
	defer func(p string, m map[string]string) { thin.path, thin.pools = p, m }(thin.path, thin.pools)
	if err := OpenThinPools(path); err != nil {
		t.Fatal(err)
	}
	if err := thin.set("vg", "thin"); err != nil {
		t.Fatal(err)
	}
	thin.pools = map[string]string{}
	if err := OpenThinPools(path); err != nil || thin.of("vg") != "thin" {
		t.Error(err, thin.pools)
	}
	thin.path = "/proc/none/x" // cannot be written: nothing changes
	if thin.set("vg", "") == nil || thin.of("vg") != "thin" {
		t.Error("a change that was not saved")
	}
	if err := os.WriteFile(path, []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	if OpenThinPools(path) == nil || thin.of("vg") != "" {
		t.Error("a damaged file")
	}
}

// A backup is tried in a copy of the machine that must not reach anything outside.
func TestIsolateForTest(t *testing.T) {
	var x libvirtxml.Domain
	if err := x.Unmarshal(`<domain type="kvm"><name>web</name><memory unit="GiB">8</memory><maxMemory slots="4" unit="GiB">16</maxMemory>
<memoryBacking><hugepages/></memoryBacking><vcpu>2</vcpu><cputune><vcpupin vcpu="0" cpuset="3"/></cputune><numatune><memory mode="strict" nodeset="1"/></numatune>
<cpu><numa><cell id="0" cpus="0-1" memory="8388608"/></numa></cpu><devices>
<interface type="network"><source network="default"/></interface><interface type="bridge"><source bridge="br0"/></interface>
<hostdev mode="subsystem" type="usb"><source><address bus="1" device="2"/></source></hostdev>
<filesystem type="mount"><source dir="/srv"/><target dir="srv"/></filesystem>
<channel type="unix"><target type="virtio" name="org.qemu.guest_agent.0"/></channel></devices></domain>`); err != nil {
		t.Fatal(err)
	}
	if !isolateForTest(&x, 4<<20) {
		t.Error("the guest agent was not seen")
	}
	out, err := x.Marshal()
	if err != nil {
		t.Fatal(err)
	}
	for _, bad := range []string{"<interface", "<hostdev", "<filesystem", "vcpupin", "numatune", "hugepages", "<numa", "maxMemory"} {
		if strings.Contains(out, bad) {
			t.Errorf("keeps %s", bad)
		}
	}
	if x.Memory.Value != 2<<20 || x.Memory.Unit != "KiB" {
		t.Errorf("memory %+v", x.Memory)
	}
}

func TestACLOrder(t *testing.T) {
	doc, err := buildACL("web", []FirewallRule{{Direction: "in", Action: "accept", Protocol: "tcp", Ports: "80"}, {Direction: "in", Action: "drop", Protocol: "tcp", Ports: "80"}})
	if err != nil {
		t.Fatal(err)
	}
	var f libvirtxml.NWFilter
	if err := f.Unmarshal(doc); err != nil {
		t.Fatal(err)
	}
	if f.Name != "virtomir-acl-web" || !strings.Contains(doc, `priority="301"`) || !strings.Contains(doc, `priority="600"`) {
		t.Errorf("a set's blocking rules have to count before its allowing ones:\n%s", doc)
	}
	if _, err := buildACL("../x", nil); err == nil {
		t.Error("a bad ID")
	}
}
