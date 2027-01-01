//go:build !linux

package power

import "errors"

// Cards knows nothing outside Linux.
func Cards() []Card { return nil }

// Arm is for Linux hosts.
func Arm([]Card) error { return errors.New("only on Linux") }
