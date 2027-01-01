package api

// Hosts of a cluster prove to each other with their TPM what they started, and confidential
// machines prove with their processor that nobody can look into them (internal/attest). Every
// member judges the others by its own memory; none judges itself.

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"net/http"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/onurbaydas/virtomir/internal/alerts"
	"github.com/onurbaydas/virtomir/internal/attest"
	"github.com/onurbaydas/virtomir/internal/cluster"
)

const (
	peerAttest = "/api/v1/cluster/peer/attest"
	// attestEvery is how often a member is asked; one that did not answer is asked sooner.
	attestEvery = 10 * time.Minute
)

type attestAPI struct {
	s      *Server
	keeper *attest.Keeper
	prover *attest.Prover
	judge  *attest.Judge
	round  sync.Mutex // one look at the members at a time
}

func newAttestAPI(s *Server, dir string) (*attestAPI, error) {
	if dir == "" {
		return nil, nil
	}
	k, err := attest.Open(filepath.Join(dir, "attestation.json"))
	if err != nil {
		return nil, err
	}
	return &attestAPI{s: s, keeper: k, prover: attest.ThisHost(), judge: attest.NewJudge(&http.Client{Timeout: 20 * time.Second})}, nil
}

func (a *attestAPI) routes(mux *routeMux) {
	mux.HandleFunc("GET /api/v1/attestation", a.getAttestation)
	mux.HandleFunc("POST /api/v1/attestation/check", a.checkAttestation)
	mux.HandleFunc("GET /api/v1/attestation/identity", a.attestIdentity)
	mux.HandleFunc("POST /api/v1/attestation/prove", a.attestProve)
	mux.HandleFunc("POST /api/v1/attestation/hosts/{id}/accept", a.acceptAttestation)
	mux.HandleFunc("GET "+peerAttest, a.peerAttestIdentity)
	mux.HandleFunc("POST "+peerAttest, a.peerAttestProve)
	mux.HandleFunc("POST /api/v1/domains/{uuid}/attestation", a.attestMachine)
	mux.HandleFunc("POST /api/v1/domains/{uuid}/attestation/accept", a.acceptMachine)
}

// Run asks the other members until ctx ends.
func (a *attestAPI) Run(ctx context.Context) {
	t := time.NewTicker(time.Minute)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			a.look(ctx, false)
		}
	}
}

func (a *attestAPI) others() []cluster.Node {
	if a.s.cluster == nil {
		return nil
	}
	members, _ := a.s.cluster.Members()
	return slices.DeleteFunc(slices.Clone(members), func(n cluster.Node) bool { return n.ID == a.s.cluster.SelfID() })
}

func nodeIDs(nodes []cluster.Node) []string {
	out := []string{}
	for _, n := range nodes {
		out = append(out, n.ID)
	}
	return out
}

// look asks the members that are due, or all.
func (a *attestAPI) look(ctx context.Context, all bool) {
	a.round.Lock()
	defer a.round.Unlock()
	nodes := a.others()
	a.keeper.Forget(nodeIDs(nodes))
	last := map[string]attest.Status{}
	for _, s := range a.keeper.Statuses(nodeIDs(nodes)) {
		last[s.ID] = s
	}
	var wg sync.WaitGroup
	slots := make(chan struct{}, 8)
	for _, n := range nodes {
		if s, ok := last[n.ID]; ok && !all && s.State != attest.Unreachable && time.Since(s.At) < attestEvery {
			continue
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			slots <- struct{}{}
			defer func() { <-slots }()
			a.checkHost(ctx, n)
		}()
	}
	wg.Wait()
	a.tell()
}

func (a *attestAPI) checkHost(ctx context.Context, n cluster.Node) attest.Status {
	ctx, cancel := context.WithTimeout(ctx, 40*time.Second) // some chips take seconds for a key
	defer cancel()
	return a.keeper.Check(ctx, n.ID, n.Name, attestedPeer{a.s.peer(n)})
}

// tell passes on which hosts somebody should look at.
func (a *attestAPI) tell() {
	bad := map[string]alerts.Untrusted{}
	for _, s := range a.keeper.Statuses(nodeIDs(a.others())) {
		if s.Bad() {
			bad[s.ID] = alerts.Untrusted{Host: s.Name, Why: inWords(s)}
		}
	}
	a.s.alerts.SetUntrusted(bad)
}

func inWords(s attest.Status) string {
	switch s.State {
	case attest.Other:
		return "another TPM answers for it than before"
	case attest.Changed:
		return "it started something else than what was accepted (" + strings.Join(s.Parts, ", ") + ")"
	}
	return s.Why
}

// attestedPeer asks another member.
type attestedPeer struct{ p *cluster.Peer }

// proofOf is an answer of a member. One without a TPM says so.
type proofOf struct {
	NoTPM    string           `json:"noTpm,omitempty"`
	Identity *attest.Identity `json:"identity,omitempty"`
	Evidence *attest.Evidence `json:"evidence,omitempty"`
}

