package mailread

import (
	"fmt"
	"io"
	"mime"
	"net/url"
	"path"
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/emersion/go-message"
	"github.com/emersion/go-message/charset"
)

const maxNameBytes = 200

// fileName is the name a part gives itself, made safe, or "".
func fileName(h message.Header) string {
	_, disposition, _ := h.ContentDisposition()
	_, contentType, _ := h.ContentType()
	for _, name := range []string{
		disposition["filename"],
		looseParam(h.Get("Content-Disposition"), "filename"),
		contentType["name"],
		looseParam(h.Get("Content-Type"), "name"),
	} {
		if name = safeName(name); name != "" {
			return name
		}
	}
	return ""
}

var looseParams = map[string]*regexp.Regexp{
	"filename": regexp.MustCompile(`(?i)[;\s]filename(\*?)\s*=\s*("[^"]*"|[^;]*)`),
	"name":     regexp.MustCompile(`(?i)[;\s]name(\*?)\s*=\s*("[^"]*"|[^;]*)`),
}

// looseParam reads what Go's strict parser refuses and mail programs still
// send: a name with spaces and no quotes, or percent-encoded in a charset other
// than UTF-8 (RFC 2231).
func looseParam(header, param string) string {
	m := looseParams[param].FindStringSubmatch(header)
	if m == nil {
		return ""
	}
	value := strings.Trim(strings.TrimSpace(m[2]), `"`)
	if m[1] == "" {
		words := mime.WordDecoder{CharsetReader: charset.Reader}
		if decoded, err := words.DecodeHeader(value); err == nil {
			return decoded
		}
		return value
	}
	pieces := strings.SplitN(value, "'", 3)
	if len(pieces) != 3 {
		return ""
	}
	encoded, err := url.PathUnescape(pieces[2])
	if err != nil {
		return ""
	}
	r, err := charset.Reader(pieces[0], strings.NewReader(encoded))
	if err != nil {
		return encoded
	}
	decoded, _ := io.ReadAll(r)
	return string(decoded)
}

// safeName keeps what follows the last folder separator, of either system, and
// leaves out what would hide or change how the name reads.
func safeName(name string) string {
	name = strings.ToValidUTF8(name, "_")
	name = name[strings.LastIndexAny(name, `/\`)+1:]
	name = strings.Map(func(r rune) rune {
		switch {
		case unicode.IsControl(r), unicode.Is(unicode.Cf, r):
			return -1
		case strings.ContainsRune(`<>:"|?*`, r):
			return '_'
		}
		return r
	}, name)
	name = strings.Trim(name, ". ")
	if len(name) <= maxNameBytes {
		return name
	}
	ext := path.Ext(name)
	if len(ext) > 20 {
		ext = ""
	}
	end := maxNameBytes - len(ext)
	for !utf8.RuneStart(name[end]) {
		end--
	}
	return strings.TrimRight(name[:end], ". ") + ext
}

var extensions = map[string]string{
	"application/pdf": ".pdf",
	"image/gif":       ".gif",
	"image/jpeg":      ".jpg",
	"image/png":       ".png",
	"message/rfc822":  ".eml",
	"text/calendar":   ".ics",
	"text/html":       ".html",
	"text/plain":      ".txt",
}

func unnamed(n int, kind string) string {
	return fmt.Sprintf("attachment-%d%s", n, extensions[kind])
}
