package mailer_test

import (
	"encoding/base64"
	"fmt"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/cto-up/core-lib/pkg/shared/mailer"
)

func TestReadBodyPrefersPlainTextAndFallsBackToHTML(t *testing.T) {
	const htmlOnly = "MIME-Version: 1.0\r\n" +
		"Content-Type: text/html; charset=utf-8\r\n\r\n" +
		"<p>Invoice <b>4821</b> is due</p>"
	text, html := mailer.ReadBody(strings.NewReader(htmlOnly))
	if html == "" {
		t.Error("the HTML body was dropped")
	}
	if !strings.Contains(text, "Invoice") {
		t.Errorf("an HTML-only message left text empty: %q", text)
	}
}

func TestReadBodySurvivesNonsense(t *testing.T) {
	text, html := mailer.ReadBody(strings.NewReader("\x00\x01 not a message"))
	if text != "" || html != "" {
		t.Errorf("got %q / %q", text, html)
	}
}

// A message with an attachment nests the text inside multipart/mixed →
// multipart/alternative; the attachment itself is never read as text.
func TestReadBodyFindsTheTextUnderAnAttachment(t *testing.T) {
	raw := "MIME-Version: 1.0\r\nSubject: Devis\r\n" +
		"Content-Type: multipart/mixed; boundary=outer\r\n\r\n" +
		"--outer\r\n" +
		"Content-Type: multipart/alternative; boundary=inner\r\n\r\n" +
		"--inner\r\nContent-Type: text/plain; charset=utf-8\r\n\r\nLe devis est en pièce jointe.\r\n" +
		"--inner\r\nContent-Type: text/html; charset=utf-8\r\n\r\n<p>Le devis est en pièce jointe.</p>\r\n" +
		"--inner--\r\n" +
		"--outer\r\nContent-Type: text/plain\r\nContent-Disposition: attachment; filename=notes.txt\r\n\r\nnot the body\r\n" +
		"--outer--\r\n"

	text, html := mailer.ReadBody(strings.NewReader(raw))
	if strings.TrimSpace(text) != "Le devis est en pièce jointe." {
		t.Errorf("text = %q", text)
	}
	if !strings.Contains(html, "<p>") {
		t.Errorf("html = %q", html)
	}
}

func TestReadBodyDecodesALatin1Message(t *testing.T) {
	raw := "MIME-Version: 1.0\r\nContent-Type: text/plain; charset=iso-8859-1\r\n" +
		"Content-Transfer-Encoding: quoted-printable\r\n\r\nLe devis =E0 jour\r\n"
	text, _ := mailer.ReadBody(strings.NewReader(raw))
	if strings.TrimSpace(text) != "Le devis à jour" {
		t.Errorf("text = %q", text)
	}
}

func TestReadBodyLimitCutsALongBodyAndSaysSo(t *testing.T) {
	const limit = 1 << 20
	alternative := func(text, html string) string {
		return "MIME-Version: 1.0\r\nContent-Type: multipart/alternative; boundary=b\r\n\r\n" +
			"--b\r\nContent-Type: text/plain; charset=utf-8\r\n\r\n" + text +
			"\r\n--b\r\nContent-Type: text/html; charset=utf-8\r\n\r\n" + html + "\r\n--b--\r\n"
	}
	attachmentFirst := "MIME-Version: 1.0\r\nContent-Type: multipart/mixed; boundary=b\r\n\r\n" +
		"--b\r\nContent-Type: application/pdf\r\nContent-Disposition: attachment; filename=a.pdf\r\n\r\n" +
		strings.Repeat("a", 1000) + "\r\n--b\r\nContent-Type: text/plain\r\n\r\nhello\r\n--b--\r\n"
	textFirst := "MIME-Version: 1.0\r\nContent-Type: multipart/mixed; boundary=b\r\n\r\n" +
		"--b\r\nContent-Type: text/plain\r\n\r\nhello\r\n" +
		"--b\r\nContent-Type: application/pdf\r\nContent-Disposition: attachment; filename=a.pdf\r\n\r\n" +
		strings.Repeat("a", 1000) + "\r\n--b--\r\n"

	for name, c := range map[string]struct {
		raw        string
		text, html string
		cut        bool
	}{
		"both fit":       {alternative("hi", "<p>hi</p>"), "hi", "<p>hi</p>", false},
		"exactly":        {alternative(strings.Repeat("a", limit), "x"), strings.Repeat("a", limit), "x", false},
		"a long text":    {alternative(strings.Repeat("a", 20<<20), "x"), strings.Repeat("a", limit), "x", true},
		"a long html":    {alternative("x", strings.Repeat("a", limit+1)), "x", strings.Repeat("a", limit), true},
		"a whole letter": {alternative("a"+strings.Repeat("é", limit/2), "x"), "a" + strings.Repeat("é", limit/2-1), "x", true},
		"a message whose end is missing, in its text":          {alternative("hello world", "x")[:130], "hello world", "", true},
		"a message whose end is missing, before its text":      {attachmentFirst[:400], "", "", true},
		"a message whose end is missing, past all of its text": {textFirst[:400], "hello", "", false},
	} {
		t.Run(name, func(t *testing.T) {
			text, html, cut := mailer.ReadBodyLimit(strings.NewReader(c.raw), limit)
			if text != c.text || html != c.html || cut != c.cut {
				t.Errorf("got %d %.20q / %d %.20q / %v, want %d / %d / %v", len(text), text, len(html), html, cut, len(c.text), len(c.html), c.cut)
			}
		})
	}
}