func (h attestedPeer) call(ctx context.Context, method string, in any) (proofOf, error) {
	var out proofOf
	err := h.p.Call(ctx, method, peerAttest, in, &out)
	var se *cluster.StatusError
	switch {
	case errors.As(err, &se):
		return out, fmt.Errorf("%w: %s", attest.ErrRefused, se.Message)
	case err != nil:
		return out, err
	case out.NoTPM != "":
		return out, attest.ErrNoTPM
	}
	return out, nil
}

func (h attestedPeer) Identity(ctx context.Context) (attest.Identity, error) {
	out, err := h.call(ctx, http.MethodGet, nil)
	if err == nil && out.Identity == nil {
		err = attest.ErrRefused
	}
	if err != nil {
		return attest.Identity{}, err
	}
	return *out.Identity, nil
}

func (h attestedPeer) Prove(ctx context.Context, c attest.Challenge) (attest.Evidence, error) {
	out, err := h.call(ctx, http.MethodPost, c)
	if err == nil && out.Evidence == nil {
		err = attest.ErrRefused
	}
	if err != nil {
		return attest.Evidence{}, err
	}
	return *out.Evidence, nil
}

func (a *attestAPI) peerAttestIdentity(w http.ResponseWriter, r *http.Request) {
	if !a.s.notPeer(w, r) {
		a.attestIdentity(w, r)
	}
}

func (a *attestAPI) peerAttestProve(w http.ResponseWriter, r *http.Request) {
	if !a.s.notPeer(w, r) {
		a.attestProve(w, r)
	}
}

func (a *attestAPI) attestIdentity(w http.ResponseWriter, _ *http.Request) {
	i, err := a.prover.Identity()
	a.answer(w, proofOf{Identity: &i}, err)
}

func (a *attestAPI) attestProve(w http.ResponseWriter, r *http.Request) {
	var c attest.Challenge
	if !a.s.decode(w, r, &c) {
		return
	}
	e, err := a.prover.Prove(c)
	a.answer(w, proofOf{Evidence: &e}, err)
}

func (a *attestAPI) answer(w http.ResponseWriter, p proofOf, err error) {
	if errors.Is(err, attest.ErrNoTPM) {
		p, err = proofOf{NoTPM: err.Error()}, nil
	}
	if err != nil {
		a.s.writeError(w, err)
		return
	}
	a.s.writeJSON(w, http.StatusOK, p)
}

// Attestation is what this host thinks of the others.
type Attestation struct {
	// Host is who judged.
	Host string `json:"host"`
	// TPM of this host; empty with the reason in NoTPM.
	TPM   string `json:"tpm,omitempty"`
	Maker string `json:"maker,omitempty"`
	NoTPM string `json:"noTpm,omitempty"`
	// Alone: in no cluster, so no other host can judge this one. The command-line client can.
	Alone bool            `json:"alone"`
	Hosts []attest.Status `json:"hosts"`
}

func (a *attestAPI) view() Attestation {
	nodes := a.others()
	v := Attestation{Host: a.s.hostName, Alone: len(nodes) == 0, Hosts: a.keeper.Statuses(nodeIDs(nodes))}
	if i, err := a.prover.Identity(); err != nil {
		v.NoTPM = err.Error()
	} else {
		v.TPM, v.Maker = i.Fingerprint(), i.Maker()
	}
	return v
}

func (a *attestAPI) getAttestation(w http.ResponseWriter, _ *http.Request) {
	a.s.writeJSON(w, http.StatusOK, a.view())
}

func (a *attestAPI) checkAttestation(w http.ResponseWriter, r *http.Request) {
	a.look(r.Context(), true)
	a.s.writeJSON(w, http.StatusOK, a.view())
}

// AcceptStart names the start of a host that an admin saw and takes for good.
type AcceptStart struct {
	TPM    string `json:"tpm"`
	Digest string `json:"digest"`
}

// AcceptedBy says for one member whether it accepted.
type AcceptedBy struct {
	Host  string `json:"host"`
	Error string `json:"error,omitempty"`
}

// acceptAttestation accepts here and, asked by a user, at the other members too: each has a
// memory of its own, and each looks for itself before it believes.
func (a *attestAPI) acceptAttestation(w http.ResponseWriter, r *http.Request) {
	var b AcceptStart
	if !a.s.decode(w, r, &b) {
		return
	}
	nodes := a.others()
	at := slices.IndexFunc(nodes, func(n cluster.Node) bool { return n.ID == r.PathValue("id") })
	if at < 0 {
		a.s.writeJSON(w, http.StatusNotFound, map[string]string{"error": "There is no such other host in the cluster; a host does not judge itself."})
		return
	}
	n, id := nodes[at], identity(r)
	if id.Via == n.Name {
		a.s.writeJSON(w, http.StatusForbidden, map[string]string{"error": "A host cannot accept its own start. Open VirtoMir on another host of the cluster."})
		return
	}
	noteDetail(r, n.Name)
	if err := a.accept(r.Context(), n, b, id.Name); err != nil {
		a.s.writeJSON(w, http.StatusConflict, map[string]string{"error": err.Error()})
		return
	}
	a.tell()
	by := []AcceptedBy{{Host: a.s.hostName}}
	if id.Via == "" {
		rest := slices.DeleteFunc(slices.Clone(nodes), func(o cluster.Node) bool { return o.ID == n.ID })
		more := make([]AcceptedBy, len(rest))
		var wg sync.WaitGroup
		for i, o := range rest {
			wg.Add(1)
			go func() {
				defer wg.Done()
				ctx, cancel := context.WithTimeout(r.Context(), time.Minute)
				defer cancel()
				more[i].Host = o.Name
				if err := a.s.callHost(ctx, id, o.ID, http.MethodPost, "/api/v1/attestation/hosts/"+n.ID+"/accept", b, nil); err != nil {
					more[i].Error = err.Error()
				}
			}()
		}
		wg.Wait()
		by = append(by, more...)
	}
	a.s.writeJSON(w, http.StatusOK, map[string]any{"accepted": by, "attestation": a.view()})
}

