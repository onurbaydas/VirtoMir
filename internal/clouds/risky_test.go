package clouds

// What costs money or loses data when it goes wrong: making, resizing, switching and deleting.

import (
	"errors"
	"net/url"
	"strings"
	"testing"

	"github.com/onurbaydas/virtomir/internal/imports"
)

func refused(t *testing.T, err error) {
	t.Helper()
	if !errors.Is(err, imports.ErrInvalid) {
		t.Errorf("not refused: %v", err)
	}
}

func (f *fake) quietly(t *testing.T, never string) {
	t.Helper()
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, s := range f.sent {
		if strings.Contains(s, never) {
			t.Errorf("it did %s", s)
		}
	}
}

func TestRiskyVultr(t *testing.T) {
	power, group := "running", "g1"
	const h = "api.vultr.com/v2"
	inst := func(url.Values, string) any {
		return jso{"instance": jso{"id": "abc-1", "disk": 50, "plan": "big", "region": "ams", "status": "active", "power_status": power, "server_status": "ok", "label": "web", "firewall_group_id": group}}
	}
	wall := jso{"id": "g1", "description": mark + "-abc-1", "instance_count": 1}
	p, f := dial(t, imports.Cloud{Kind: imports.Vultr}, map[string]any{
		"GET " + h + "/instances":          jso{"instances": []jso{}},
		"GET " + h + "/instances/abc-1":    inst,
		"GET " + h + "/regions":            jso{"regions": []jso{{"id": "ams", "city": "Amsterdam", "country": "NL"}}},
		"GET " + h + "/plans":              jso{"plans": []jso{{"id": "small", "disk": 25, "locations": []string{"ams"}}, {"id": "big", "disk": 50, "locations": []string{"ams"}}, {"id": "x-v6", "disk": 9, "locations": []string{"ams"}}, {"id": "far", "disk": 9, "locations": []string{"syd"}}}},
		"GET " + h + "/os":                 jso{"os": []jso{{"id": 2, "name": "Debian 13", "family": "debian"}, {"id": 3, "name": "Windows", "family": "windows"}}},
		"GET " + h + "/vpcs":               jso{"vpcs": []jso{{"id": "v1", "region": "ams"}, {"id": "v2", "region": "syd"}}},
		"GET " + h + "/ssh-keys":           jso{"ssh_keys": []jso{}},
		"POST " + h + "/ssh-keys":          jso{"ssh_key": jso{"id": "k1"}},
		"POST " + h + "/instances":         jso{"instance": jso{"id": "abc-1"}},
		"GET " + h + "/firewalls/g1":       jso{"firewall_group": wall},
		"GET " + h + "/firewalls/g1/rules": jso{"firewall_rules": []jso{{"id": 4, "protocol": "tcp", "port": "22", "subnet": "0.0.0.0", "subnet_size": 0}}},
	})
	f.lax = true
	ctx := t.Context()
	ok(t, p.Check(ctx))
	if rs := must(p.Regions(ctx)); len(rs) != 1 || rs[0].ID != "ams" {
		t.Error(rs)
	}
	if o := must(p.Offer(ctx, "ams")); len(o.Sizes) != 2 || len(o.Images) != 1 || len(o.Networks) != 2 {
		t.Errorf("%+v", o)
	}
	must(p.Create(ctx, New{Name: "web", Region: "ams", Size: "big", Image: "2", Network: "v1", SSHKey: testKey, Start: true}, quiet))
	f.changed(t, `/instances {"activation_email":false,"attach_vpc":["v1"] … "os_id":2,"plan":"big" … "sshkey_id":["k1"]`)
	refused(t, p.Resize(ctx, "abc-1", "small", quiet))
	f.quietly(t, "PATCH")
	ok(t, p.Resize(ctx, "abc-1", "big", quiet))
	ok(t, p.Power(ctx, "abc-1", "reboot"))
	power = "stopped"
	ok(t, p.Power(ctx, "abc-1", "shutdown"))
	ok(t, p.Revoke(ctx, "abc-1", "4"))
	f.changed(t, `{"plan":"big"}`, "abc-1/reboot", "abc-1/halt", "DELETE "+h+"/firewalls/g1/rules/4")
	ok(t, p.Delete(ctx, "abc-1"))
	f.changed(t, "DELETE "+h+"/instances/abc-1", "DELETE "+h+"/firewalls/g1")
	wall["description"], wall["instance_count"] = "company", 5
	refused(t, p.Revoke(ctx, "abc-1", "4"))
	ok(t, p.Delete(ctx, "abc-1"))
	f.quietly(t, "DELETE "+h+"/firewalls")
}

