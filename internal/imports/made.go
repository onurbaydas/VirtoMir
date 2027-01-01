package imports

// What a copy consists of in its cloud, so that it can be started and deleted there later, and
// what AWS already has of a disk, so that the next copy sends only what changed.

import (
	"context"
	"crypto/sha256"
	"errors"
	"net/http"
	"net/url"
	"strings"
)

// Made is a copy in a cloud.
type Made struct {
	// Text says what was made, for people to read.
	Text string `json:"text"`
	// Image is what a new machine there is made from (clouds.New.Image).
	Image string `json:"image"`
	// Parts is everything to delete, as the cloud calls it.
	Parts []string `json:"parts"`
	// Known is what the next copy is compared with, per disk (AWS).
	Known map[string]*Known `json:"-"`
}

// Known are the blocks of a disk in a snapshot, by their checksums. Empty blocks are left out.
type Known struct {
	Snapshot string
	GiB      int64
	Sums     map[int64][16]byte
}

func short(b []byte) [16]byte { s := sha256.Sum256(b); return [16]byte(s[:16]) }

// ExportMade is Export with an answer for programs. before is the Known of the last copy, or nil.
func ExportMade(ctx context.Context, c Cloud, m Outgoing, before map[string]*Known, report func(string)) (Made, error) {
	if len(m.Disks) == 0 {
		return Made{}, invalidf("The machine has no disks.")
	}
	api, err := c.open()
	if err != nil {
		return Made{}, err
	}
	defer api.close()
	if !c.Copies() {
		return Made{}, errNoBucket
	}
	return api.export(ctx, m, before, report)
}

// Discard deletes a copy in the cloud. What is gone already is no error.
func Discard(ctx context.Context, c Cloud, m Made) error {
	api, err := c.open()
	if err != nil {
		return err
	}
	defer api.close()
	var errs error
	for _, p := range m.Parts {
		if err := api.discard(ctx, p); err != nil && !goneError(err) {
			errs = errors.Join(errs, err)
		}
	}
	return errs
}

func goneError(err error) bool {
	return statusOf(err) == http.StatusNotFound || strings.Contains(err.Error(), ".NotFound") || strings.Contains(err.Error(), "InvalidAMIID.Unavailable")
}

func (a *awsCloud) discard(ctx context.Context, id string) error {
	if strings.HasPrefix(id, "ami-") {
		return a.ec2(ctx, "DeregisterImage", url.Values{"ImageId": {id}}, nil)
	}
	return a.ec2(ctx, "DeleteSnapshot", url.Values{"SnapshotId": {id}}, nil)
}

func (a *azureCloud) discard(ctx context.Context, id string) error {
	h, err := a.call(ctx, http.MethodDelete, id+"?"+azureDisks, nil, nil)
	if err != nil {
		return err
	}
	return a.async(ctx, h, nil)
}

func (g *googleCloud) discard(ctx context.Context, name string) error {
	return g.operate(ctx, "Deleting the image", http.MethodDelete, "/global/images/"+url.PathEscape(name), nil)
}

func (o *oracleCloud) discard(ctx context.Context, id string) error {
	_, err := o.call(ctx, http.MethodDelete, o.core("/images/"+url.PathEscape(id)), nil, nil)
	return err
}
