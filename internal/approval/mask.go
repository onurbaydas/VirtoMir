package approval

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"regexp"
	"strings"
)

const hidden = "•••"

var (
	secretKey = regexp.MustCompile(`(?i)pass(word|phrase|wd)?$|passw|secret|token|credential|private|psk|api-?_?key|access-?_?key|^key$|bearer|authorization|cookie`)
	userinfo  = regexp.MustCompile(`(://[^/\s:@'"]*):[^/\s@'"]+@`)
	xmlSecret = regexp.MustCompile(`(?i)(\b(?:passwd|password|secret|token)\s*=\s*)('[^']*'|"[^"]*")`)
	xmlElem   = regexp.MustCompile(`(?is)(<(password|passwd|secret|value)\b[^>/]*>)[^<]*(</)`)
)

// Mask is a body as the approver sees it: whole, with secrets blanked out.
func Mask(contentType string, body []byte) string {
	if len(body) == 0 {
		return ""
	}
	var v any
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.UseNumber()
	if dec.Decode(&v) == nil {
		var out bytes.Buffer
		enc := json.NewEncoder(&out)
		enc.SetEscapeHTML(false)
		enc.SetIndent("", "  ")
		if enc.Encode(maskValue(v)) == nil {
			return strings.TrimSpace(out.String())
		}
	}
	s := strings.ToValidUTF8(string(body), "\uFFFD")
	return userinfo.ReplaceAllString(xmlElem.ReplaceAllString(xmlSecret.ReplaceAllString(s, "$1'"+hidden+"'"), "${1}"+hidden+"$3"), "$1:"+hidden+"@")
}

func maskValue(v any) any {
	switch x := v.(type) {
	case map[string]any:
		for k, e := range x {
			if s, isText := e.(string); secretKey.MatchString(k) && (!isText || s != "") && e != nil {
				if _, yes := e.(bool); !yes { // "hasPassword": true says nothing secret
					x[k] = hidden
					continue
				}
			}
			x[k] = maskValue(e)
		}
		return x
	case []any:
		for i := range x {
			x[i] = maskValue(x[i])
		}
		return x
	case string:
		return userinfo.ReplaceAllString(x, "$1:"+hidden+"@")
	}
	return v
}

// MaskURI blanks out the secrets of a query.
func MaskURI(uri string) string {
	path, raw, ok := strings.Cut(uri, "?")
	if !ok {
		return uri
	}
	parts := strings.Split(raw, "&")
	for i, p := range parts {
		k, _, _ := strings.Cut(p, "=")
		if name, err := url.QueryUnescape(k); err != nil || secretKey.MatchString(name) {
			parts[i] = k + "=" + hidden
		}
	}
	return path + "?" + strings.Join(parts, "&")
}

// errAmbiguous: such a body may mean something else to the handler than to who reads it.
var errAmbiguous = errors.New("the request names a field twice, so it cannot be shown to somebody for approval")

// Clear checks that a JSON body has one reading: no field twice (Go also takes "Enabled" for
// "enabled", and the last one wins) and nothing after its end.
func Clear(body []byte) error {
	dec := json.NewDecoder(bytes.NewReader(body))
	if err := clearValue(dec, 0); err != nil {
		return err
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return errors.New("the request has something after the end of its JSON")
	}
	return nil
}

func clearValue(dec *json.Decoder, depth int) error {
	if depth > 64 {
		return errors.New("the request is nested too deeply")
	}
	t, err := dec.Token()
	if err != nil {
		return fmt.Errorf("invalid request body: %w", err)
	}
	d, ok := t.(json.Delim)
	if !ok {
		return nil
	}
	seen := map[string]bool{}
	for dec.More() {
		if d == '{' {
			k, err := dec.Token()
			if err != nil {
				return fmt.Errorf("invalid request body: %w", err)
			}
			name := fold(k.(string))
			if seen[name] {
				return errAmbiguous
			}
			seen[name] = true
		}
		if err := clearValue(dec, depth+1); err != nil {
			return err
		}
	}
	_, err = dec.Token()
	return err
}

// fold is how encoding/json compares names: without case, with the two letters outside ASCII
// that fold into it.
func fold(s string) string {
	return strings.NewReplacer("\u017f", "s", "\u212a", "k").Replace(strings.ToLower(s))
}