func TestRiskyLinode(t *testing.T) {
	status, typ, label := "running", "g6-nanode-1", mark+"-42"
	const h = "api.linode.com/v4"
	page := func(v any) any { return jso{"data": v, "pages": 1} }
	inst := func(url.Values, string) any {
		return jso{"id": 42, "label": "web", "status": status, "type": typ, "region": "br-gru"}
	}
	p, f := dial(t, imports.Cloud{Kind: imports.Linode}, map[string]any{
		"GET " + h + "/linode/instances":    page([]jso{}),
		"GET " + h + "/linode/instances/42": inst,
		"GET " + h + "/regions":             page([]jso{{"id": "br-gru", "label": "São Paulo", "country": "br", "status": "ok", "capabilities": []string{"Linodes"}}}),
		"GET " + h + "/linode/types":        page([]jso{{"id": "g6-nanode-1", "disk": 25600, "class": "nanode"}, {"id": "gpu", "class": "gpu"}}),
		"GET " + h + "/images":              page([]jso{{"id": "linode/debian13", "label": "Debian 13", "status": "available", "is_public": true}, {"id": "linode/debian9", "status": "available", "deprecated": true}}),
		"GET " + h + "/linode/instances/42/firewalls": func(url.Values, string) any {
			return page([]jso{{"id": 7, "label": label, "status": "enabled", "entities": []jso{{"id": 42}}}})
		},
		"POST " + h + "/linode/instances": jso{"id": 42},
		"POST " + h + "/linode/instances/42/resize": func(url.Values, string) any {
			typ = "bigger"
			return jso{}
		},
	})
	f.lax = true
	ctx := t.Context()
	ok(t, p.Check(ctx))
	if rs := must(p.Regions(ctx)); len(rs) != 1 {
		t.Error(rs)
	}
	if o := must(p.Offer(ctx, "br-gru")); len(o.Sizes) != 1 || o.Sizes[0].DiskGiB != 25 || len(o.Images) != 1 {
		t.Errorf("%+v", o)
	}
	must(p.Create(ctx, New{Name: "web", Region: "br-gru", Size: "g6-nanode-1", Image: "linode/debian13", SSHKey: testKey, Start: true}, quiet))
	f.changed(t, `{"authorized_keys":["ssh-ed25519 AAAATEST onur@desk"],"booted":true`)
	refused(t, p.Resize(ctx, "42", "bigger", quiet))
	f.quietly(t, "resize")
	status = "offline"
	ok(t, p.Power(ctx, "42", "shutdown"))
	ok(t, p.Resize(ctx, "42", "bigger", quiet))
	refused(t, p.(Grower).Grow(ctx, "42", "", 50))
	ok(t, p.(Grower).Grow(ctx, "42", "9", 50))
	ok(t, p.Delete(ctx, "42"))
	f.changed(t, "42/shutdown", `"allow_auto_disk_resize":false … "type":"bigger"`, `volumes/9/resize {"size":50}`, "DELETE "+h+"/linode/instances/42", "DELETE "+h+"/networking/firewalls/7")
	label = "company"
	ok(t, p.Delete(ctx, "42"))
	f.quietly(t, "networking/firewalls")
}

