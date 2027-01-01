package imports

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// The second copy to AWS sends what changed, empties what is empty now, and starts over when
// the first is gone there.
func TestAWSChangesOnly(t *testing.T) {
	type snap struct {
		parent string
		put    map[int64][]byte
	}
	snaps, order, deleted := map[string]*snap{}, []string{}, []string{}
	fakeCloud(t, func(w http.ResponseWriter, r *http.Request, body []byte) {
		if r.URL.Host == "ec2.eu-central-1.amazonaws.com" {
			q, _ := url.ParseQuery(string(body))
			switch q.Get("Action") {
			case "DescribeSnapshots":
				fmt.Fprint(w, `<R><snapshotSet><item><status>completed</status></item></snapshotSet></R>`)
			case "RegisterImage":
				fmt.Fprintf(w, `<R><imageId>ami-%d</imageId></R>`, len(order))
			case "DeregisterImage", "DeleteSnapshot":
				if id := q.Get("ImageId") + q.Get("SnapshotId"); id == "snap-gone" {
					w.WriteHeader(400)
					fmt.Fprint(w, `<Response><Errors><Error><Code>InvalidSnapshot.NotFound</Code></Error></Errors></Response>`)
				} else {
					deleted = append(deleted, id)
					fmt.Fprint(w, `<R/>`)
				}
			}
			return
		}
		p := strings.Split(strings.Trim(r.URL.Path, "/"), "/")
		switch {
		case r.Method == http.MethodPost && len(p) == 1:
			var ask struct{ ParentSnapshotId string } //nolint:revive // as AWS writes it
			_ = json.Unmarshal(body, &ask)
			if ask.ParentSnapshotId != "" && snaps[ask.ParentSnapshotId] == nil {
				w.WriteHeader(404)
				return
			}
			id := fmt.Sprintf("snap-%d", len(order))
			snaps[id], order = &snap{ask.ParentSnapshotId, map[int64][]byte{}}, append(order, id)
			jsonTo(w, map[string]any{"SnapshotId": id, "BlockSize": ebsBlock})
		case r.Method == http.MethodPut:
			n, _ := strconv.ParseInt(p[3], 10, 64)
			snaps[p[1]].put[n] = body
		}
	})
	disk := sample(4 * ebsBlock)
	m := Outgoing{Name: "web", Arch: "x86_64", Disks: []OutgoingDisk{{Name: "vda", Size: int64(len(disk)), R: bytes.NewReader(disk)}}}
	whole := []Run{{0, int64(len(disk))}}
	for i := range 4 {
		disk[i*ebsBlock] = 1 // none is empty
	}
	m.Disks[0].Data = whole
	acc := Cloud{Name: "a", Kind: AWS, Region: "eu-central-1", ID: "AKID", Secret: "S"}
	first, err := ExportMade(t.Context(), acc, m, nil, hush)
	if err != nil || len(snaps["snap-0"].put) != 4 || first.Image != "ami-1" || !slices.Equal(first.Parts, []string{"ami-1", "snap-0"}) {
		t.Fatalf("%+v %v", first, err)
	}

	disk[ebsBlock] = 2                         // block 1 changed
	clear(disk[2*ebsBlock : 3*ebsBlock])       // block 2 holds zeros
	m.Disks[0].Data = []Run{{0, 3 * ebsBlock}} // block 3 is a hole now
	second, err := ExportMade(t.Context(), acc, m, first.Known, hush)
	if err != nil {
		t.Fatal(err)
	}
	s := snaps["snap-1"]
	if s.parent != "snap-0" || len(s.put) != 3 || s.put[0] != nil || !allZero(s.put[2]) || !allZero(s.put[3]) || s.put[1][0] != 2 {
		t.Errorf("parent %q, %d blocks sent", s.parent, len(s.put))
	}
	if k := second.Known["vda"]; len(k.Sums) != 2 || k.Snapshot != "snap-1" {
		t.Errorf("%d known", len(k.Sums))
	}

	delete(snaps, "snap-1")
	if _, err = ExportMade(t.Context(), acc, m, second.Known, hush); err != nil || snaps["snap-2"].parent != "" || len(snaps["snap-2"].put) != 2 {
		t.Errorf("without the last copy: %v %+v", err, order)
	}
	first.Parts = append(first.Parts, "snap-gone")
	if err := Discard(t.Context(), acc, first); err != nil || !slices.Equal(deleted, []string{"ami-1", "snap-0"}) {
		t.Errorf("deleted %v: %v", deleted, err)
	}
}
