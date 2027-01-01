package journal

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os/exec"
	"slices"
	"strings"
	"time"
)

// COLO is what QEMU needs to keep a second copy of a running machine, memory included, in step
// on another host ("continue without a restart after a crash").
type COLO struct {
	Version string `json:"version"`
	// Parts of it, and whether this QEMU was built with each.
	Migration   bool `json:"migration"`   // checkpoints of the memory (x-colo)
	Replication bool `json:"replication"` // the disk's side of a checkpoint (block replication)
	Proxy       bool `json:"proxy"`       // comparing the network packets of both copies
	Complete    bool `json:"complete"`
}

// DetectCOLO asks a QEMU binary what it was built with. No machine is started: QEMU runs for a
// moment without one.
func DetectCOLO(ctx context.Context, binary string) (COLO, error) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, binary, "-S", "-no-user-config", "-nodefaults", "-display", "none", "-machine", "none", "-qmp", "stdio")
	cmd.Stdin = strings.NewReader(`{"execute":"qmp_capabilities"}
{"execute":"query-migrate-capabilities","id":"caps"}
{"execute":"qom-list-types","id":"types"}
{"execute":"query-qmp-schema","id":"schema"}
{"execute":"quit"}
`)
	out, err := cmd.Output()
	if err != nil && len(out) == 0 {
		return COLO{}, err
	}
	return readCOLO(out)
}

func readCOLO(out []byte) (COLO, error) {
	var c COLO
	seen := 0
	sc := bufio.NewScanner(bytes.NewReader(out))
	sc.Buffer(nil, 32<<20)
	for sc.Scan() {
		var r struct {
			QMP *struct {
				Version struct{ Package string }
			}
			ID     string
			Return json.RawMessage
		}
		if json.Unmarshal(sc.Bytes(), &r) != nil {
			continue
		}
		if r.QMP != nil {
			c.Version = r.QMP.Version.Package
		}
		var list []struct {
			Capability string
			Name       string
			Values     []string
		}
		if r.ID == "" || json.Unmarshal(r.Return, &list) != nil {
			continue
		}
		seen++
		has := func(name string) bool {
			for _, x := range list {
				if x.Capability == name || x.Name == name || slices.Contains(x.Values, name) {
					return true
				}
			}
			return false
		}
		switch r.ID {
		case "caps":
			c.Migration = has("x-colo")
		case "types":
			c.Proxy = has("colo-compare") && has("filter-rewriter")
		case "schema":
			c.Replication = has("replication")
		}
	}
	if seen < 3 {
		return COLO{}, errors.New("QEMU did not say what it was built with")
	}
	c.Complete = c.Migration && c.Replication && c.Proxy
	return c, nil
}
