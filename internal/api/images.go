package api

import (
	"context"
	"crypto/sha256"
	"crypto/sha512"
	"encoding/hex"
	"errors"
	"hash"
	"io"
	"net/http"
	"os"
	"strings"
	"sync"

	"github.com/onurbaydas/virtomir/internal/images"
	"github.com/onurbaydas/virtomir/internal/virt"
)

// The image catalogue: official cloud images by name. "catalog:<id>" works wherever a new
// machine takes a cloud image (baseImage); the image is downloaded into the machine's pool
// the first time, checked against the distribution's checksum and kept for the next one.

// CatalogImage is one image of GET /api/v1/images.
type CatalogImage struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	// Pools that already hold a build of it (creating a machine there is quicker).
	Pools []string `json:"pools"`
}

func (s *Server) listImages(w http.ResponseWriter, r *http.Request) {
	list, err := s.images.List(r.Context())
	if list == nil && err != nil {
		s.writeError(w, err)
		return
	}
	out := map[string]any{}
	if err != nil { // the admin's own list is broken; the built-in one still works
		out["warning"] = err.Error()
	}
	pools, _ := s.backend.ListPools()
	have := map[string][]virt.Volume{}
	for _, p := range pools {
		if p.Active && filePool(p.Type) {
			have[p.Name], _ = s.backend.ListVolumes(p.Name)
		}
	}
	items := make([]CatalogImage, 0, len(list))
	for _, i := range list {
		c := CatalogImage{ID: i.ID, Name: i.Name, Pools: []string{}}
		for _, p := range pools {
			for _, v := range have[p.Name] {
				if images.IsVolume(i.ID, v.Name) && !v.Writing {
					c.Pools = append(c.Pools, p.Name)
					break
				}
			}
		}
		items = append(items, c)
	}
	out["images"] = items
	s.writeJSON(w, http.StatusOK, out)
}

func filePool(kind string) bool { return kind == "dir" || kind == "fs" || kind == "netfs" }

// catalogImage checks a "catalog:<id>" before anything is started; ok is false for a path.
func (s *Server) catalogImage(ctx context.Context, ref string) (img images.Image, ok bool, err error) {
	id, ok := strings.CutPrefix(ref, images.Prefix)
	if !ok {
		return images.Image{}, false, nil
	}
	img, err = s.images.Get(ctx, id)
	if errors.Is(err, images.ErrUnknown) {
		err = &virt.InvalidError{Message: "The image catalogue has no " + id + " for this host. GET /api/v1/images lists what it has."}
	}
	return img, true, err
}

// imageLocks lets one download of an image into a pool run at a time; the next machine waits
// for it and uses its result.
var imageLocks sync.Map // "pool/id" → chan struct{} (capacity 1)

// imageInPool returns the path of img's newest build in pool, downloading it if needed.
// When the distribution cannot be reached, a build that is already there is used.
func (s *Server) imageInPool(ctx context.Context, img images.Image, pool string, report func(string)) (string, error) {
	l, _ := imageLocks.LoadOrStore(pool+"/"+img.ID, make(chan struct{}, 1))
	lock := l.(chan struct{})
	select {
	case lock <- struct{}{}:
	default:
		report("Waiting for " + img.Name + ", which is being downloaded")
		select {
		case lock <- struct{}{}:
		case <-ctx.Done():
			return "", ctx.Err()
		}
	}
	defer func() { <-lock }()

	vols, err := s.backend.ListVolumes(pool)
	if err != nil {
		return "", err
	}
	build, err := img.Resolve(ctx)
	if err != nil {
		for _, v := range vols {
			if images.IsVolume(img.ID, v.Name) && !v.Writing {
				report(img.Name + ": using the build this pool has, because its publisher cannot be asked for a newer one")
				return v.Path, nil
			}
		}
		return "", errors.New("Could not look up " + img.Name + ": " + err.Error())
	}
	name := build.Volume(img.ID)
	for _, v := range vols {
		if v.Name != name {
			continue
		}
		// A daemon that was stopped in the middle of a download leaves a broken file.
		report("Checking " + img.Name)
		if sum, err := fileSum(ctx, v.Path, build.Sum); err == nil && sum == build.Sum {
			return v.Path, nil
		}
		if err := s.backend.DeleteVolume(pool, name); err != nil {
			return "", err
		}
	}
	report("Downloading " + img.Name)
	if _, err := s.fetchInto(ctx, build.URL, pool, name, build.Sum, func(m string) { report("Downloading " + img.Name + ": " + m) }); err != nil {
		return "", err
	}
	path := ""
	if vols, err = s.backend.ListVolumes(pool); err != nil {
		return "", err
	}
	for _, v := range vols {
		if v.Name == name {
			path = v.Path
		} else if images.IsVolume(img.ID, v.Name) && len(v.UsedBy) == 0 && !v.Writing {
			// Machines hold copies, so an older build is only taking up space.
			if err := s.backend.DeleteVolume(pool, v.Name); err != nil {
				s.log.Warn("older image build stays", "pool", pool, "volume", v.Name, "err", err)
			}
		}
	}
	if path == "" {
		return "", errors.New(name + " is not in pool " + pool + " after its download")
	}
	return path, nil
}

// newSum is the hash a checksum of this length was made with.
func newSum(hexSum string) hash.Hash {
	if len(hexSum) == 2*sha512.Size {
		return sha512.New()
	}
	return sha256.New()
}

func fileSum(ctx context.Context, path, like string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := newSum(like)
	buf := make([]byte, 1<<20)
	for {
		if err := ctx.Err(); err != nil {
			return "", err
		}
		n, err := f.Read(buf)
		h.Write(buf[:n])
		if err == io.EOF {
			return hex.EncodeToString(h.Sum(nil)), nil
		}
		if err != nil {
			return "", err
		}
	}
}
