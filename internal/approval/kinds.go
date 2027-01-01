package approval

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/url"
	"slices"
	"strings"
)

// Kind is a sort of action the admin can put behind a second person.
type Kind struct {
	ID    string `json:"id"`
	Title string `json:"title"`
	Hint  string `json:"hint"`
	// Always: held whenever approvals are on, and not to choose.
	Always bool `json:"always,omitempty"`

	rules []rule
}

// rule is one route, as the API's mux knows it. The mux itself says which route a request
// takes, so no spelling of the path (%2F, dots, double slashes) gets around a rule. when nil:
// always.
type rule struct {
	pattern string
	when    func(q url.Values, body []byte) bool
}

func on(patterns ...string) []rule {
	out := make([]rule, len(patterns))
	for i, p := range patterns {
		m, path, _ := strings.Cut(p, " ")
		out[i] = rule{pattern: m + " /api/v1" + path}
	}
	return out
}

func when(pattern string, f func(url.Values, []byte) bool) rule {
	r := on(pattern)[0]
	r.when = f
	return r
}

// reads decodes a body the way the handlers do. What cannot be read counts as risky: the
// handler refuses it anyway.
func reads[T any](risky func(T) bool) func(url.Values, []byte) bool {
	return func(_ url.Values, body []byte) bool {
		var v T
		if json.NewDecoder(bytes.NewReader(body)).Decode(&v) != nil {
			return true
		}
		return risky(v)
	}
}

// KindPolicy is changing the rules of approvals themselves.
const KindPolicy = "policy"