func TestRiskyScaleway(t *testing.T) {
	const id = "11111111-2222-3333-4444-555555555555"
	state, dynamic := "stopped", true
	in, blk := "api.scaleway.com/instance/v1/zones/fr-par-1", "api.scaleway.com/block/v1/zones/fr-par-1"
	srv := func(url.Values, string) any {
		return jso{"server": jso{"id": id, "name": "web", "commercial_type": "DEV1-S", "state": state, "zone": "fr-par-1", "public_ips": []jso{{"id": "ip1", "address": "203.0.113.5", "dynamic": dynamic}},
			"volumes": jso{"0": jso{"id": "v1", "volume_type": "sbs_volume", "boot": true}, "1": jso{"id": "data", "volume_type": "sbs_volume"}}, "security_group": jso{"id": "own"}}}
	}
	p, f := dial(t, imports.Cloud{Kind: imports.Scaleway, Project: "p-1"}, map[string]any{
		"GET " + in + "/servers":                                                jso{"servers": []jso{}},
		"GET " + in + "/servers/" + id:                                          srv,
		"GET " + in + "/products/servers":                                       jso{"servers": jso{"DEV1-S": jso{"ncpus": 2, "ram": 2 << 30, "arch": "x86_64"}, "GPU-1": jso{"gpu": 1}, "OLD": jso{"end_of_service": true}}},
		"GET api.scaleway.com/product-catalog/v2alpha1/public-catalog/products": jso{"total_count": 0, "products": []jso{}},
		"GET api.scaleway.com/marketplace/v2/images":                            jso{"images": []jso{{"label": "debian_trixie", "name": "Debian Trixie", "categories": []string{"distribution"}}, {"label": "wordpress", "categories": []string{"instantapp"}}}},
		"GET api.scaleway.com/marketplace/v2/local-images":                      jso{"local_images": []jso{{"id": "arm", "arch": "arm64"}, {"id": "right", "arch": "x86_64", "compatible_commercial_types": []string{"DEV1-S"}}}},
		"POST " + in + "/servers":                                               jso{"server": jso{"id": id}},
		"GET " + in + "/security_groups/own":                                    jso{"security_group": jso{"id": "own", "name": mark + "-" + id, "inbound_default_policy": "drop", "servers": []jso{{"id": id}}}},
		"GET " + in + "/security_groups/own/rules":                              jso{"rules": []jso{{"id": "r1", "direction": "inbound", "action": "accept", "protocol": "TCP", "ip_range": "0.0.0.0/0", "dest_port_from": 22, "editable": true}}},
		"DELETE " + in + "/servers/" + id:                                       "",
		"DELETE " + blk + "/volumes/v1":                                         "",
	})
	f.lax = true
	ctx, m := t.Context(), "fr-par-1~"+id
	ok(t, p.Check(ctx))
	if o := must(p.Offer(ctx, "fr-par-1")); len(o.Sizes) != 1 || len(o.Images) != 1 {
		t.Errorf("%+v", o)
	}
	must(p.Create(ctx, New{Name: "web", Region: "fr-par-1", Size: "DEV1-S", Image: "debian_trixie", DiskGiB: 20, SSHKey: testKey}, quiet))
	f.changed(t, `"image":"right" … "size":20000000000`, "user_data/cloud-init #cloud-config … ssh-ed25519 AAAATEST")
	ok(t, p.Power(ctx, m, "poweroff"))
	ok(t, p.Resize(ctx, m, "DEV1-M", quiet))
	ok(t, p.(Grower).Grow(ctx, m, "v1", 30))
	ok(t, p.Revoke(ctx, m, "r1"))
	ok(t, p.(Fixer).Fix(ctx, m, true))
	f.changed(t, "/action", `{"commercial_type":"DEV1-M"}`, `volumes/v1 {"size":30000000000}`, "security_groups/own/rules/r1", `/ips {"project":"p-1"`)
	dynamic = false
	ok(t, p.(Fixer).Fix(ctx, m, false))
	f.changed(t, "DELETE "+in+"/ips/ip1", `{"dynamic_ip_required":true}`)
	ok(t, p.Delete(ctx, m))
	f.quietly(t, "volumes/data")
	f.changed(t, "DELETE "+in+"/servers/"+id, "DELETE "+blk+"/volumes/v1", "DELETE "+in+"/security_groups/own")
	state = "running"
	refused(t, p.Resize(ctx, m, "DEV1-M", quiet))
}

