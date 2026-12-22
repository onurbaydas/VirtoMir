package ceph

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
)

// CephFS lists the file systems of the cluster.
func CephFS(ctx context.Context, r Runner) ([]string, error) {
	raw, err := r.Run(ctx, "ceph", "fs", "ls", "--format", "json")
	if err != nil {
		return nil, missing(err, "The ceph command")
	}
	var list []struct {
		Name string `json:"name"`
	}
	if err := json.Unmarshal(raw, &list); err != nil {
		return nil, fmt.Errorf("ceph fs ls: %w", err)
	}
	out := []string{}
	for _, f := range list {
		out = append(out, f.Name)
	}
	return out, nil
}

// CephFSAccess returns a user and key that may read and write a file system, which is made
// first when it does not exist (cephadm starts its metadata servers).
func CephFSAccess(ctx context.Context, r Runner, name string) (user, key string, err error) {
	if !poolName.MatchString(name) {
		return "", "", invalidf("the file system needs a name of letters, digits, '.', '_' and '-'")
	}
	have, err := CephFS(ctx, r)
	if err != nil {
		return "", "", err
	}
	exists := false
	for _, h := range have {
		exists = exists || h == name
	}
	if !exists {
		if err := run(ctx, r, "fs", "volume", "create", name); err != nil {
			return "", "", err
		}
	}
	user = "virtomir-" + name
	if err := run(ctx, r, "fs", "authorize", name, "client."+user, "/", "rw"); err != nil {
		return "", "", err
	}
	raw, err := r.Run(ctx, "ceph", "auth", "get-key", "client."+user)
	return user, strings.TrimSpace(string(raw)), err
}
