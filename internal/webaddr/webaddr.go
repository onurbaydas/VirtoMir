// Package webaddr checks the addresses of other services an administrator entered, right
// before a request (often with a credential) goes there: whatever way a setting came in,
// nothing but a plain web address is ever called.
package webaddr

import (
	"errors"
	"regexp"
)

// ErrAddress is the answer to anything else.
var ErrAddress = errors.New("the address must look like https://host.example.com:8443")

var (
	// base has no user, query or fragment: a path is put behind it.
	base = regexp.MustCompile(`^(?i:https?)://([^\s/?#@\\:\[\]]+|\[[0-9A-Fa-f:.]+(%25[A-Za-z0-9._-]+)?\])(:[0-9]{1,5})?(/[^\s?#\\]*)?$`)
	full = regexp.MustCompile(`^(?i:https?)://[^\s/?#\\]+([/?#][^\r\n]*)?$`)
)

// Base checks an address that paths are appended to.
func Base(s string) error {
	if !base.MatchString(s) {
		return ErrAddress
	}
	return nil
}

// Full checks an address that is called as it is.
func Full(s string) error {
	if !full.MatchString(s) {
		return ErrAddress
	}
	return nil
}
