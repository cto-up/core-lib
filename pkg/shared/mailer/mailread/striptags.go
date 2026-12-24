package mailread

import (
	"html"
	"regexp"
	"strings"
)

// Elements whose content is never text a reader sees. Go's regexp has no
// backreferences, hence one pattern per element.
var invisibleElements = []*regexp.Regexp{
	regexp.MustCompile(`(?is)<head\b.*?</head\s*>`),
	regexp.MustCompile(`(?is)<style\b.*?</style\s*>`),
	regexp.MustCompile(`(?is)<script\b.*?</script\s*>`),
}

var lineBreak = regexp.MustCompile(`(?i)<br\s*/?>`)

var anchor = regexp.MustCompile(`(?is)<a\b[^>]*?\bhref\s*=\s*"([^"]*)"[^>]*>(.*?)</a\s*>`)

// linkTargets writes each link as "text (target)", or the target alone when
// the text already is it.
func linkTargets(s string) string {
	return anchor.ReplaceAllStringFunc(s, func(a string) string {
		m := anchor.FindStringSubmatch(a)
		target := strings.TrimPrefix(html.UnescapeString(strings.TrimSpace(m[1])), "mailto:")
		text := strings.TrimSpace(html.UnescapeString(stripMarkup(m[2])))
		if text == "" || text == target {
			return html.EscapeString(target)
		}
		return m[2] + " (" + html.EscapeString(target) + ")"
	})
}

// StripTags produces the plain-text alternative. It is deliberately crude — it
// is a fallback for a client that cannot render HTML at all, not a renderer.
func StripTags(s string) string {
	for _, re := range invisibleElements {
		s = re.ReplaceAllString(s, "")
	}
	s = lineBreak.ReplaceAllString(s, "\n")
	return collapseBlankLines(html.UnescapeString(stripMarkup(linkTargets(s))))
}

func stripMarkup(s string) string {
	var b strings.Builder
	depth := 0
	for _, r := range s {
		switch {
		case r == '<':
			depth++
		case r == '>' && depth > 0:
			depth--
		case depth == 0:
			b.WriteRune(r)
		}
	}
	return b.String()
}

// collapseBlankLines trims each line and keeps at most one blank line in a row,
// so a template's indentation does not become the text's.
func collapseBlankLines(s string) string {
	var out []string
	for _, line := range strings.Split(s, "\n") {
		line = strings.TrimSpace(line)
		if line == "" && (len(out) == 0 || out[len(out)-1] == "") {
			continue
		}
		out = append(out, line)
	}
	return strings.TrimSpace(strings.Join(out, "\n"))
}
