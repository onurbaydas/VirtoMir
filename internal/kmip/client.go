package kmip

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"net"
	"time"
)

// Client talks to one key server; each call is a connection of its own, so that a server
// that was restarted is no problem.
type Client struct {
	// Address is host:port.
	Address string
	// TLS has the client's certificate and the CA of the server's.
	TLS *tls.Config
}

func (c *Client) call(ctx context.Context, op uint32, payload ...item) (item, error) {
	if c.TLS == nil || c.TLS.InsecureSkipVerify {
		return item{}, errors.New("KMIP needs the CA of the key server and a client certificate")
	}
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	cfg := c.TLS.Clone()
	cfg.MinVersion = tls.VersionTLS12
	conn, err := (&tls.Dialer{NetDialer: &net.Dialer{Timeout: 8 * time.Second}, Config: cfg}).DialContext(ctx, "tcp", c.Address)
	if err != nil {
		return item{}, err
	}
	defer conn.Close()
	if t, ok := ctx.Deadline(); ok {
		_ = conn.SetDeadline(t)
	}
	req := structure(tagRequestMessage,
		structure(tagRequestHeader,
			structure(tagProtocolVersion, integer(tagProtocolMajor, 1), integer(tagProtocolMinor, 4)),
			integer(tagBatchCount, 1)),
		structure(tagBatchItem, enum(tagOperation, op), structure(tagRequestPayload, payload...)))
	if _, err := conn.Write(req.append(nil)); err != nil {
		return item{}, err
	}
	res, err := read(conn)
	if err != nil {
		return item{}, fmt.Errorf("read the key server's answer: %w", err)
	}
	batch, ok := res.get(tagBatchItem)
	if res.tag != tagResponseMessage || !ok {
		return item{}, errTTLV
	}
	status, ok := batch.num(tagResultStatus)
	if !ok {
		return item{}, errTTLV
	}
	if status != resultSuccess {
		reason, _ := batch.num(tagResultReason)
		return item{}, &Error{Reason: reason, Message: batch.str(tagResultMessage)}
	}
	if got, ok := batch.num(tagOperation); ok && got != op {
		return item{}, errTTLV
	}
	out, _ := batch.get(tagResponsePayload)
	return out, nil
}

// Vendor asks who the server is: the test of a new connection.
func (c *Client) Vendor(ctx context.Context) (string, error) {
	p, err := c.call(ctx, opQuery, enum(tagQueryFunction, queryServerInfo))
	if err != nil {
		return "", err
	}
	return p.str(tagVendorIdentifier), nil
}

// Register stores secret as an active Secret Data object called name and returns its ID.
func (c *Client) Register(ctx context.Context, name string, secret []byte) (string, error) {
	p, err := c.call(ctx, opRegister,
		enum(tagObjectType, objectSecretData),
		structure(tagTemplateAttribute,
			structure(tagAttribute, text(tagAttributeName, "Cryptographic Usage Mask"), integer(tagAttributeValue, usageExport)),
			structure(tagAttribute, text(tagAttributeName, "Name"),
				structure(tagAttributeValue, text(tagNameValue, name), enum(tagNameType, nameUninterpretedText)))),
		structure(tagSecretData, enum(tagSecretDataType, secretTypePassword),
			structure(tagKeyBlock, enum(tagKeyFormatType, keyFormatOpaque),
				structure(tagKeyValue, octets(tagKeyMaterial, secret)))))
	if err != nil {
		return "", err
	}
	id := p.str(tagUniqueIdentifier)
	if id == "" {
		return "", errTTLV
	}
	if _, err := c.call(ctx, opActivate, text(tagUniqueIdentifier, id)); err != nil {
		_, _ = c.call(ctx, opDestroy, text(tagUniqueIdentifier, id))
		return "", fmt.Errorf("activate the new key: %w", err)
	}
	return id, nil
}

// Get reads a secret.
func (c *Client) Get(ctx context.Context, id string) ([]byte, error) {
	p, err := c.call(ctx, opGet, text(tagUniqueIdentifier, id))
	if err != nil {
		return nil, err
	}
	m, ok := p.get(tagSecretData, tagKeyBlock, tagKeyValue, tagKeyMaterial)
	if !ok || m.typ != typeBytes || len(m.data) == 0 || p.str(tagUniqueIdentifier) != id {
		return nil, errTTLV
	}
	return m.data, nil
}

// Destroy revokes a secret (an active one cannot be destroyed) and destroys it.
func (c *Client) Destroy(ctx context.Context, id string) error {
	_, rerr := c.call(ctx, opRevoke, text(tagUniqueIdentifier, id),
		structure(tagRevocationReason, enum(tagRevocationCode, revokeCessation)))
	_, err := c.call(ctx, opDestroy, text(tagUniqueIdentifier, id))
	var ke *Error
	if errors.As(err, &ke) && ke.NotFound() {
		return nil
	}
	if err != nil {
		return errors.Join(err, rerr)
	}
	return nil
}
