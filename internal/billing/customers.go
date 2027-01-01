package billing

import (
	"bytes"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"image"
	"image/draw"
	"image/png"
	"math"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode"
)

// Party is a seller or customer as invoices name it.
type Party struct {
	Name    string `json:"name"`
	Address string `json:"address,omitempty"` // lines
	TaxID   string `json:"taxId,omitempty"`
	Email   string `json:"email,omitempty"`
}

// Brand is how a customer's portal looks. The logo is a file of its own.
type Brand struct {
	Title  string `json:"title,omitempty"`
	Accent string `json:"accent,omitempty"` // #rrggbb
	// Domain is the name their people open the portal under.
	Domain string `json:"domain,omitempty"`
	// Logo is the checksum of the picture; "" without one.
	Logo string `json:"logo,omitempty"`
}

// Customer owns projects; whoever is in one of them is one of their people.
type Customer struct {
	ID string `json:"id"`
	Party
	Projects  []string `json:"projects"`
	PriceList string   `json:"priceList,omitempty"` // "": the usual one
	Discount  Dec      `json:"discount"`            // percent
	// TaxFree customers pay none; TaxNote says why on the invoice.
	TaxFree bool   `json:"taxFree,omitempty"`
	TaxNote string `json:"taxNote,omitempty"`
	Brand   Brand  `json:"brand"`
}

func text(what, s string, least, most int) error {
	n := len([]rune(s))
	if n < least {
		return invalidf("fill in the %s", what)
	}
	if n > most {
		return invalidf("the %s has at most %d characters", what, most)
	}
	if strings.ContainsFunc(s, func(r rune) bool { return unicode.IsControl(r) && r != '\n' }) {
		return invalidf("the %s has characters that cannot be printed", what)
	}
	return nil
}

var (
	mailRE   = regexp.MustCompile(`^[^\s@<>"',;:]+@[A-Za-z0-9.-]+$`)
	domainRE = regexp.MustCompile(`^([a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?\.)+[a-z0-9-]{2,63}$`)
	colorRE  = regexp.MustCompile(`^#[0-9a-f]{6}$`)
)

// Tidy checks a party.
func (p Party) Tidy() (Party, error) {
	p.Name, p.Address, p.TaxID, p.Email = strings.TrimSpace(p.Name), strings.TrimSpace(strings.ReplaceAll(p.Address, "\r\n", "\n")), strings.TrimSpace(p.TaxID), strings.TrimSpace(p.Email)
	if err := text("name", p.Name, 1, 120); err != nil {
		return p, err
	}
	if err := text("address", p.Address, 0, 500); err != nil {
		return p, err
	}
	if err := text("tax number", p.TaxID, 0, 60); err != nil {
		return p, err
	}
	if strings.ContainsAny(p.Name+p.TaxID, "\n") {
		return p, invalidf("a name and a tax number are one line")
	}
	if p.Email != "" && (len(p.Email) > 254 || !mailRE.MatchString(p.Email)) {
		return p, invalidf("%q is not an e-mail address", p.Email)
	}
	return p, nil
}

// Tidy checks a customer on its own.
func (c Customer) Tidy() (Customer, error) {
	var err error
	if c.Party, err = c.Party.Tidy(); err != nil {
		return c, err
	}
	c.Projects = slices.Compact(slices.Sorted(slices.Values(c.Projects)))
	if c.Projects == nil {
		c.Projects = []string{}
	}
	if c.Discount < 0 || c.Discount > 100*1e6 {
		return c, invalidf("a discount is between 0 and 100 percent")
	}
	c.TaxNote = strings.TrimSpace(c.TaxNote)
	if err := text("reason", c.TaxNote, 0, 300); err != nil {
		return c, err
	}
	if c.TaxFree && c.TaxNote == "" {
		return c, invalidf("say why no tax is charged; it is printed on the invoice")
	}
	c.Brand, err = c.Brand.tidy()
	return c, err
}