func (a *attestAPI) accept(ctx context.Context, n cluster.Node, b AcceptStart, by string) error {
	err := a.keeper.Accept(n.ID, b.TPM, b.Digest, by)
	if errors.Is(err, attest.ErrStale) { // this member has not looked since
		a.checkHost(ctx, n)
		err = a.keeper.Accept(n.ID, b.TPM, b.Digest, by)
	}
	return err
}

// MachineProof is the verdict on a machine, and the report itself for who wants to judge it
// without trusting this host.
type MachineProof struct {
	attest.MachineStatus
	Report *attest.Report `json:"report,omitempty"`
}

type guestProgram interface {
	GuestExecIn(ctx context.Context, uuid string, argv []string, in []byte) (out, errout []byte, code int, err error)
}

func (a *attestAPI) report(ctx context.Context, uuid string, nonce []byte) (attest.Report, error) {
	g, ok := a.s.backend.(guestProgram)
	if !ok {
		return attest.Report{}, &httpError{http.StatusNotImplemented, "This host has no machines to ask."}
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	out, _, _, err := g.GuestExecIn(ctx, uuid, []string{"/bin/sh", "-c", attest.GuestScript}, nonce)
	if err != nil {
		return attest.Report{}, err
	}
	rep, err := attest.ParseReport(out)
	if err != nil {
		return rep, &httpError{http.StatusConflict, err.Error()}
	}
	return rep, nil
}

func (a *attestAPI) proven(ctx context.Context, uuid string) (attest.Proven, error) {
	nonce := make([]byte, attest.NonceSize)
	if _, err := rand.Read(nonce); err != nil {
		return attest.Proven{}, err
	}
	rep, err := a.report(ctx, uuid, nonce)
	if err != nil {
		return attest.Proven{}, err
	}
	ctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	p, err := a.judge.Verify(ctx, rep, nonce)
	if err != nil && !errors.Is(err, attest.ErrFalse) {
		err = &httpError{http.StatusBadGateway, err.Error()}
	}
	return p, err
}

// attestMachine judges here; with a nonce of the asker's it only passes on the report.
func (a *attestAPI) attestMachine(w http.ResponseWriter, r *http.Request) {
	var b struct {
		Nonce []byte `json:"nonce"`
	}
	if !a.s.decode(w, r, &b) {
		return
	}
	uuid := strings.ToLower(r.PathValue("uuid"))
	if len(b.Nonce) > 0 {
		if len(b.Nonce) != attest.NonceSize {
			a.s.writeJSON(w, http.StatusUnprocessableEntity, map[string]string{"error": "A nonce has 64 bytes."})
			return
		}
		rep, err := a.report(r.Context(), uuid, b.Nonce)
		if err != nil {
			a.s.writeError(w, err)
			return
		}
		a.s.writeJSON(w, http.StatusOK, map[string]any{"report": rep})
		return
	}
	p, err := a.proven(r.Context(), uuid)
	st, err := a.keeper.Machine(uuid, p, err)
	if err != nil {
		a.s.writeError(w, err)
		return
	}
	a.s.writeJSON(w, http.StatusOK, MachineProof{MachineStatus: st})
}

func (a *attestAPI) acceptMachine(w http.ResponseWriter, r *http.Request) {
	var b struct {
		Digest string `json:"digest"`
	}
	if !a.s.decode(w, r, &b) {
		return
	}
	uuid := strings.ToLower(r.PathValue("uuid"))
	p, err := a.proven(r.Context(), uuid)
	if err == nil && p.Digest() != b.Digest {
		err = &httpError{http.StatusConflict, "The machine was started again meanwhile; look at what changed once more."}
	}
	if errors.Is(err, attest.ErrFalse) {
		err = &httpError{http.StatusConflict, err.Error()}
	}
	if err == nil {
		err = a.keeper.AcceptMachine(uuid, p)
	}
	if err != nil {
		a.s.writeError(w, err)
		return
	}
	a.s.writeJSON(w, http.StatusOK, MachineProof{MachineStatus: attest.MachineStatus{State: attest.Trusted, At: time.Now().UTC(), Digest: p.Digest(), Proven: &p}})
}
