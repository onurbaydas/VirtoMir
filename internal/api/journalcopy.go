package api

// A machine's journal kept a second time on another member (internal/journal/copy.go). The
// members speak for themselves here; what a user may do is in journal.go.

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync/atomic"
	"time"

	"github.com/onurbaydas/virtomir/internal/cluster"
	"github.com/onurbaydas/virtomir/internal/journal"
)

const peerJournals = "/api/v1/cluster/peer/journals/"

// journalMembers reaches the other hosts for the journals of this one.
type journalMembers struct{ s *Server }

func (m journalMembers) call(host, uuid, pool string) (*cluster.Peer, string, error) {
	if host == m.s.cluster.SelfID() {
		return nil, "", errors.New("a copy on the same host is no copy")
	}
	p, ok := m.s.PeerFor(host)
	if !ok {
		return nil, "", errors.New("the host that keeps the copy is no longer a member of the cluster")
	}
	return p, peerJournals + url.PathEscape(strings.ToLower(uuid)) + "?pool=" + url.QueryEscape(pool), nil
}

func (m journalMembers) CopyState(ctx context.Context, host, uuid, pool string) (st journal.CopyState, err error) {
	p, path, err := m.call(host, uuid, pool)
	if err != nil {
		return st, err
	}
	ctx, cancel := context.WithTimeout(ctx, 3*time.Minute) // it may have to read a long log first
	defer cancel()
	return st, p.Call(ctx, http.MethodGet, path, nil, &st)
}

func (m journalMembers) DropCopy(ctx context.Context, host, uuid, pool string) error {
	p, path, err := m.call(host, uuid, pool)
	if err != nil {
		return err
	}
	return p.Call(ctx, http.MethodDelete, path, nil, nil)
}

// silence is how long a stream may stand still. A line that died without a word is noticed by
// nothing else.
const silence = 150 * time.Second

func (m journalMembers) SendCopy(ctx context.Context, host, uuid, pool string, write func(io.Writer) error) (st journal.CopyState, err error) {
	p, path, err := m.call(host, uuid, pool)
	if err != nil {
		return st, err
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	still := time.AfterFunc(silence, cancel)
	defer still.Stop()
	pr, pw := io.Pipe()
	wrote := make(chan error, 1)
	go func() {
		err := write(writerFunc(func(b []byte) (int, error) {
			still.Reset(silence)
			return pw.Write(b)
		}))
		_ = pw.CloseWithError(err) // nil: the end
		wrote <- err
	}()
	err = p.Send(ctx, http.MethodPost, path, pr, -1, &st)
	stopped := errors.New("the other host stopped reading")
	_ = pr.CloseWithError(stopped)
	if werr := <-wrote; werr != nil && !errors.Is(werr, stopped) && !errors.Is(werr, io.ErrClosedPipe) {
		return st, werr // what went wrong here is why the other side got half of it
	}
	return st, err
}

type writerFunc func([]byte) (int, error)

func (f writerFunc) Write(b []byte) (int, error) { return f(b) }

// checkCopy asks the other host whether it can keep a copy, so the answer comes while the
// settings are still open.
func (a *journalAPI) checkCopy(ctx context.Context, uuid string, b journal.Settings) error {
	if a.m.Members == nil {
		return &httpError{http.StatusConflict, "This host is in no cluster, so there is no other host to keep a copy."}
	}
	if b.CopyPool == "" {
		return &httpError{http.StatusUnprocessableEntity, "Pick the pool on the other host that keeps the copy."}
	}
	if _, err := a.m.Members.CopyState(ctx, b.CopyTo, uuid, b.CopyPool); err != nil {
		return &httpError{http.StatusConflict, "The copy is not possible: " + err.Error()}
	}
	return nil
}

func (a *journalAPI) peerJournalState(w http.ResponseWriter, r *http.Request) {
	if a.s.notPeer(w, r) {
		return
	}
	st, err := a.m.CopyHere(r.URL.Query().Get("pool"), r.PathValue("uuid"))
	if err != nil {
		a.fail(w, err)
		return
	}
	a.s.writeJSON(w, http.StatusOK, st)
}

func (a *journalAPI) peerJournalTake(w http.ResponseWriter, r *http.Request) {
	if a.s.notPeer(w, r) {
		return
	}
	// Ending a stream from this side: reads of the body end at once.
	rc := http.NewResponseController(w)
	st, err := a.m.TakeCopy(r.Context(), r.URL.Query().Get("pool"), r.PathValue("uuid"), func(ctx context.Context) io.Reader {
		b := &body{r: r.Body}
		context.AfterFunc(ctx, func() {
			if !b.read.Load() {
				_ = rc.SetReadDeadline(time.Now())
			}
		})
		return b
	})
	if err != nil {
		a.fail(w, err)
		return
	}
	a.s.writeJSON(w, http.StatusOK, st)
}

// body knows when it was read to its end: then its connection is left alone.
type body struct {
	r    io.Reader
	read atomic.Bool
}

func (b *body) Read(p []byte) (int, error) {
	n, err := b.r.Read(p)
	if errors.Is(err, io.EOF) {
		b.read.Store(true)
	}
	return n, err
}

func (a *journalAPI) peerJournalDrop(w http.ResponseWriter, r *http.Request) {
	if a.s.notPeer(w, r) {
		return
	}
	a.dropCopy(w, r, true)
}

// deleteJournalCopy is for a copy whose host no longer writes it.
func (a *journalAPI) deleteJournalCopy(w http.ResponseWriter, r *http.Request) {
	a.dropCopy(w, r, false)
}

func (a *journalAPI) dropCopy(w http.ResponseWriter, r *http.Request, asked bool) {
	if err := a.m.DeleteCopy(r.Context(), r.URL.Query().Get("pool"), r.PathValue("uuid"), asked); err != nil {
		a.fail(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// journalPools lists where this host can keep journals, for hosts that look for a second place.
func (a *journalAPI) journalPools(w http.ResponseWriter, _ *http.Request) {
	pools, err := a.s.backend.(journal.Host).PoolFolders()
	if err != nil {
		a.fail(w, err)
		return
	}
	names := []string{}
	for name := range pools {
		names = append(names, name)
	}
	slices.Sort(names)
	a.s.writeJSON(w, http.StatusOK, map[string][]string{"pools": names})
}
