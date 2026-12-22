package vmware

// vSphere content libraries: their OVF templates and appliances go through the OVA import of
// this host, streamed as the archive it reads.

import (
	"archive/tar"
	"context"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"path"
	"slices"
	"strings"
	"time"

	"github.com/vmware/govmomi/vapi/library"
	"github.com/vmware/govmomi/vapi/rest"
)

// LibraryItem is something of a content library that can become a machine here.
type LibraryItem struct {
	ID        string `json:"id"`
	Name      string `json:"name"`
	Library   string `json:"library"`
	SizeBytes int64  `json:"sizeBytes"`
	// Blocked says why it cannot be imported ("" when it can).
	Blocked string `json:"blocked,omitempty"`
}

// vapi signs in to the REST side of a vCenter.
func vapi(ctx context.Context, c Connection) (*library.Manager, *rest.Client, func(), error) {
	if c.ESXi {
		return nil, nil, nil, invalidf("Content libraries belong to vCenter; this connection is to a single ESXi host.")
	}
	cl, done, err := dial(ctx, c)
	if err != nil {
		return nil, nil, nil, err
	}
	rc := rest.NewClient(cl.Client)
	if err := rc.Login(ctx, url.UserPassword(c.Username, c.Password)); err != nil {
		done()
		return nil, nil, nil, redact(err, c.Password)
	}
	return library.NewManager(rc), rc, func() {
		after, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
		defer cancel()
		_ = rc.Logout(after)
		done()
	}, nil
}

// Libraries lists the machines in the content libraries.
func Libraries(ctx context.Context, c Connection) ([]LibraryItem, error) {
	m, _, done, err := vapi(ctx, c)
	if err != nil {
		return nil, err
	}
	defer done()
	libs, err := m.GetLibraries(ctx)
	if err != nil {
		return nil, redact(err, c.Password)
	}
	out := []LibraryItem{}
	for _, l := range libs {
		items, err := m.GetLibraryItems(ctx, l.ID)
		if err != nil {
			return nil, redact(err, c.Password)
		}
		for _, i := range items {
			x := LibraryItem{ID: i.ID, Name: i.Name, Library: l.Name, SizeBytes: i.Size}
			switch i.Type {
			case library.ItemTypeOVF:
			case library.ItemTypeVMTX:
				x.Blocked = "It is a VM template: import it from the list of machines."
			default:
				continue // ISOs and other files
			}
			out = append(out, x)
		}
	}
	slices.SortFunc(out, func(a, b LibraryItem) int { return strings.Compare(a.Library+"\x00"+a.Name, b.Library+"\x00"+b.Name) })
	return out, nil
}

// ReadLibraryItem hands the item over as an OVA: the descriptor first, then its disks.
func ReadLibraryItem(ctx context.Context, c Connection, id string, report func(string), use func(io.Reader) error) error {
	m, rc, done, err := vapi(ctx, c)
	if err != nil {
		return err
	}
	defer done()
	session, err := m.CreateLibraryItemDownloadSession(ctx, library.Session{LibraryItemID: id})
	if err != nil {
		return redact(err, c.Password)
	}
	defer func() {
		after, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
		defer cancel()
		_ = m.DeleteLibraryItemDownloadSession(after, session)
	}()
	files, err := m.ListLibraryItemDownloadSessionFile(ctx, session)
	if err != nil {
		return redact(err, c.Password)
	}
	slices.SortStableFunc(files, func(a, b library.DownloadFile) int {
		first := func(f library.DownloadFile) int {
			if strings.HasSuffix(strings.ToLower(f.Name), ".ovf") {
				return 0
			}
			return 1
		}
		return first(a) - first(b)
	})
	pr, pw := io.Pipe()
	go func() { pw.CloseWithError(packLibrary(ctx, m, rc, session, files, pw, report)) }()
	err = use(pr)
	pr.CloseWithError(context.Canceled) // whoever still writes stops
	return redact(err, c.Password)
}

func packLibrary(ctx context.Context, m *library.Manager, rc *rest.Client, session string, files []library.DownloadFile, w io.Writer, report func(string)) error {
	t := tar.NewWriter(w)
	for i, f := range files {
		report(fmt.Sprintf("vCenter prepares file %d of %d", i+1, len(files)))
		if _, err := m.PrepareLibraryItemDownloadSessionFile(ctx, session, f.Name); err != nil {
			return err
		}
		for {
			got, err := m.GetLibraryItemDownloadSessionFile(ctx, session, f.Name)
			if err != nil {
				return err
			}
			if got.Status == "PREPARED" && got.DownloadEndpoint != nil {
				got.Size = max(got.Size, f.Size)
				f = *got
				break
			}
			if err := sleep(ctx, time.Second); err != nil {
				return err
			}
		}
		if err := fetchLibrary(ctx, rc, f, t, fmt.Sprintf("File %d of %d", i+1, len(files)), report); err != nil {
			return err
		}
	}
	return t.Close()
}

func fetchLibrary(ctx context.Context, rc *rest.Client, f library.DownloadFile, t *tar.Writer, what string, report func(string)) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, f.DownloadEndpoint.URI, nil)
	if err != nil {
		return err
	}
	if id := rc.SessionID(); id != "" {
		req.Header.Set("vmware-api-session-id", id)
	}
	return rc.Client.Do(ctx, req, func(res *http.Response) error {
		if res.StatusCode != http.StatusOK {
			return refusedf("vCenter refused the file %s (%s)", f.Name, res.Status)
		}
		size := res.ContentLength
		if size < 0 {
			size = f.Size
		}
		if size <= 0 && res.ContentLength < 0 {
			return refusedf("vCenter does not say how large the file %s is", f.Name)
		}
		if err := t.WriteHeader(&tar.Header{Name: path.Base(f.Name), Mode: 0o600, Size: size, Typeflag: tar.TypeReg}); err != nil {
			return err
		}
		var done int64
		last := time.Now()
		buf := make([]byte, 1<<20)
		for {
			n, err := res.Body.Read(buf)
			if _, werr := t.Write(buf[:n]); werr != nil {
				return werr
			}
			if done += int64(n); time.Since(last) > time.Second {
				last = time.Now()
				report(fmt.Sprintf("%s: %d %%", what, done*100/max(size, 1)))
			}
			if err == io.EOF {
				return nil
			}
			if err != nil {
				return err
			}
		}
	})
}