func TestRiskyAzure(t *testing.T) {
	const h = "management.azure.com/subscriptions/s-1"
	const rg = h + "/resourceGroups/RG/providers/"
	const net, comp = rg + "Microsoft.Network/", rg + "Microsoft.Compute/"
	const id = "/subscriptions/s-1/resourceGroups/RG/providers/Microsoft.Compute/virtualMachines/web"
	const nic = "/subscriptions/s-1/resourceGroups/RG/providers/Microsoft.Network/networkInterfaces/web-nic"
	const wall = "/subscriptions/s-1/resourceGroups/RG/providers/Microsoft.Network/networkSecurityGroups/virtomir-web"
	power := "running"
	vm := func(url.Values, string) any {
		return jso{"id": id, "name": "web", "location": "westeurope", "properties": jso{"hardwareProfile": jso{"vmSize": "s"}, "instanceView": jso{"statuses": []jso{{"code": "PowerState/" + power}}}, "networkProfile": jso{"networkInterfaces": []jso{{"id": nic}}},
			"storageProfile": jso{"osDisk": jso{"name": "os", "managedDisk": jso{"id": "/subscriptions/s-1/disks/os"}}, "dataDisks": []jso{{"name": "data", "managedDisk": jso{"id": "/subscriptions/s-1/disks/data"}}}}}}
	}
	routes := map[string]any{
		"POST login.microsoftonline.com/t-1/oauth2/v2.0/token":                jso{"access_token": "x", "expires_in": 3600},
		"GET " + h + "/providers/Microsoft.Compute/virtualMachines":           jso{"value": []jso{}},
		"GET " + comp + "virtualMachines/web":                                 404,
		"GET " + rg + "Microsoft.Network/virtualNetworks/virtomir-westeurope": 404,
		"GET " + net + "networkSecurityGroups/virtomir-web":                   404,
		"GET " + net + "publicIPAddresses/web-ip":                             jso{"tags": jso{}},
		"GET " + net + "networkInterfaces/web-nic":                            404,
	}
	p, f := dial(t, imports.Cloud{Kind: imports.Azure, Region: "westeurope", Tenant: "t-1", ID: "c-1", Project: "s-1", Group: "RG"}, routes)
	f.lax = true
	ctx := t.Context()
	ok(t, p.Check(ctx))
	n := New{Name: "web", Region: "westeurope", Size: "s", Image: "debian:debian-13:13-gen2", Network: "new", DiskGiB: 40, SSHKey: testKey, Start: true}
	// Somebody's own address is neither changed nor deleted, and what was made for this goes again.
	_, err := p.Create(ctx, n, quiet)
	refused(t, err)
	f.quietly(t, "web-ip")
	f.quietly(t, "DELETE "+net+"virtualNetworks")
	f.changed(t, "PUT "+net+"virtualNetworks/virtomir-westeurope", "DELETE "+net+"networkSecurityGroups/virtomir-web")
	routes["GET "+net+"publicIPAddresses/web-ip"] = 404
	routes["PUT "+comp+"virtualMachines/web"] = 400
	if _, err := p.Create(ctx, n, quiet); err == nil {
		t.Error("a refused machine was made")
	}
	f.changed(t, "DELETE "+comp+"virtualMachines/web", "DELETE "+net+"networkInterfaces/web-nic", "DELETE "+net+"publicIPAddresses/web-ip", "DELETE "+net+"networkSecurityGroups/virtomir-web")
	delete(routes, "PUT "+comp+"virtualMachines/web")
	must(p.Create(ctx, n, quiet))
	f.changed(t, `"disablePasswordAuthentication":true … "keyData":"ssh-ed25519 AAAATEST … "diskSizeGB":40`)
	f.quietly(t, "DELETE")

	routes["GET "+comp+"virtualMachines/web"] = vm
	routes["GET "+net+"networkInterfaces/web-nic"] = jso{"id": nic, "name": "web-nic", "properties": jso{"networkSecurityGroup": jso{"id": wall}}}
	routes["GET "+h+"/providers/Microsoft.Network/publicIPAddresses"] = jso{"value": []jso{}}
	group := jso{"id": wall, "name": "virtomir-web", "properties": jso{"networkInterfaces": []jso{{"id": nic}}, "securityRules": []jso{{"name": "web", "properties": jso{"direction": "Inbound", "access": "Allow", "protocol": "Tcp", "destinationPortRange": "443", "sourceAddressPrefix": "*"}}}}}
	routes["GET "+net+"networkSecurityGroups/virtomir-web"] = group
	refused(t, p.Resize(ctx, "RG~web", "b", quiet))
	refused(t, p.(Grower).Grow(ctx, "RG~web", "os", 60))
	ok(t, p.(Grower).Grow(ctx, "RG~web", "data", 60))
	ok(t, p.Power(ctx, "RG~web", "poweroff"))
	ok(t, p.Revoke(ctx, "RG~web", "web"))
	f.changed(t, `disks/data {"properties":{"diskSizeGB":60}}`, "web/powerOff", "web/deallocate", "DELETE "+net+"networkSecurityGroups/virtomir-web/securityRules/web")
	power = "deallocated"
	ok(t, p.Resize(ctx, "RG~web", "b", quiet))
	ok(t, p.Delete(ctx, "RG~web"))
	f.changed(t, `{"properties":{"hardwareProfile":{"vmSize":"b"}}}`, "DELETE "+comp+"virtualMachines/web", "DELETE "+h+"/disks/os")
	f.quietly(t, "DELETE "+h+"/disks/data")
}

