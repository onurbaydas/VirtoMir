package sharedstore

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

type item struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

func (i item) Key() string   { return i.ID }
func (i item) Label() string { return i.Name }

func TestStore(t *testing.T) {
	path := filepath.Join(t.TempDir(), "items.json")
	s, err := Open[item]("item", path)
	if err != nil {
		t.Fatal(err)
	}
	if err := errors.Join(s.Create(item{"b", "Zed"}), s.Create(item{"a", "Zoe"}), s.Create(item{"c", "Amy"}), s.Update(item{"a", "Abe"})); err != nil {
		t.Fatal(err)
	}
	if err := s.Create(item{"a", "x"}); !errors.Is(err, ErrExists) {
		t.Errorf("twice: %v", err)
	}
	if err := errors.Join(s.Delete("nope")); !errors.Is(err, ErrNotFound) {
		t.Errorf("delete: %v", err)
	}
	if err := s.Update(item{"nope", ""}); !errors.Is(err, ErrNotFound) {
		t.Errorf("update: %v", err)
	}
	again, err := Open[item]("item", path)
	if err != nil || len(again.List()) != 3 || again.List()[0].Name != "Abe" || again.Shared().Version != 4 {
		t.Fatalf("%+v %v", again.Shared(), err)
	}
	if fi, _ := os.Stat(path); fi.Mode().Perm() != 0o600 {
		t.Errorf("mode %v", fi.Mode())
	}
	// Another member's list: older ones are not taken.
	if took, _ := again.Adopt(Shared[item]{Version: 3}); took {
		t.Error("an older list was taken")
	}
	if took, err := again.Adopt(Shared[item]{Version: 9, Items: []item{{"d", "Dan"}}}); !took || err != nil || len(again.List()) != 1 {
		t.Errorf("a newer list was not taken: %v", err)
	}
	// A failed save changes nothing.
	again.path = filepath.Join(path, "not-a-folder")
	if err := again.Create(item{"e", "Eve"}); err == nil || len(again.List()) != 1 || again.Shared().Version != 9 {
		t.Errorf("a failed save stayed: %v %+v", err, again.Shared())
	}
	if err := os.WriteFile(path, []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	if bad, err := Open[item]("item", path); err == nil || len(bad.List()) != 0 {
		t.Errorf("a broken file: %v", err)
	}
}