const maxPart = 1 << 20

// multipartOf is a multipart entity: headers of its own, then its parts.
func multipartOf(kind, boundary string, parts ...string) string {
	return fmt.Sprintf("Content-Type: multipart/%s; boundary=%s\r\n\r\n--%s\r\n%s\r\n--%s--\r\n",
		kind, boundary, boundary, strings.Join(parts, "\r\n--"+boundary+"\r\n"), boundary)
}

func file(headers, data string) string {
	return headers + "\r\nContent-Transfer-Encoding: base64\r\n\r\n" + base64.StdEncoding.EncodeToString([]byte(data))
}

const (
	plain = "Content-Type: text/plain; charset=utf-8\r\n\r\nCi-joint la facture."
	logo  = "Content-Type: image/png; name=logo.png\r\nContent-ID: <logo@acme>\r\nContent-Disposition: attachment; filename=logo.png"
)

func TestReadMessageTellsTheInvoiceFromTheLogo(t *testing.T) {
	raw := multipartOf("mixed", "a",
		multipartOf("related", "b",
			multipartOf("alternative", "c", plain, "Content-Type: text/html\r\n\r\n<p>Ci-joint</p><img src=\"cid:logo%40acme\">"),
			file(logo, "PNG")),
		file("Content-Type: application/pdf\r\nContent-Disposition: inline; filename=facture-112.pdf", "%PDF"),
		file("Content-Type: image/jpeg\r\nContent-Disposition: inline; filename=photo.jpg", "JPG"))

	text, html, parts := mailer.ReadMessage(strings.NewReader(raw), maxPart)

	assert.Equal(t, "Ci-joint la facture.", text)
	assert.Contains(t, html, "<img")
	assert.Equal(t, []mailer.Part{
		{Name: "logo.png", ContentType: "image/png", Size: 3, Inline: true, Data: []byte("PNG")},
		{Name: "facture-112.pdf", ContentType: "application/pdf", Size: 4, Data: []byte("%PDF")},
		{Name: "photo.jpg", ContentType: "image/jpeg", Size: 3, Data: []byte("JPG")},
	}, parts)
}

func TestReadMessageNamesAFileOverTheLimitWithoutItsData(t *testing.T) {
	raw := multipartOf("mixed", "a", plain,
		file("Content-Type: application/pdf\r\nContent-Disposition: attachment; filename=at.pdf", strings.Repeat("a", 1000)),
		file("Content-Type: application/pdf\r\nContent-Disposition: attachment; filename=over.pdf", strings.Repeat("a", 1001)),
		file("Content-Type: application/pdf\r\nContent-Disposition: attachment; filename=after.pdf", "b"))

	text, _, parts := mailer.ReadMessage(strings.NewReader(raw), 1000)

	assert.Equal(t, "Ci-joint la facture.", text)
	require.Len(t, parts, 3)
	assert.Len(t, parts[0].Data, 1000)
	assert.Equal(t, mailer.Part{Name: "over.pdf", ContentType: "application/pdf", Size: 1001}, parts[1])
	assert.Equal(t, []byte("b"), parts[2].Data)
}

