package api

import (
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/onurbaydas/virtomir/internal/auth"
)

// confineImage checks a file a caller wants to put into a machine as a disk or as
// removable media, and answers the path to write into the domain XML.
//
// Admins manage the host (they edit a machine's XML as they like) and may name any path.
// Everyone else may only name an existing regular file inside a started file-based storage
// pool, and for a project's machine only inside one of the project's pools: otherwise a
// path could hand the guest a host file, or another tenant's disk image, that the
// datastore browser keeps for admins. The answer is the path with
// every symbolic link resolved, so a link swapped later cannot lead libvirt elsewhere.
func (s *Server) confineImage(id auth.Identity, projectID, p string) (string, error) {
	if p == "" || id.Role >= auth.Admin {
		return p, nil
	}
	refuse := func(format string, a ...any) error {
		return &httpError{status: http.StatusUnprocessableEntity, msg: fmt.Sprintf(format, a...)}
	}
	if !filepath.IsAbs(p) {
		return "", refuse("%s is not a full path. Pick an image from a storage pool.", p)
	}
	real, err := filepath.EvalSymlinks(filepath.Clean(p))
	if err != nil {
		return "", refuse("%s is not in a storage pool. Pick an image from a storage pool.", p)
	}
	pools, err := s.backend.ListPools()
	if err != nil {
		return "", err
	}
	var allowed []string
	restricted := false
	if projectID != "" && s.projects != nil {
		if pr, ok := s.projects.Get(projectID); ok {
			allowed, restricted = pr.StoragePools, true
		}
	}
	for _, pool := range pools {
		switch {
		case pool.Type != "dir" && pool.Type != "fs" && pool.Type != "netfs", !pool.Active, pool.Path == "":
			continue
		case restricted && !slices.Contains(allowed, pool.Name):
			continue
		}
		root, err := filepath.EvalSymlinks(pool.Path)
		if err != nil || !within(root, real) {
			continue
		}
		fi, err := os.Stat(real)
		if err != nil || !fi.Mode().IsRegular() {
			return "", refuse("%s is not an image file.", p)
		}
		return real, nil
	}
	if restricted {
		return "", refuse("%s is not in a storage pool of project %s. Pick an image from one of its pools.", p, projectID)
	}
	return "", refuse("%s is not in a started storage pool. Pick an image from a storage pool.", p)
}

// within reports whether path lies strictly inside dir; both are clean absolute paths.
func within(dir, path string) bool {
	rel, err := filepath.Rel(dir, path)
	return err == nil && rel != "." && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) && !filepath.IsAbs(rel)
}
