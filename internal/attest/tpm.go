package attest

import (
	"errors"
	"fmt"
	"math/big"
	"os"
	"sync"

	"github.com/google/go-tpm/tpm2"
	"github.com/google/go-tpm/tpm2/transport"
)

func bigInt(b []byte) *big.Int { return new(big.Int).SetBytes(b) }

// ErrNoTPM: this computer has none, or not one that can be used.
var ErrNoTPM = errors.New("this host has no TPM 2.0")

// Prover answers challenges with this computer's TPM.
type Prover struct {
	// Open opens the chip; its closer is called after each use.
	Open func() (transport.TPMCloser, error)
	// LogFile is where the kernel keeps the firmware's log.
	LogFile string

	mu sync.Mutex // one conversation at a time
	id *Identity
}

// The same template gives the same key each time, so nothing has to be kept.
var akTemplate = tpm2.TPMTPublic{
	Type:    tpm2.TPMAlgECC,
	NameAlg: tpm2.TPMAlgSHA256,
	ObjectAttributes: tpm2.TPMAObject{
		FixedTPM: true, FixedParent: true, SensitiveDataOrigin: true, UserWithAuth: true, NoDA: true, Restricted: true, SignEncrypt: true,
	},
	Parameters: tpm2.NewTPMUPublicParms(tpm2.TPMAlgECC, &tpm2.TPMSECCParms{
		CurveID: tpm2.TPMECCNistP256,
		Scheme:  tpm2.TPMTECCScheme{Scheme: tpm2.TPMAlgECDSA, Details: tpm2.NewTPMUAsymScheme(tpm2.TPMAlgECDSA, &tpm2.TPMSSigSchemeECDSA{HashAlg: tpm2.TPMAlgSHA256})},
	}),
}

// ekCertIndex is where makers keep the certificate of the RSA endorsement key.
const ekCertIndex = 0x01c00002

type key struct {
	t transport.TPM
	*tpm2.CreatePrimaryResponse
}

func primary(t transport.TPM, hierarchy tpm2.TPMHandle, template tpm2.TPMTPublic) (key, error) {
	r, err := tpm2.CreatePrimary{PrimaryHandle: hierarchy, InPublic: tpm2.New2B(template)}.Execute(t)
	return key{t, r}, err
}

func (k key) close() { _, _ = tpm2.FlushContext{FlushHandle: k.ObjectHandle}.Execute(k.t) }

func (k key) public() ([]byte, error) {
	p, err := k.OutPublic.Contents()
	if err != nil {
		return nil, err
	}
	return tpm2.Marshal(p), nil
}

func (p *Prover) open() (transport.TPMCloser, error) {
	t, err := p.Open()
	if errors.Is(err, os.ErrNotExist) {
		return nil, ErrNoTPM
	}
	if err != nil {
		return nil, fmt.Errorf("%w that answers: %w", ErrNoTPM, err)
	}
	return t, nil
}

// Identity of this computer's chip.
func (p *Prover) Identity() (Identity, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.id != nil {
		return *p.id, nil
	}
	t, err := p.open()
	if err != nil {
		return Identity{}, err
	}
	defer t.Close()
	var i Identity
	ek, err := primary(t, tpm2.TPMRHEndorsement, tpm2.RSAEKTemplate)
	if err != nil {
		return i, fmt.Errorf("endorsement key: %w", err)
	}
	i.EK, err = ek.public()
	ek.close()
	if err != nil {
		return i, err
	}
	ak, err := primary(t, tpm2.TPMRHEndorsement, akTemplate)
	if err != nil {
		return i, fmt.Errorf("signing key: %w", err)
	}
	i.AK, err = ak.public()
	ak.close()
	if err != nil {
		return i, err
	}
	i.EKCert = readNV(t, ekCertIndex)
	p.id = &i
	return i, nil
}

func readNV(t transport.TPM, index tpm2.TPMHandle) []byte {
	pub, err := tpm2.NVReadPublic{NVIndex: index}.Execute(t)
	if err != nil {
		return nil
	}
	c, err := pub.NVPublic.Contents()
	if err != nil || c.DataSize > 8<<10 {
		return nil
	}
	var out []byte
	for len(out) < int(c.DataSize) {
		r, err := tpm2.NVRead{
			AuthHandle: tpm2.AuthHandle{Handle: index, Name: pub.NVName, Auth: tpm2.PasswordAuth(nil)},
			NVIndex:    tpm2.NamedHandle{Handle: index, Name: pub.NVName},
			Size:       min(512, c.DataSize-uint16(len(out))), Offset: uint16(len(out)),
		}.Execute(t)
		if err != nil || len(r.Data.Buffer) == 0 {
			return nil
		}
		out = append(out, r.Data.Buffer...)
	}
	return out
}

