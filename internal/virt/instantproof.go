package virt

// What a proof of a backup needs besides the machine (instant.go): networks nobody else is on,
// and a picture of the screen.

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"image"
	"image/png"
	"io"
	"regexp"
	"strings"
)

var targetRE = regexp.MustCompile(`^[a-z]{2,4}[a-z0-9]{0,8}$`)

// IsolatedPrefix starts the names of the networks made for proofs; only these are ever removed.
const IsolatedPrefix = "virtomir-proof-"

// CreateIsolatedNetwork makes a network that leads nowhere: a bridge without an address, so the
// machines on it reach each other and neither this host nor anything else. It is not stored: a
// restart of the host takes it away.
func (c *Client) CreateIsolatedNetwork(name string) error {
	if err := checkName("Network", name); err != nil {
		return err
	}
	if !strings.HasPrefix(name, IsolatedPrefix) {
		return invalidf("%s is not the name of a proof's network.", name)
	}
	l, err := c.conn()
	if err != nil {
		return err
	}
	_, err = l.NetworkCreateXML(isolatedNetworkXML(name))
	return classify(err)
}

func isolatedNetworkXML(name string) string {
	return fmt.Sprintf("<network><name>%s</name><bridge stp='off' delay='0'/><dns enable='no'/></network>", xmlEscape(name))
}

// DropIsolatedNetwork removes such a network; one that is gone is fine.
func (c *Client) DropIsolatedNetwork(name string) error {
	if !strings.HasPrefix(name, IsolatedPrefix) {
		return invalidf("%s is not the name of a proof's network.", name)
	}
	l, err := c.conn()
	if err != nil {
		return err
	}
	n, err := l.NetworkLookupByName(name)
	if err == nil {
		err = l.NetworkDestroy(n)
	}
	if err = classify(err); errors.Is(err, ErrNotFound) {
		return nil
	}
	return err
}

// maxScreen bounds a picture of a screen (8K in 24 bits).
const maxScreen = 7680*4320*3 + 64

// Screenshot is the first screen of a running machine as PNG.
func (c *Client) Screenshot(uuid string) ([]byte, error) {
	l, d, err := c.lookup(uuid)
	if err != nil {
		return nil, err
	}
	buf := &cappedBuffer{max: maxScreen}
	// go-libvirt reads the picture to its end and then fails on the reply's media type, which is
	// no longer there: what counts is whether a picture came.
	_, err = l.DomainScreenshot(d, buf, 0, 0)
	png, perr := toPNG(buf.Bytes())
	if perr != nil && err != nil {
		return nil, classify(err)
	}
	return png, perr
}

type cappedBuffer struct {
	bytes.Buffer
	max int
}

func (b *cappedBuffer) Write(p []byte) (int, error) {
	if b.Len()+len(p) > b.max {
		return 0, errors.New("the picture is too large")
	}
	return b.Buffer.Write(p)
}

// toPNG takes what QEMU writes: PNG, or PPM (P6) from older versions.
func toPNG(raw []byte) ([]byte, error) {
	if bytes.HasPrefix(raw, []byte("\x89PNG")) {
		return raw, nil
	}
	r := bufio.NewReader(bytes.NewReader(raw))
	var w, h, depth int
	if _, err := fmt.Fscanf(r, "P6\n%d %d\n%d\n", &w, &h, &depth); err != nil || depth != 255 || w < 1 || h < 1 || w > 7680 || h > 4320 {
		return nil, errors.New("the screen came in a format VirtoMir does not know")
	}
	img := image.NewNRGBA(image.Rect(0, 0, w, h))
	line := make([]byte, w*3)
	for y := range h {
		if _, err := io.ReadFull(r, line); err != nil {
			return nil, fmt.Errorf("read the screen: %w", err)
		}
		for x := range w {
			o := img.PixOffset(x, y)
			copy(img.Pix[o:], line[x*3:x*3+3])
			img.Pix[o+3] = 255
		}
	}
	var out bytes.Buffer
	if err := png.Encode(&out, img); err != nil {
		return nil, err
	}
	return out.Bytes(), nil
}
