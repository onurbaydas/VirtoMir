// Package diagnose lets the panel explain itself: why a machine or a host is slow, and which
// alerts are one incident. It only draws conclusions from what VirtoMir already measures plus a
// few counters of the kernel (see Probe), states how sure it is, and says so when it finds
// nothing. The packages below it answer "what if this went away?" (whatif), describe the
// installation (selfdoc) and turn a request in plain words into a plan (ask).
package diagnose

import (
	"fmt"
	"strconv"
	"strings"
)

// Msg is a sentence for people: an English text with {name} placeholders and their values. The
// UI translates the text (web/src/lib/diagnose.ts lists every one of them).
type Msg struct {
	T string            `json:"t"`
	V map[string]string `json:"v,omitempty"`
}

// M makes a message; kv are placeholder names and values in turn.
func M(text string, kv ...any) Msg {
	m := Msg{T: text}
	for i := 0; i+1 < len(kv); i += 2 {
		if m.V == nil {
			m.V = map[string]string{}
		}
		m.V[fmt.Sprint(kv[i])] = value(kv[i+1])
	}
	return m
}

func value(v any) string {
	if f, ok := v.(float64); ok {
		if f < 10 && f != float64(int64(f)) {
			return strconv.FormatFloat(f, 'f', 1, 64)
		}
		return strconv.FormatFloat(f, 'f', 0, 64)
	}
	return fmt.Sprint(v)
}

// String is the message in English.
func (m Msg) String() string {
	if len(m.V) == 0 {
		return m.T
	}
	kv := make([]string, 0, 2*len(m.V))
	for k, v := range m.V {
		kv = append(kv, "{"+k+"}", v)
	}
	return strings.NewReplacer(kv...).Replace(m.T)
}

// Bytes writes a size the way the UI does (GiB with one decimal below 10).
func Bytes(b float64) string {
	units := []string{"B", "KiB", "MiB", "GiB", "TiB", "PiB"}
	i := 0
	for b >= 1024 && i < len(units)-1 {
		b /= 1024
		i++
	}
	if b < 10 && i > 0 {
		return strconv.FormatFloat(b, 'f', 1, 64) + " " + units[i]
	}
	return strconv.FormatFloat(b, 'f', 0, 64) + " " + units[i]
}