func (b Brand) tidy() (Brand, error) {
	b.Title, b.Accent, b.Domain = strings.TrimSpace(b.Title), strings.ToLower(strings.TrimSpace(b.Accent)), strings.Trim(strings.ToLower(strings.TrimSpace(b.Domain)), ".")
	if err := text("title", b.Title, 0, 40); err != nil {
		return b, err
	}
	if strings.Contains(b.Title, "\n") {
		return b, invalidf("the title is one line")
	}
	if b.Domain != "" && (len(b.Domain) > 253 || !domainRE.MatchString(b.Domain)) {
		return b, invalidf("%q is not a domain name like cloud.example.com", b.Domain)
	}
	if b.Accent != "" {
		if !colorRE.MatchString(b.Accent) {
			return b, invalidf("a colour looks like #2343b8")
		}
	}
	return b, nil
}

// ---- Colours ------------------------------------------------------------------------------

// The surfaces of the light and the dark theme (web/src/app.css) that the accent is seen on.
var surfaces = []string{"#dcd7cb", "#262421"}

// least contrast of parts of the interface with what is around them (WCAG 2.2, 1.4.11), and
// of white text on the accent (1.4.3).
const (
	leastPart = 3.0
	leastText = 4.5
)

func rgb(c string) [3]float64 {
	v, _ := strconv.ParseUint(c[1:], 16, 32)
	return [3]float64{float64(v >> 16), float64(v >> 8 & 255), float64(v & 255)}
}

func luminance(c [3]float64) float64 {
	l := 0.0
	for i, w := range []float64{0.2126, 0.7152, 0.0722} {
		x := c[i] / 255
		if x <= 0.04045 {
			x /= 12.92
		} else {
			x = math.Pow((x+0.055)/1.055, 2.4)
		}
		l += w * x
	}
	return l
}

func contrast(a, b string) float64 {
	x, y := luminance(rgb(a)), luminance(rgb(b))
	return (max(x, y) + 0.05) / (min(x, y) + 0.05)
}

// Accents are the colours of the two themes made from the one a customer chose.
type Accents struct {
	Light string `json:"light"`
	Dark  string `json:"dark"`
}

// ForThemes gives the accent of each theme: the chosen colour, or the nearest shade of it that
// can be read there.
func ForThemes(c string) Accents {
	return Accents{Light: shade(c, surfaces[0]), Dark: shade(c, surfaces[1])}
}

func fits(c, surface string) bool {
	return contrast(c, surface) >= leastPart && contrast(c, "#ffffff") >= leastText
}

// shade mixes as little black or white into c as makes it fit.
func shade(c, surface string) string {
	from := rgb(c)
	best, dist := "", math.Inf(1)
	for i := -100; i <= 100; i++ { // to black, to white
		to, f := 0.0, float64(-i)/100
		if i > 0 {
			to, f = 255, float64(i)/100
		}
		x := fmt.Sprintf("#%02x%02x%02x", int(math.Round(from[0]+(to-from[0])*f)), int(math.Round(from[1]+(to-from[1])*f)), int(math.Round(from[2]+(to-from[2])*f)))
		if math.Abs(float64(i)) < dist && fits(x, surface) {
			best, dist = x, math.Abs(float64(i))
		}
	}
	return best
}

// ---- Logos --------------------------------------------------------------------------------

// The most a logo may be.
const (
	MaxLogo     = 512 << 10
	maxLogoSide = 1024
)

// CleanLogo reads a PNG and writes a new one of its pixels alone: whatever else was in the file
// does not reach a browser. Other formats, SVG above all, are refused.
func CleanLogo(raw []byte) ([]byte, error) {
	if len(raw) > MaxLogo {
		return nil, invalidf("a logo has at most %d KiB", MaxLogo>>10)
	}
	c, err := png.DecodeConfig(bytes.NewReader(raw))
	if err != nil {
		return nil, invalidf("a logo is a PNG picture")
	}
	if c.Width < 16 || c.Height < 16 || c.Width > maxLogoSide || c.Height > maxLogoSide {
		return nil, invalidf("a logo is 16 to %d pixels wide and high; this one is %d × %d", maxLogoSide, c.Width, c.Height)
	}
	img, err := png.Decode(bytes.NewReader(raw))
	if err != nil {
		return nil, invalidf("the picture cannot be read")
	}
	flat := image.NewNRGBA(image.Rect(0, 0, c.Width, c.Height))
	draw.Draw(flat, flat.Bounds(), img, img.Bounds().Min, draw.Src)
	var out bytes.Buffer
	if err := png.Encode(&out, flat); err != nil {
		return nil, err
	}
	return out.Bytes(), nil
}

func newID() string {
	b := make([]byte, 6)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}
