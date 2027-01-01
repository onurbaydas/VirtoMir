// Package attest checks from outside what a computer runs. A host proves with its TPM which
// firmware, boot loader and kernel it started (this file, tpm.go, log.go); a confidential
// machine proves with its processor that its memory is encrypted and what it was started from
// (guest.go). Who checks trusts the chip and not the software of the computer that answers.
// keeper.go remembers what was accepted. The checks have no cgo and work on every system, so
// the command-line client does them too.
package attest

import (
	"bytes"
	"crypto"
	"crypto/ecdsa"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"encoding/hex"
	"errors"
	"fmt"
	"slices"

	"github.com/google/go-tpm/tpm2"
)

// Registers that are judged. 1, 3, 5 and 6 hold settings that change by themselves on many
// computers, and from 10 on the running system adds to them.
var judged = []int{0, 2, 4, 7, 8, 9, 11, 12, 13, 14}

// What a register stands for.
const (
	Firmware = "firmware" // the computer's own firmware and that of its cards
	Keys     = "keys"     // Secure Boot: on or off, and whose signatures count
	Loader   = "loader"   // the program the firmware starts
	Kernel   = "kernel"   // kernel, first file system and their command line
)

func partOf(pcr int) string {
	switch pcr {
	case 0, 2:
		return Firmware
	case 7, 14:
		return Keys
	case 4:
		return Loader
	}
	return Kernel
}

// Identity of a TPM: keys that never leave it.
type Identity struct {
	// EK is its endorsement key; EKCert the maker's certificate for it, if the chip has one.
	EK     []byte `json:"ek"`
	EKCert []byte `json:"ekCert,omitempty"`
	// AK signs statements about the registers and nothing else.
	AK []byte `json:"ak"`
}

// Fingerprint names the chip.
func (i Identity) Fingerprint() string {
	h := sha256.Sum256(i.EK)
	return hex.EncodeToString(h[:])
}

// Maker is the issuer of the chip's certificate, as it says itself.
func (i Identity) Maker() string {
	c, err := x509.ParseCertificate(i.EKCert)
	if err != nil {
		return ""
	}
	if len(c.Issuer.Organization) > 0 {
		return c.Issuer.Organization[0]
	}
	return c.Issuer.CommonName
}

// Challenge can be answered only now, and only by the chip it is for.
type Challenge struct {
	Nonce      []byte `json:"nonce"`
	Credential []byte `json:"credential"`
	Secret     []byte `json:"secret"`
}

// Evidence is the answer.
type Evidence struct {
	Identity  Identity       `json:"identity"`
	Proof     []byte         `json:"proof"` // what was in the credential
	Quote     []byte         `json:"quote"`
	Signature []byte         `json:"signature"`
	PCRs      map[int][]byte `json:"pcrs"`
	// Log says in words what went into the registers. It is believed as far as it adds up.
	Log []byte `json:"log,omitempty"`
}

// State is a start of a computer, as far as it is judged.
type State struct {
	PCRs  map[int]string `json:"pcrs"`
	Lines []Line         `json:"lines,omitempty"`
	// Resets counts the chip's starts.
	Resets uint32 `json:"resets"`
}

// Digest names the state.
func (s State) Digest() string {
	h := sha256.New()
	for _, n := range judged {
		fmt.Fprintf(h, "%d:%s\n", n, s.PCRs[n])
	}
	return hex.EncodeToString(h.Sum(nil))
}

// Changed lists the parts that differ from another state.
func (s State) Changed(from State) []string {
	out := []string{}
	for _, n := range judged {
		if s.PCRs[n] != from.PCRs[n] && !slices.Contains(out, partOf(n)) {
			out = append(out, partOf(n))
		}
	}
	return out
}

// Measured: the firmware has written down anything at all.
func (s State) Measured() bool {
	for _, v := range s.PCRs {
		if b, err := hex.DecodeString(v); err == nil && len(bytes.Trim(b, "\x00")) > 0 && len(bytes.Trim(b, "\xff")) > 0 {
			return true
		}
	}
	return false
}

// ErrFalse: the answer is no proof.
var ErrFalse = errors.New("the answer proves nothing")

func falsef(f string, a ...any) error { return fmt.Errorf("%w: %s", ErrFalse, fmt.Sprintf(f, a...)) }

