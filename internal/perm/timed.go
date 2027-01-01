package perm

import (
	"crypto/rand"
	"encoding/hex"
	"strconv"
	"strings"
	"time"
)

// Rights for a limited time are ordinary grants whose ID says when they end. The ID cannot be
// changed once a grant exists, every member of a cluster has it, and members of an older
// version simply keep the grant until it is deleted.

const timedPrefix = "until-"

// TimedID is the ID of a grant that ends.
func TimedID(until time.Time) string {
	b := make([]byte, 6)
	_, _ = rand.Read(b)
	return timedPrefix + strconv.FormatInt(until.Unix(), 10) + "-" + hex.EncodeToString(b)
}

// Until is when a grant ends; ok is false for one without an end. An ID that looks like one
// with an end but cannot be read has ended.
func (g Grant) Until() (at time.Time, ok bool) {
	rest, ok := strings.CutPrefix(g.ID, timedPrefix)
	if !ok {
		return time.Time{}, false
	}
	sec, _, _ := strings.Cut(rest, "-")
	n, err := strconv.ParseInt(sec, 10, 64)
	if err != nil {
		return time.Unix(0, 0), true
	}
	return time.Unix(n, 0), true
}

// Over tells whether a grant has ended.
func (g Grant) Over(now time.Time) bool {
	at, ok := g.Until()
	return ok && !now.Before(at)
}
