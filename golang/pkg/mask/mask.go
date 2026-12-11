// cspell:ignore abcd abcde

// Package mask replaces the secrets in a text with ***.
package mask

import (
	"cmp"
	"regexp"
	"slices"
	"strings"
)

// Masked is the text that replaces a mask.
const Masked = "***"

// Apply replaces every occurrence of any of the non-empty masks in s with ***. The
// occurrences are searched in s as it is, so overlapping ones, such as abcd and cde in
// abcde, are replaced together with one ***, while adjacent ones get one *** each, and
// the stars of a replacement never match a mask.
func Apply(s string, masks []string) string {
	type span struct{ start, end int }
	var spans []span
	for _, m := range masks {
		if m == "" {
			continue
		}
		for from := 0; ; {
			i := strings.Index(s[from:], m)
			if i < 0 {
				break
			}
			spans = append(spans, span{start: from + i, end: from + i + len(m)})
			from += i + 1
		}
	}
	if len(spans) == 0 {
		return s
	}
	slices.SortFunc(spans, func(a, b span) int { return cmp.Compare(a.start, b.start) })
	var b strings.Builder
	last, cur := 0, spans[0]
	for _, sp := range spans[1:] {
		if sp.start < cur.end {
			cur.end = max(cur.end, sp.end)
			continue
		}
		b.WriteString(s[last:cur.start])
		b.WriteString(Masked)
		last, cur = cur.end, sp
	}
	b.WriteString(s[last:cur.start])
	b.WriteString(Masked)
	b.WriteString(s[cur.end:])
	return b.String()
}

// addressToken matches the parameter access_token, refresh_token or token of the query of
// an address with its non-empty value, which ends before &, a space, a quote or the end.
var addressToken = regexp.MustCompile(
	`(?i)\b((?:access_token|refresh_token|token)=)[^&\s"']+`)

// ApplyParams replaces the value of every parameter access_token, refresh_token and
// token of the form name=value in s with ***, whatever the masks are. The value ends
// before &, a white space, " or ', or at the end of s; the name stays.
func ApplyParams(s string) string {
	return addressToken.ReplaceAllString(s, "${1}"+Masked)
}