func public(raw []byte) (*tpm2.TPMTPublic, error) {
	p, err := tpm2.Unmarshal[tpm2.TPMTPublic](raw)
	if err != nil {
		return nil, falsef("a key cannot be read")
	}
	return p, nil
}

// NewChallenge makes a challenge for the chip with this identity. secret stays here.
func NewChallenge(i Identity) (c Challenge, secret []byte, err error) {
	ek, err := public(i.EK)
	if err != nil {
		return c, nil, err
	}
	ak, err := public(i.AK)
	if err != nil {
		return c, nil, err
	}
	key, err := tpm2.ImportEncapsulationKey(ek)
	if err != nil {
		return c, nil, falsef("the endorsement key is of an unknown kind")
	}
	name, err := tpm2.ObjectName(ak)
	if err != nil {
		return c, nil, err
	}
	c.Nonce, secret = make([]byte, 32), make([]byte, 32)
	if _, err := rand.Read(c.Nonce); err != nil {
		return c, nil, err
	}
	if _, err := rand.Read(secret); err != nil {
		return c, nil, err
	}
	c.Credential, c.Secret, err = tpm2.CreateCredential(rand.Reader, key, name.Buffer, secret)
	return c, secret, err
}

// Verify checks an answer and says what it proves. i is the identity the challenge was made for.
func Verify(i Identity, c Challenge, secret []byte, e Evidence) (State, error) {
	var s State
	if len(secret) == 0 || !bytes.Equal(e.Proof, secret) {
		return s, falsef("the key that signed is not in this TPM")
	}
	ak, err := public(i.AK)
	if err != nil {
		return s, err
	}
	// Such a key signs nothing that looks like a statement of the chip but is none.
	if a := ak.ObjectAttributes; !a.Restricted || !a.SignEncrypt || a.Decrypt || !a.FixedTPM || !a.FixedParent || !a.SensitiveDataOrigin {
		return s, falsef("the key could sign anything")
	}
	pub, err := tpm2.Pub(*ak)
	if err != nil {
		return s, falsef("the key cannot be read")
	}
	key, ok := pub.(*ecdsa.PublicKey)
	if !ok {
		return s, falsef("the key is of an unknown kind")
	}
	sig, err := tpm2.Unmarshal[tpm2.TPMTSignature](e.Signature)
	if err != nil {
		return s, falsef("the signature cannot be read")
	}
	es, err := sig.Signature.ECDSA()
	if err != nil || es.Hash != tpm2.TPMAlgSHA256 {
		return s, falsef("the signature is of an unknown kind")
	}
	sum := sha256.Sum256(e.Quote)
	if !ecdsa.Verify(key, sum[:], bigInt(es.SignatureR.Buffer), bigInt(es.SignatureS.Buffer)) {
		return s, falsef("the signature is wrong")
	}
	q, err := tpm2.Unmarshal[tpm2.TPMSAttest](e.Quote)
	if err != nil || q.Magic != tpm2.TPMGeneratedValue || q.Type != tpm2.TPMSTAttestQuote {
		return s, falsef("the statement is not about the registers")
	}
	if !bytes.Equal(q.ExtraData.Buffer, c.Nonce) {
		return s, falsef("the statement is an old one")
	}
	info, err := q.Attested.Quote()
	if err != nil {
		return s, falsef("the statement is not about the registers")
	}
	sel := info.PCRSelect.PCRSelections
	if len(sel) != 1 || sel[0].Hash != tpm2.TPMAlgSHA256 || !slices.Equal(selected(sel[0].PCRSelect), judged) {
		return s, falsef("the statement is about other registers")
	}
	all := crypto.SHA256.New()
	s.PCRs = map[int]string{}
	for _, n := range judged {
		if len(e.PCRs[n]) != sha256.Size {
			return s, falsef("register %d is missing", n)
		}
		all.Write(e.PCRs[n])
		s.PCRs[n] = hex.EncodeToString(e.PCRs[n])
	}
	if !bytes.Equal(all.Sum(nil), info.PCRDigest.Buffer) {
		return s, falsef("the registers are not those that were signed")
	}
	s.Resets = q.ClockInfo.ResetCount
	s.Lines = explain(e.Log, e.PCRs)
	return s, nil
}

func selected(mask []byte) []int {
	out := []int{}
	for i := range len(mask) * 8 {
		if mask[i/8]&(1<<(i%8)) != 0 {
			out = append(out, i)
		}
	}
	return out
}