func TestRiskyGoogle(t *testing.T) {
	const g = "https://www.googleapis.com/compute/v1/projects/p-1"
	const h = "compute.googleapis.com/compute/v1/projects/p-1"
	const z = h + "/zones/europe-west3-a"
	status := "RUNNING"
	key := `{"type":"service_account","project_id":"p-1","client_email":"a@b","private_key":` + quoted(rsaKey(t)) + `}`
	p, f := dial(t, imports.Cloud{Kind: imports.Google, Secret: key}, map[string]any{
		"POST oauth2.googleapis.com/token":   jso{"access_token": "x", "expires_in": 3600},
		"GET " + h + "/aggregated/instances": jso{},
		"GET " + z + "/instances/web": func(url.Values, string) any {
			return jso{"id": "777", "name": "web", "status": status, "zone": g + "/zones/europe-west3-a", "tags": jso{"items": []string{"virtomir-web"}}, "networkInterfaces": []jso{{"network": g + "/global/networks/default"}}}
		},
		"GET " + z + "/machineTypes":                                      jso{"items": []jso{{"name": "e2-micro", "guestCpus": 2, "memoryMb": 1024}, {"name": "a2-gpu", "accelerators": []jso{{"guestAcceleratorCount": 1}}}}},
		"GET " + h + "/global/images":                                     jso{},
		"GET " + h + "/regions/europe-west3/subnetworks":                  jso{"items": []jso{{"name": "b", "network": "x/n"}, {"name": "default", "network": "x/default"}}},
		"GET cloudbilling.googleapis.com/v1/services/6F81-5844-456A/skus": 403,
		"GET " + h + "/global/firewalls": jso{"items": []jso{{"name": "everybody", "network": g + "/global/networks/default", "allowed": []jso{{"IPProtocol": "tcp"}}, "sourceRanges": []string{"0.0.0.0/0"}},
			{"name": "virtomir-web-1", "network": g + "/global/networks/default", "allowed": []jso{{"IPProtocol": "tcp"}}, "sourceRanges": []string{"0.0.0.0/0"}, "targetTags": []string{"virtomir-web"}}}},
	})
	f.lax = true
	ctx := t.Context()
	ok(t, p.Check(ctx))
	// Without the price list everything else still works.
	if o := must(p.Offer(ctx, "europe-west3-a")); len(o.Sizes) != 1 || o.Sizes[0].Monthly != 0 || o.Networks[0].ID != "default" {
		t.Errorf("%+v", o)
	}
	const m = "europe-west3-a~web"
	refused(t, p.Resize(ctx, m, "e2-small", quiet))
	refused(t, p.Revoke(ctx, m, "everybody"))
	status = "TERMINATED"
	ok(t, p.Resize(ctx, m, "e2-small", quiet))
	ok(t, p.(Grower).Grow(ctx, m, "web", 30))
	ok(t, p.Delete(ctx, m))
	f.quietly(t, "firewalls/everybody")
	f.changed(t, `setMachineType {"machineType":"zones/europe-west3-a/machineTypes/e2-small"}`, `disks/web/resize {"sizeGb":"30"}`, "DELETE "+z+"/instances/web", "firewalls/virtomir-web-1")
	if _, name, err := p.(Copier).CopyFrom(ctx, m); err != nil || name != "777" {
		t.Error(name, err)
	}
}

func quoted(s string) string { return `"` + strings.ReplaceAll(s, "\n", `\n`) + `"` }

