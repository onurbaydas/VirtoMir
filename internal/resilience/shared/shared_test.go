package shared

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

type conf struct {
	N    int            `json:"n"`
	Tags map[string]int `json:"tags"`
}

func check(c *conf) error {
	if c.N < 0 {
		return Invalidf("n is negative")
	}
	if c.Tags == nil {
		c.Tags = map[string]int{}
	}
	return nil
}

func TestDocument(t *testing.T) {
	path := filepath.Join(t.TempDir(), "doc.json")
	a, err := Open("doc", path, check)
	if err != nil {
		t.Fatal(err)
	}
	var told Envelope
	a.OnChange(func(e Envelope) { told = e })
	a.Get().Tags["x"] = 1 // a copy: changes nothing
	if len(a.Get().Tags) != 0 {
		t.Error("a reader changed the document")
	}
	if _, err := a.Change(func(c *conf) error { c.N = -1; return nil }); !errors.Is(err, ErrInvalid) || a.Get().N != 0 {
		t.Errorf("bad value: %v %+v", err, a.Get())
	}
	if _, err := a.Change(func(c *conf) error { c.N = 7; return nil }); err != nil || told.Version != 1 {
		t.Fatalf("change: %v, told %+v", err, told)
	}

	b, _ := Open("doc", "", check)
	if ok, err := b.Adopt(a.Envelope()); !ok || err != nil || b.Get().N != 7 {
		t.Errorf("adopt: %v %v", ok, err)
	}
	if ok, _ := b.Adopt(a.Envelope()); ok {
		t.Error("the same version was taken twice")
	}
	if ok, err := b.Adopt(Envelope{Version: 9, Value: []byte(`{"n":-3}`)}); ok || err == nil {
		t.Error("a bad copy was taken over")
	}
	again, err := Open("doc", path, check)
	if err != nil || again.Get().N != 7 || again.Envelope().Version != 1 {
		t.Errorf("reopened: %v %+v", err, again.Get())
	}

	_ = os.WriteFile(path, []byte("{oops"), 0o600)
	broken, err := Open("doc", path, check)
	if err == nil || broken == nil || broken.Get().N != 0 {
		t.Errorf("a broken file: %v", err)
	}
}