func TestReadMessageMakesFileNamesSafe(t *testing.T) {
	long := strings.Repeat("é", 150) + ".pdf"
	for name, c := range map[string]struct{ disposition, want string }{
		"plain":                       {`attachment; filename="facture.pdf"`, "facture.pdf"},
		"none":                        {`attachment`, "attachment-1.pdf"},
		"a path":                      {`attachment; filename="../../etc/passwd"`, "passwd"},
		"a Windows path":              {`attachment; filename="C:\\Users\\marc\\facture.pdf"`, "facture.pdf"},
		"an encoded path":             {`attachment; filename*=utf-8''..%2F..%2Fetc%2Fpasswd`, "passwd"},
		"only dots":                   {`attachment; filename=".."`, "attachment-1.pdf"},
		"a folder":                    {`attachment; filename="etc/"`, "attachment-1.pdf"},
		"hidden":                      {`attachment; filename=".bashrc"`, "bashrc"},
		"a NUL and a line end":        {`attachment; filename*=utf-8''a%00b%0D%0A.pdf`, "ab.pdf"},
		"reversed to look like a pdf": {`attachment; filename*=utf-8''facture%E2%80%AEfdp.exe`, "facturefdp.exe"},
		"reserved on Windows":         {`attachment; filename="a:b*.pdf"`, "a_b_.pdf"},
		"encoded words":               {`attachment; filename="=?utf-8?B?ZMOpdmlzLnBkZg==?="`, "dévis.pdf"},
		"encoded words, latin1":       {`attachment; filename="=?iso-8859-1?Q?d=E9vis.pdf?="`, "dévis.pdf"},
		"RFC 2231":                    {`attachment; filename*=UTF-8''d%C3%A9vis%20112.pdf`, "dévis 112.pdf"},
		"RFC 2231, latin1":            {`attachment; filename*=iso-8859-1''d%E9vis.pdf`, "dévis.pdf"},
		"RFC 2231, in pieces":         {`attachment; filename*0*=utf-8''d%C3%A9; filename*1=vis.pdf`, "dévis.pdf"},
		"spaces without quotes":       {`attachment; filename=mon devis.pdf`, "mon devis.pdf"},
		"too long":                    {`attachment; filename="` + long + `"`, strings.Repeat("é", 98) + ".pdf"},
	} {
		t.Run(name, func(t *testing.T) {
			raw := multipartOf("mixed", "a", plain, file("Content-Type: application/pdf\r\nContent-Disposition: "+c.disposition, "x"))
			_, _, parts := mailer.ReadMessage(strings.NewReader(raw), maxPart)
			require.Len(t, parts, 1)
			assert.Equal(t, c.want, parts[0].Name)
		})
	}
}

func TestReadMessageGoesOnPastWhatItCannotDecode(t *testing.T) {
	raw := multipartOf("mixed", "a",
		"Content-Type: text/plain; charset=x-nobody\r\n\r\nBonjour \xe9",
		"Content-Type: text/csv; charset=iso-8859-1\r\nContent-Disposition: attachment; filename=a.csv\r\n\r\nd\xe9vis",
		"Content-Type: application/pdf; name=b.pdf\r\nContent-Transfer-Encoding: x-nobody\r\n\r\nabc",
		file("Content-Type: application/pdf; name=c.pdf", "%PDF"))

	text, _, parts := mailer.ReadMessage(strings.NewReader(raw), maxPart)

	assert.Equal(t, "Bonjour \uFFFD", text)
	assert.Equal(t, []mailer.Part{
		{Name: "a.csv", ContentType: "text/csv", Size: 5, Data: []byte("d\xe9vis")},
		{Name: "b.pdf", ContentType: "application/pdf", Size: 3},
		{Name: "c.pdf", ContentType: "application/pdf", Size: 4, Data: []byte("%PDF")},
	}, parts)

	before, _ := mailer.ReadBody(strings.NewReader(raw))
	assert.Empty(t, before, "ReadBody answers what it always did")
}

func TestReadMessageKeepsUnnamedParts(t *testing.T) {
	raw := multipartOf("mixed", "a", plain,
		"Content-Type: text/plain\r\n\r\n-- the list's footer",
		"Content-Type: text/calendar; method=REPLY\r\n\r\nBEGIN:VCALENDAR",
		"Content-Type: message/rfc822\r\n\r\nSubject: forwarded\r\n\r\nhello")

	_, _, parts := mailer.ReadMessage(strings.NewReader(raw), maxPart)

	require.Len(t, parts, 3)
	assert.True(t, parts[0].Inline)
	assert.Equal(t, "attachment-2.ics", parts[1].Name)
	assert.False(t, parts[1].Inline)
	assert.Equal(t, "Subject: forwarded\r\n\r\nhello", string(parts[2].Data))
}

func TestReadMessageStopsAtTooManyParts(t *testing.T) {
	const most = 1000
	for _, n := range []int{most, most + 1} {
		files := []string{plain}
		for range n {
			files = append(files, file("Content-Type: application/pdf; name=a.pdf", "x"))
		}
		text, _, parts := mailer.ReadMessage(strings.NewReader(multipartOf("mixed", "a", files...)), maxPart)
		assert.Equal(t, "Ci-joint la facture.", text)
		assert.Len(t, parts, most)
	}
}

func TestReadMessageStopsAtTooManyLevels(t *testing.T) {
	nested := func(levels int) string {
		raw := plain
		for i := range levels {
			raw = multipartOf("mixed", fmt.Sprintf("b%d.", i), raw)
		}
		return raw
	}
	text, _, _ := mailer.ReadMessage(strings.NewReader(nested(100)), maxPart)
	assert.Equal(t, "Ci-joint la facture.", text)
	text, _, _ = mailer.ReadMessage(strings.NewReader(nested(101)), maxPart)
	assert.Empty(t, text)
}