func TestRiskyAWS(t *testing.T) {
	state := "running"
	const r = "EC2 eu-central-1 "
	inst := func(url.Values, string) any {
		return `<r><reservationSet><item><instancesSet><item><instanceId>i-1</instanceId><instanceState><name>` + state + `</name></instanceState></item></instancesSet></item></reservationSet></r>`
	}
	to := func(s string) any { return func(url.Values, string) any { state = s; return `<r/>` } }
	p, f := dial(t, imports.Cloud{Kind: imports.AWS, Region: "eu-central-1", ID: "AKIA"}, map[string]any{
		r + "DescribeRegions": `<r><regionInfo><item><regionName>eu-central-1</regionName></item></regionInfo></r>`, r + "DescribeInstances": inst, r + "StartInstances": to("running"), r + "StopInstances": to("stopped"),
		r + "RebootInstances": `<r/>`, r + "ModifyInstanceAttribute": `<r/>`, r + "ModifyVolume": `<r/>`,
	})
	ctx := t.Context()
	const m = "eu-central-1~i-1"
	ok(t, p.Check(ctx))
	if rs := must(p.Regions(ctx)); len(rs) != 1 || !strings.Contains(rs[0].Name, "Frankfurt") {
		t.Error(rs)
	}
	refused(t, p.Resize(ctx, m, "t3.small", quiet))
	ok(t, p.Power(ctx, m, "reboot"))
	ok(t, p.Power(ctx, m, "poweroff"))
	ok(t, p.Resize(ctx, m, "t3.small", quiet))
	ok(t, p.(Grower).Grow(ctx, m, "vol-1", 30))
	ok(t, p.Power(ctx, m, "start"))
	f.changed(t, "StopInstances … Force=true", "InstanceType.Value=t3.small", "Size=30 … VolumeId=vol-1", "StartInstances")
}

func TestRiskyOracle(t *testing.T) {
	const h = "iaas.eu-frankfurt-1.oraclecloud.com/20160918"
	const id = "ocid1.instance.oc1.x"
	state, life, group, gone := "RUNNING", "EPHEMERAL", mark+"-"+id, false
	addr := "pub1"
	p, f := dial(t, imports.Cloud{Kind: imports.Oracle, Region: "eu-frankfurt-1", Tenant: "t", ID: "u", Project: "c", Fingerprint: strings.Repeat("aa:", 15) + "aa", Secret: rsaKey(t)}, map[string]any{
		"GET " + h + "/instances": []jso{},
		"GET " + h + "/instances/" + id: func(url.Values, string) any {
			if gone {
				return 404
			}
			return jso{"id": id, "displayName": "web", "lifecycleState": state, "shape": "VM.Standard.E5.Flex", "shapeConfig": jso{"ocpus": 1, "memoryInGBs": 8}}
		},
		"POST " + h + "/instances/" + id: func(q url.Values, _ string) any {
			state = map[string]string{"START": "RUNNING"}[q.Get("action")]
			if state == "" {
				state = "STOPPED"
			}
			return jso{}
		},
		"DELETE " + h + "/instances/" + id: func(url.Values, string) any { gone = true; return "" },
		"GET " + h + "/images/i":           jso{"id": "i"},
		"GET " + h + "/vnicAttachments":    []jso{{"instanceId": id, "vnicId": "vnic1", "lifecycleState": "ATTACHED"}},
		"GET " + h + "/vnics/vnic1":        jso{"id": "vnic1", "subnetId": "s", "nsgIds": []string{"nsg1"}},
		"GET " + h + "/privateIps":         []jso{{"id": "pip1", "isPrimary": true}},
		"POST " + h + "/publicIps/actions/getByPrivateIpId": func(url.Values, string) any {
			if addr == "" {
				return 404
			}
			return jso{"id": addr, "lifetime": life}
		},
		"DELETE " + h + "/publicIps/pub1": func(url.Values, string) any { addr = ""; return "" },
		"GET " + h + "/subnets/s":         jso{"securityListIds": []string{}},
		"GET " + h + "/networkSecurityGroups/nsg1": func(url.Values, string) any {
			return jso{"id": "nsg1", "displayName": group, "freeformTags": jso{mark: strings.TrimPrefix(group, mark+"-")}}
		},
		"GET " + h + "/networkSecurityGroups/nsg1/securityRules": []jso{{"id": "r1", "direction": "INGRESS", "protocol": "6", "source": "0.0.0.0/0"}},
		"POST " + h + "/vcns":             jso{"id": "vcn1", "defaultRouteTableId": "rt1", "lifecycleState": "AVAILABLE"},
		"POST " + h + "/internetGateways": jso{"id": "gw1"},
		"POST " + h + "/subnets":          jso{"id": "sub1", "lifecycleState": "AVAILABLE"},
		"POST " + h + "/instances":        jso{"id": id},
	})
	f.lax = true
	ctx := t.Context()
	ok(t, p.Check(ctx))
	must(p.Create(ctx, New{Name: "web", Region: "AD-1", Size: "VM.Standard.E5.Flex:1:8", Image: "i", Network: "new", SSHKey: testKey, Start: true}, quiet))
	f.changed(t, `routeTables/rt1 … "networkEntityId":"gw1"`, `"subnetId":"sub1"`)
	refused(t, p.Resize(ctx, id, "VM.Standard.E5.Flex:2:16", quiet))
	ok(t, p.Power(ctx, id, "shutdown"))
	ok(t, p.Resize(ctx, id, "VM.Standard.E5.Flex:2:16", quiet))
	ok(t, p.Revoke(ctx, id, "r1"))
	ok(t, p.(Fixer).Fix(ctx, id, true))
	ok(t, p.(Grower).Grow(ctx, id, "ocid1.bootvolume.oc1.x", 60))
	f.changed(t, `"shapeConfig":{"memoryInGBs":16,"ocpus":2}`, `removeSecurityRules {"securityRuleIds":["r1"]}`, "DELETE "+h+"/publicIps/pub1", `/publicIps { … "lifetime":"RESERVED","privateIpId":"pip1"`, `bootVolumes/ocid1.bootvolume.oc1.x {"sizeInGBs":60}`)
	ok(t, p.Delete(ctx, id))
	f.changed(t, "DELETE "+h+"/instances/"+id, "DELETE "+h+"/networkSecurityGroups/nsg1")
	if err := p.Power(ctx, "ocid1.instance.oc1.x/../y", "start"); !errors.Is(err, ErrGone) {
		t.Error("a path as an ID", err)
	}
}