func selection(pcrs ...int) tpm2.TPMLPCRSelection {
	var u []uint
	for _, n := range pcrs {
		u = append(u, uint(n))
	}
	return tpm2.TPMLPCRSelection{PCRSelections: []tpm2.TPMSPCRSelection{{Hash: tpm2.TPMAlgSHA256, PCRSelect: tpm2.PCClientCompatible.PCRs(u...)}}}
}

// Prove answers a challenge.
func (p *Prover) Prove(c Challenge) (Evidence, error) {
	e := Evidence{PCRs: map[int][]byte{}}
	if len(c.Nonce) < 16 || len(c.Nonce) > 32 || len(c.Credential) > 256 || len(c.Secret) > 1024 {
		return e, errors.New("that is no challenge")
	}
	var err error
	if e.Identity, err = p.Identity(); err != nil {
		return e, err
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	t, err := p.open()
	if err != nil {
		return e, err
	}
	defer t.Close()
	ek, err := primary(t, tpm2.TPMRHEndorsement, tpm2.RSAEKTemplate)
	if err != nil {
		return e, fmt.Errorf("endorsement key: %w", err)
	}
	defer ek.close()
	ak, err := primary(t, tpm2.TPMRHEndorsement, akTemplate)
	if err != nil {
		return e, fmt.Errorf("signing key: %w", err)
	}
	defer ak.close()
	opened, err := tpm2.ActivateCredential{
		ActivateHandle: tpm2.NamedHandle{Handle: ak.ObjectHandle, Name: ak.Name},
		KeyHandle:      tpm2.AuthHandle{Handle: ek.ObjectHandle, Name: ek.Name, Auth: tpm2.Policy(tpm2.TPMAlgSHA256, 16, ekPolicy)},
		CredentialBlob: tpm2.TPM2BIDObject{Buffer: c.Credential},
		Secret:         tpm2.TPM2BEncryptedSecret{Buffer: c.Secret},
	}.Execute(t)
	if err != nil {
		return e, fmt.Errorf("the challenge is not for this TPM: %w", err)
	}
	e.Proof = opened.CertInfo.Buffer
	// A register may change between reading and signing; then both are done again.
	for try := 0; ; try++ {
		if err := readPCRs(t, e.PCRs); err != nil {
			return e, err
		}
		q, err := tpm2.Quote{
			SignHandle:     tpm2.NamedHandle{Handle: ak.ObjectHandle, Name: ak.Name},
			QualifyingData: tpm2.TPM2BData{Buffer: c.Nonce},
			InScheme:       tpm2.TPMTSigScheme{Scheme: tpm2.TPMAlgNull},
			PCRSelect:      selection(judged...),
		}.Execute(t)
		if err != nil {
			return e, fmt.Errorf("quote: %w", err)
		}
		e.Quote, e.Signature = q.Quoted.Bytes(), tpm2.Marshal(q.Signature)
		again := map[int][]byte{}
		if err := readPCRs(t, again); err != nil {
			return e, err
		}
		if same(e.PCRs, again) || try == 5 {
			break
		}
	}
	if p.LogFile != "" {
		if st, err := os.ReadFile(p.LogFile); err == nil && len(st) <= maxLog {
			e.Log = st
		}
	}
	return e, nil
}

func same(a, b map[int][]byte) bool {
	for n := range a {
		if string(a[n]) != string(b[n]) {
			return false
		}
	}
	return true
}

func readPCRs(t transport.TPM, into map[int][]byte) error {
	for i := 0; i < len(judged); i += 8 { // no more fit into one answer
		want := judged[i:min(i+8, len(judged))]
		r, err := tpm2.PCRRead{PCRSelectionIn: selection(want...)}.Execute(t)
		if err != nil {
			return fmt.Errorf("read the registers: %w", err)
		}
		if len(r.PCRValues.Digests) != len(want) {
			return fmt.Errorf("%w with SHA-256 registers; switch them on in the firmware's settings", ErrNoTPM)
		}
		for k, n := range want {
			into[n] = r.PCRValues.Digests[k].Buffer
		}
	}
	return nil
}

func ekPolicy(t transport.TPM, handle tpm2.TPMISHPolicy, nonce tpm2.TPM2BNonce) error {
	_, err := tpm2.PolicySecret{
		AuthHandle:    tpm2.AuthHandle{Handle: tpm2.TPMRHEndorsement, Auth: tpm2.PasswordAuth(nil)},
		PolicySession: handle, NonceTPM: nonce,
	}.Execute(t)
	return err
}