// Kinds in the order they are shown.
var Kinds = []Kind{
	{ID: "machine", Title: "Delete machines", Hint: "Virtual machines, containers and Kubernetes clusters, here and on other hypervisors", rules: on(
		"DELETE /domains/{uuid}", "DELETE /hypervisors/{hv}/machines/{id}", "DELETE /containers/{engine}/{id}", "DELETE /k8s/clusters/{id}", "DELETE /away/clusters/{id}/{ns}/{kind}/{name}", "DELETE /away/services/{id}", "DELETE /desktops/pools/{id}",
		"DELETE /instant/sessions/{id}")},
	{ID: "disk", Title: "Delete disks and pools", Hint: "Volumes, files and pools, and machines deleted with their disks", rules: append(on(
		"DELETE /storage/pools/{pool}/volumes/{vol}", "DELETE /storage/pools/{pool}/files", "DELETE /storage/pools/{pool}", "DELETE /storage/nvme/exports/{id}",
		"DELETE /ceph/pools/{name}", "DELETE /engines/{engine}/volumes/{name}", "DELETE /s3/buckets/{name}",
		"POST /engines/{engine}/prune/{what}",
		"POST /disk-keys/keys/{id}/destroy", "DELETE /domains/{uuid}/encryption/{target}/old"),
		when("DELETE /domains/{uuid}", func(q url.Values, _ []byte) bool { return q.Get("storage") == "remove" }))},
	{ID: "backup", Title: "Delete backups and snapshots", Hint: "And changing or removing the schedules and the place that keep them", rules: append(on(
		"DELETE /backups", "DELETE /domains/{uuid}/snapshots/{name}", "DELETE /hypervisors/{hv}/machines/{id}/snapshots/{name}",
		"DELETE /schedules/{id}", "DELETE /standby/plans/{uuid}", "PUT /backups/settings", "PUT /offsite", "DELETE /storage/zfs/replications/{id}", "DELETE /journals/copies/{uuid}"),
		when("DELETE /domains/{uuid}/journal", func(q url.Values, _ []byte) bool { return q.Get("data") == "true" }),
		when("PUT /schedules", reads(func(v struct {
			ID string `json:"id"`
		}) bool {
			return v.ID != ""
		})))},
	{ID: "restore", Title: "Go back over a machine", Hint: "Reverting to a snapshot, starting or reversing a replica, failover: what is there now is lost", rules: on(
		"POST /domains/{uuid}/snapshots/{name}/revert", "POST /hypervisors/{hv}/machines/{id}/snapshots/{name}/revert",
		"POST /storage/zfs/replicas/{uuid}/start", "POST /storage/zfs/replicas/{uuid}/reverse",
		"POST /env-trials/{id}/revert", "POST /domains/{uuid}/journal/back", "POST /dr/plans/{id}/failover", "POST /dr/plans/{id}/failback", "POST /servers/{server}/databases/{engine}/restore")},
	{ID: "firewall-off", Title: "Switch firewalls off", Hint: "A machine's firewall off, or a rule set deleted or taken off a machine. A rule that lets everything in does the same: choose “Change firewalls” to hold that too", rules: append(on(
		"DELETE /network-acls/{id}", "DELETE /network-acls/{id}/machines/{uuid}", "DELETE /sdn/security-groups/{id}", "DELETE /sdn/security-groups/{id}/ports/{port}",
		"DELETE /traffic/segments/{tag}", "POST /traffic/segments/{tag}/watch"),
		when("PUT /domains/{uuid}/firewall", reads(func(v struct {
			Enabled bool `json:"enabled"`
		}) bool {
			return !v.Enabled
		})))},
	{ID: "firewall", Title: "Change firewalls", Hint: "Every change of a machine's rules, of shared rule sets and of security groups", rules: on(
		"PUT /domains/{uuid}/firewall", "POST /network-acls", "PUT /network-acls/{id}", "DELETE /network-acls/{id}", "PUT /network-acls/{id}/machines/{uuid}", "DELETE /network-acls/{id}/machines/{uuid}",
		"POST /hypervisors/{hv}/machines/{id}/firewall", "DELETE /hypervisors/{hv}/machines/{id}/firewall/{rule}",
		"POST /sdn/security-groups", "PUT /sdn/security-groups/{id}", "DELETE /sdn/security-groups/{id}",
		"POST /sdn/security-groups/{id}/rules", "DELETE /sdn/security-groups/{id}/rules/{rule}", "POST /sdn/security-groups/{id}/ports", "DELETE /sdn/security-groups/{id}/ports/{port}",
		"POST /port-forwards", "PUT /port-forwards/{id}",
		"PUT /traffic/tags/{id}", "PUT /traffic/segments/{tag}", "DELETE /traffic/segments/{tag}", "POST /traffic/segments/{tag}/enforce", "POST /traffic/segments/{tag}/watch", "POST /traffic/proposals/{uuid}/apply")},
	{ID: "connections", Title: "Ways into servers", Hint: "Private networks between servers, tunnels to other firewalls, sites published to the Internet, and deleting tunnels. New devices and tunnels are not held: their key is shown only once, in the answer", rules: on(
		"POST /connections/networks", "DELETE /connections/networks/{network}", "PUT /connections/networks/{network}/members", "DELETE /connections/networks/{network}/members/{server}",
		"PUT /connections/proxies", "DELETE /connections/proxies/{proxy}", "DELETE /connections/tunnels/{tunnel}",
		"PUT /connections/gateways", "DELETE /connections/gateways/{gateway}", "PUT /connections/tailnets", "DELETE /connections/tailnets/{server}",
		"PUT /connections/services", "DELETE /connections/services/{service}")},
	{ID: "access", Title: "Users, roles and permissions", Hint: "Sign-in settings, permissions, projects and quotas, other people's second factor, accounts on servers, cluster members", rules: on(
		"PUT /signin-config", "POST /permissions", "PUT /permissions/{id}", "DELETE /permissions/{id}", "POST /access/timed",
		"DELETE /twofactor/users/{user}", "PUT /quotas", "POST /projects", "PUT /projects/{id}", "DELETE /projects/{id}",
		"POST /cluster/invite", "POST /cluster/join", "DELETE /cluster/members/{id}",
		"POST /servers/{server}/users", "PUT /servers/{server}/users/{user}", "DELETE /servers/{server}/users/{user}",
		"POST /servers/{server}/users/{user}/keys", "POST /servers/{server}/users/{user}/keys/delete", "PUT /servers/{server}/groups/{group}", "DELETE /servers/{server}/groups/{group}")},
	{ID: "raw", Title: "Raw definitions and commands", Hint: "XML and QEMU arguments, commands and files inside machines and on servers. With these an admin gets around the other rules; a shell or console does too, and is not held", rules: on(
		"PUT /domains/{uuid}/xml", "PUT /domains/{uuid}/qemu-args", "PUT /networks/{name}/xml", "PUT /storage/pools/{pool}/xml",
		"POST /domains/{uuid}/guest/exec", "PUT /domains/{uuid}/guest/files", "POST /domains/{uuid}/guest/password",
		"POST /servers/{server}/run", "PUT /servers/{server}/text", "POST /servers/{server}/files", "POST /env-trials/{id}/apply")},
	{ID: "watch", Title: "What watches over all this", Hint: "Where the activity log and the alerts go", rules: on(
		"PUT /activity/siem", "PUT /alerts/config")},
	{ID: KindPolicy, Title: "The approval rules", Hint: "Changing or switching off what is on this page", Always: true, rules: on("PUT /approvals/policy")},
}

// KindsOf are the kinds of a request that takes the route pattern.
func KindsOf(pattern string, q url.Values, body []byte) []string {
	if m, _, _ := strings.Cut(pattern, " "); m == http.MethodGet || m == http.MethodHead {
		return nil
	}
	var out []string
	for _, k := range Kinds {
		if slices.ContainsFunc(k.rules, func(r rule) bool { return r.pattern == pattern && (r.when == nil || r.when(q, body)) }) {
			out = append(out, k.ID)
		}
	}
	return out
}

// Watched tells whether a route can be of any kind: only then its body has to be read first.
func Watched(pattern string) bool {
	for _, k := range Kinds {
		if slices.ContainsFunc(k.rules, func(r rule) bool { return r.pattern == pattern }) {
			return true
		}
	}
	return false
}

// Patterns are the routes the kinds name (a test looks whether they exist).
func Patterns() []string {
	var out []string
	for _, k := range Kinds {
		for _, r := range k.rules {
			out = append(out, r.pattern)
		}
	}
	slices.Sort(out)
	return slices.Compact(out)
}

func kindByID(id string) (Kind, bool) {
	i := slices.IndexFunc(Kinds, func(k Kind) bool { return k.ID == id })
	if i < 0 {
		return Kind{}, false
	}
	return Kinds[i], true
}

// TitleOf a kind.
func TitleOf(id string) string { k, _ := kindByID(id); return k.Title }