func TestRiskyDigitalOceanAndHetzner(t *testing.T) {
	const h = "api.digitalocean.com/v2"
	p, f := dial(t, imports.Cloud{Kind: imports.DigitalOcean}, map[string]any{
		"GET " + h + "/droplets":             jso{"droplets": []jso{}},
		"GET " + h + "/regions":              jso{"regions": []jso{{"slug": "fra1", "name": "Frankfurt 1", "available": true}, {"slug": "nyc1", "available": false}}},
		"GET " + h + "/sizes":                jso{"sizes": []jso{{"slug": "a", "available": true, "regions": []string{"fra1"}}, {"slug": "b", "regions": []string{"fra1"}}}},
		"GET " + h + "/images":               jso{"images": []jso{{"id": 1, "name": "13", "distribution": "Debian", "regions": []string{"fra1"}}}},
		"GET " + h + "/vpcs":                 jso{"vpcs": []jso{}},
		"POST " + h + "/volumes/vol/actions": jso{"action": jso{"id": 1, "status": "completed"}},
		"GET " + h + "/droplets/42":          jso{"droplet": jso{"id": 42, "region": jso{"slug": "fra1"}}},
	})
	f.lax = true
	ctx := t.Context()
	ok(t, p.Check(ctx))
	if o := must(p.Offer(ctx, "fra1")); len(o.Sizes) != 1 || o.Networks[0].ID != "default" {
		t.Errorf("%+v", o)
	}
	if rs := must(p.Regions(ctx)); len(rs) != 1 {
		t.Error(rs)
	}
	refused(t, p.(Grower).Grow(ctx, "42", "", 9))
	ok(t, p.(Grower).Grow(ctx, "42", "vol", 90))
	f.changed(t, `volumes/vol/actions {"region":"fra1","size_gigabytes":90,"type":"resize"}`)

	const z = "api.hetzner.cloud/v1"
	p, f = dial(t, imports.Cloud{Kind: imports.Hetzner}, map[string]any{"GET " + z + "/servers": jso{"servers": []jso{}}, "GET " + z + "/locations": jso{"locations": []jso{{"name": "fsn1", "city": "Falkenstein"}}}})
	f.lax = true
	ok(t, p.Check(ctx))
	if rs := must(p.Regions(ctx)); len(rs) != 1 {
		t.Error(rs)
	}
	refused(t, p.(Grower).Grow(ctx, "42", "", 9))
	ok(t, p.(Grower).Grow(ctx, "42", "8", 90))
	f.changed(t, `volumes/8/actions/resize {"size":90}`)
}
