package virt

import (
	"errors"
	"testing"
)

func TestLeaseHoldsJournal(t *testing.T) {
	c := &Client{}
	held := 0
	own, err := c.leases.take("continuous protection", false, machineKey("A"))
	if err != nil {
		t.Fatal(err)
	}
	c.OnHold(func(u string) func() {
		if u != "a" {
			t.Error(u)
		}
		held++
		own()
		return func() { held-- }
	})
	rel, err := c.leases.take("backup", false, machineKey("A"), nameKey("x"))
	if err != nil || held != 1 {
		t.Fatal(err, held)
	}
	var b *BusyError
	if _, err := c.leases.take("clone", false, machineKey("A")); !errors.As(err, &b) || held != 1 {
		t.Fatal(err, held)
	}
	rel()
	rel()
	if held != 0 {
		t.Fatal(held)
	}
	done := c.holdJournal("A")
	if held != 1 {
		t.Fatal(held)
	}
	done()
}
