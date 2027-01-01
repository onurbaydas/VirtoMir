// Package kmip is a small client of KMIP 1.4 key servers (binary TTLV over mutual TLS, port
// 5696): it keeps passwords there as Secret Data objects, reads, revokes and destroys them.
// Only what disk keys need is here. Experimental: tried against this package's own test
// server, not against a vendor's product.
package kmip

import (
	"encoding/binary"
	"errors"
	"fmt"
	"io"
)

// Item types of TTLV (KMIP 1.4, 9.1.1.2).
const (
	typeStructure = 0x01
	typeInteger   = 0x02
	typeLong      = 0x03
	typeEnum      = 0x05
	typeBool      = 0x06
	typeText      = 0x07
	typeBytes     = 0x08
	typeDateTime  = 0x09
	typeInterval  = 0x0A
)

// Tags (KMIP 1.4, 9.1.3.1).
const (
	tagAttribute          = 0x420008
	tagAttributeName      = 0x42000A
	tagAttributeValue     = 0x42000B
	tagBatchCount         = 0x42000D
	tagBatchItem          = 0x42000F
	tagKeyBlock           = 0x420040
	tagKeyFormatType      = 0x420042
	tagKeyMaterial        = 0x420043
	tagKeyValue           = 0x420045
	tagName               = 0x420053
	tagNameType           = 0x420054
	tagNameValue          = 0x420055
	tagObjectType         = 0x420057
	tagOperation          = 0x42005C
	tagProtocolVersion    = 0x420069
	tagProtocolMajor      = 0x42006A
	tagProtocolMinor      = 0x42006B
	tagQueryFunction      = 0x420074
	tagRequestHeader      = 0x420077
	tagRequestMessage     = 0x420078
	tagRequestPayload     = 0x420079
	tagResponseHeader     = 0x42007A
	tagResponseMessage    = 0x42007B
	tagResponsePayload    = 0x42007C
	tagResultMessage      = 0x42007D
	tagResultReason       = 0x42007E
	tagResultStatus       = 0x42007F
	tagRevocationReason   = 0x420081
	tagRevocationCode     = 0x420082
	tagSecretData         = 0x420085
	tagSecretDataType     = 0x420086
	tagTemplateAttribute  = 0x420091
	tagUniqueIdentifier   = 0x420094
	tagVendorIdentifier   = 0x42009D
	maxMessage            = 1 << 20
	maxDepth              = 16
	objectSecretData      = 7
	secretTypePassword    = 1
	keyFormatOpaque       = 2
	usageExport           = 0x40
	revokeCessation       = 6
	queryServerInfo       = 3
	resultSuccess         = 0
	reasonNotFound        = 1
	reasonObjectArchived  = 13
	reasonWrongKeyState   = 0x0B
	opRegister            = 3
	opGet                 = 10
	opActivate            = 18
	opRevoke              = 19
	opDestroy             = 20
	opQuery               = 24
	nameUninterpretedText = 1
)

// item is one TTLV value; a structure has kids, everything else its bytes without padding.
type item struct {
	tag  int
	typ  byte
	data []byte
	kids []item
}

func structure(tag int, kids ...item) item { return item{tag: tag, typ: typeStructure, kids: kids} }
func text(tag int, s string) item          { return item{tag: tag, typ: typeText, data: []byte(s)} }
func octets(tag int, b []byte) item        { return item{tag: tag, typ: typeBytes, data: b} }
func integer(tag int, v uint32) item       { return number(tag, typeInteger, v) }
func enum(tag int, v uint32) item          { return number(tag, typeEnum, v) }
func number(tag int, typ byte, v uint32) item {
	return item{tag: tag, typ: typ, data: binary.BigEndian.AppendUint32(nil, v)}
}

func (i item) append(b []byte) []byte {
	data := i.data
	if i.typ == typeStructure {
		data = nil
		for _, k := range i.kids {
			data = k.append(data)
		}
	}
	b = append(b, byte(i.tag>>16), byte(i.tag>>8), byte(i.tag), i.typ)
	b = binary.BigEndian.AppendUint32(b, uint32(len(data)))
	b = append(b, data...)
	return append(b, make([]byte, pad(len(data)))...)
}

func pad(n int) int { return (8 - n%8) % 8 }

var errTTLV = errors.New("the key server's answer is not valid KMIP")

// parse reads one item from the front of b and returns the rest.
func parse(b []byte, depth int) (item, []byte, error) {
	if len(b) < 8 || depth > maxDepth {
		return item{}, nil, errTTLV
	}
	it := item{tag: int(b[0])<<16 | int(b[1])<<8 | int(b[2]), typ: b[3]}
	n := binary.BigEndian.Uint32(b[4:8])
	b = b[8:]
	if n > maxMessage || int(n)+pad(int(n)) > len(b) {
		return item{}, nil, errTTLV
	}
	data := b[:n]
	b = b[int(n)+pad(int(n)):]
	switch it.typ {
	case typeStructure:
		for len(data) > 0 {
			k, rest, err := parse(data, depth+1)
			if err != nil {
				return item{}, nil, err
			}
			it.kids, data = append(it.kids, k), rest
		}
		return it, b, nil
	case typeInteger, typeEnum, typeInterval:
		if n != 4 {
			return item{}, nil, errTTLV
		}
	case typeLong, typeBool, typeDateTime:
		if n != 8 {
			return item{}, nil, errTTLV
		}
	}
	it.data = data
	return it, b, nil
}

// read takes one whole message from a connection.
func read(r io.Reader) (item, error) {
	head := make([]byte, 8)
	if _, err := io.ReadFull(r, head); err != nil {
		return item{}, err
	}
	n := binary.BigEndian.Uint32(head[4:])
	if n > maxMessage || n%8 != 0 {
		return item{}, errTTLV
	}
	msg := make([]byte, 8+int(n))
	copy(msg, head)
	if _, err := io.ReadFull(r, msg[8:]); err != nil {
		return item{}, err
	}
	it, _, err := parse(msg, 0)
	return it, err
}

// get follows tags down the tree; false when one is missing.
func (i item) get(tags ...int) (item, bool) {
	for _, tag := range tags {
		found := false
		for _, k := range i.kids {
			if k.tag == tag {
				i, found = k, true
				break
			}
		}
		if !found {
			return item{}, false
		}
	}
	return i, true
}

func (i item) str(tags ...int) string {
	v, ok := i.get(tags...)
	if !ok || v.typ != typeText {
		return ""
	}
	return string(v.data)
}

func (i item) num(tags ...int) (uint32, bool) {
	v, ok := i.get(tags...)
	if !ok || len(v.data) != 4 {
		return 0, false
	}
	return binary.BigEndian.Uint32(v.data), true
}

// Error is the key server refusing an operation.
type Error struct {
	Reason  uint32
	Message string
}

func (e *Error) Error() string {
	if e.Message == "" {
		return fmt.Sprintf("the key server refused (KMIP reason %d)", e.Reason)
	}
	return "the key server refused: " + e.Message
}

// NotFound: the server does not have the object (any more).
func (e *Error) NotFound() bool {
	return e.Reason == reasonNotFound || e.Reason == reasonObjectArchived
}
