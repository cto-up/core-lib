package mailer_test

import (
	"context"
	"io"
	"mime"
	"mime/multipart"
	"mime/quotedprintable"
	"net/mail"
	"strings"
	"testing"

	"github.com/cto-up/core-lib/pkg/shared/mailer"
)

// A calendar app finds the invitation in the body: the last alternative is
// text/calendar with its method, and decodes to the exact iCalendar bytes.
// The .ics file still travels as an attachment.
func TestACalendarIsTheLastAlternativeWithItsMethod(t *testing.T) {
	ics := "BEGIN:VCALENDAR\r\nMETHOD:REQUEST\r\nSUMMARY:Démo é=1\r\nEND:VCALENDAR\r\n"
	raw := compose(t, mailer.Message{
		Kind: "test", To: []string{"to@example.com"}, Subject: "Demo", Body: "<p>Hello</p>", HTML: true,
		Calendar:    &mailer.Calendar{Method: "REQUEST", ICS: []byte(ics)},
		Attachments: []mailer.Attachment{attachment("invite.ics", ics)},
	})
	msg, err := mail.ReadMessage(strings.NewReader(raw))
	if err != nil {
		t.Fatal(err)
	}
	mixed := parts(t, msg.Header.Get("Content-Type"), msg.Body)
	if len(mixed) != 2 || !strings.HasPrefix(mixed[0].contentType, "multipart/alternative") {
		t.Fatalf("want the alternatives, then the file: %+v", mixed)
	}
	alts := parts(t, mixed[0].contentType, strings.NewReader(mixed[0].body))
	if len(alts) != 3 {
		t.Fatalf("want plain, HTML and calendar, got %d", len(alts))
	}
	kind, params, err := mime.ParseMediaType(alts[2].contentType)
	if err != nil || kind != "text/calendar" || params["method"] != "REQUEST" || !strings.EqualFold(params["charset"], "UTF-8") {
		t.Fatalf("calendar part: %s %v %v", kind, params, err)
	}
	if alts[2].body != ics {
		t.Fatalf("the calendar changed on the way:\n%q", alts[2].body)
	}
}

func TestACalendarMethodThatWouldWriteAHeaderIsRefused(t *testing.T) {
	for _, method := range []string{"", "request", "REQUEST\r\nBcc: x@y.z", "REQUEST; x=1"} {
		if _, err := mailer.Compose(context.Background(), account(), mailer.Message{
			Kind: "test", To: []string{"to@example.com"}, Calendar: &mailer.Calendar{Method: method},
		}); err == nil {
			t.Errorf("method %q was accepted", method)
		}
	}
}

type part struct{ contentType, body string }

func parts(t *testing.T, contentType string, body io.Reader) []part {
	t.Helper()
	_, params, err := mime.ParseMediaType(contentType)
	if err != nil {
		t.Fatal(err)
	}
	r := multipart.NewReader(body, params["boundary"])
	var out []part
	for {
		p, err := r.NextRawPart()
		if err == io.EOF {
			return out
		}
		if err != nil {
			t.Fatal(err)
		}
		var rd io.Reader = p
		if p.Header.Get("Content-Transfer-Encoding") == "quoted-printable" {
			rd = quotedprintable.NewReader(p)
		}
		b, err := io.ReadAll(rd)
		if err != nil {
			t.Fatal(err)
		}
		out = append(out, part{p.Header.Get("Content-Type"), string(b)})
	}
}
