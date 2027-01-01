package clouds

// Machines that are made from a copy of one that came from here.

import (
	"encoding/json"
	"testing"

	"github.com/onurbaydas/virtomir/internal/imports"
)

func TestAzureFromCopy(t *testing.T) {
	const h = "management.azure.com/subscriptions/s-1"
	const rg = h + "/resourceGroups/RG/providers/"
	const at = "/subscriptions/s-1/resourceGroups/RG/providers/Microsoft.Compute/disks/"
	mine := map[string]string{"made-by": "virtomir"}
	disks := []jso{
		{"id": at + "web-9-1", "name": "web-9-1", "location": "westeurope", "tags": mine, "properties": jso{}},
		{"id": at + "web-9-0", "name": "web-9-0", "location": "westeurope", "tags": mine, "properties": jso{"osType": "Windows", "securityProfile": jso{"securityType": "TrustedLaunch"}}},
		{"id": at + "theirs-0", "name": "theirs-0", "location": "westeurope", "properties": jso{"osType": "Linux"}},
	}
	p, f := dial(t, imports.Cloud{Kind: imports.Azure, Region: "westeurope", Tenant: "t-1", ID: "c-1", Project: "s-1", Group: "RG"}, map[string]any{
		"POST login.microsoftonline.com/t-1/oauth2/v2.0/token": jso{"access_token": "x", "expires_in": 3600},
		"GET " + rg + "Microsoft.Compute/disks":                jso{"value": disks},
	})
	f.lax, f.absent = true, "/disks/spare-"
	n := New{Name: "spare", Region: "westeurope", Size: "s", Image: at + "theirs-0", Network: "n", Start: true}
	f.routes["GET "+rg+"Microsoft.Compute/virtualMachines/spare"] = 404
	for _, x := range []string{"networkSecurityGroups/virtomir-spare", "publicIPAddresses/spare-ip", "networkInterfaces/spare-nic"} {
		f.routes["GET "+rg+"Microsoft.Network/"+x] = 404
	}
	_, err := p.Create(t.Context(), n, quiet)
	refused(t, err) // not one of ours
	n.Image = at + "web-9-0"
	must(p.Create(t.Context(), n, quiet))
	f.changed(t, `"sourceResourceId":"`+at+`web-9-0"`, `"sourceResourceId":"`+at+`web-9-1"`, `"securityType":"TrustedLaunch" … "dataDisks":[{"createOption":"Attach" … "lun":0 … "osType":"Windows"`)
	f.quietly(t, `"osProfile"`)
	f.quietly(t, `web-9-0 `)
}

func TestGoogleFromCopy(t *testing.T) {
	key, _ := json.Marshal(map[string]string{"type": "service_account", "project_id": "p-1", "client_email": "a@b", "private_key": rsaKey(t)})
	const h = "compute.googleapis.com/compute/v1/projects/p-1"
	p, f := dial(t, imports.Cloud{Kind: imports.Google, Secret: string(key)}, map[string]any{
		"POST oauth2.googleapis.com/token":        jso{"access_token": "x", "expires_in": 3600},
		"GET " + h + "/global/images/web-9":       jso{"description": "From VirtoMir"},
		"GET " + h + "/global/images/web-9-1":     jso{"description": "From VirtoMir"},
		"GET " + h + "/global/images/web-9-2":     jso{"description": "somebody else's"},
		"GET " + h + "/global/firewalls":          jso{},
		"POST " + h + "/zones/z-a/instances":      jso{"status": "DONE"},
		"GET " + h + "/zones/z-a/instances/spare": jso{"id": "1", "name": "spare", "status": "RUNNING", "networkInterfaces": []jso{{"name": "nic0", "network": "global/networks/default"}}},
	})
	f.lax = true
	must(p.Create(t.Context(), New{Name: "spare", Region: "z-a", Size: "e2-micro", Image: "p-1/web-9", Network: "default", Start: true}, quiet))
	f.changed(t, `"boot":true … "sourceImage":"projects/p-1/global/images/web-9"}},{"autoDelete":true … images/web-9-1"}}]`)
}
