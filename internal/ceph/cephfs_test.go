package ceph

import (
	"slices"
	"testing"
)

func TestCephFSAccess(t *testing.T) {
	r := &FakeRunner{Answers: map[string]string{"ceph fs ls": `[{"name":"iso"}]`, "ceph auth get-key": "KEY==\n"}}
	user, key, err := CephFSAccess(t.Context(), r, "iso")
	if err != nil || user != "virtomir-iso" || key != "KEY==" || slices.Contains(r.Calls, "ceph fs volume create iso") || !slices.Contains(r.Calls, "ceph fs authorize iso client.virtomir-iso / rw") {
		t.Errorf("%q %q %v %v", user, key, err, r.Calls)
	}
	if _, _, err := CephFSAccess(t.Context(), r, "new"); err != nil || !slices.Contains(r.Calls, "ceph fs volume create new") {
		t.Errorf("%v %v", err, r.Calls)
	}
	n := len(r.Calls)
	if _, _, err := CephFSAccess(t.Context(), r, "--force"); err == nil || len(r.Calls) != n {
		t.Error("an option taken for a name")
	}
}
