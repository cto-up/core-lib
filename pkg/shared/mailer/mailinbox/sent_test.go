package mailinbox

import (
	"context"
	"testing"

	"github.com/emersion/go-imap/v2"
	"github.com/emersion/go-imap/v2/imapserver"
	"github.com/stretchr/testify/require"
)

// List says which folder is for sent emails, which the server in memory cannot.
func (w watched) List(out *imapserver.ListWriter, ref string, patterns []string, options *imap.ListOptions) error {
	w.a.mu.Lock()
	sent := w.a.sent
	w.a.mu.Unlock()
	if sent != "" {
		return out.WriteList(&imap.ListData{Mailbox: sent, Delim: '/', Attrs: []imap.MailboxAttr{imap.MailboxAttrSent}})
	}
	return w.Session.List(out, ref, patterns, options)
}

func (a *account) count(folder string) uint32 {
	a.t.Helper()
	st, err := a.mailbox.Status(folder, &imap.StatusOptions{NumMessages: true, NumUnseen: true})
	require.NoError(a.t, err)
	require.Zero(a.t, *st.NumUnseen, "a copy is marked read")
	return *st.NumMessages
}

func TestSaveSentLeavesOneCopy(t *testing.T) {
	a := newAccount(t)
	save := func(id string) error {
		return a.reader().saveSent(context.Background(), a.box(), id+"@client.test", []byte(email(id)))
	}
	require.ErrorIs(t, save("one"), ErrNoSentFolder)

	require.NoError(t, a.mailbox.Create("Sent Items", nil))
	require.NoError(t, save("one"))
	require.NoError(t, save("one"), "the server may have put it there itself")
	require.EqualValues(t, 1, a.count("Sent Items"))
	require.NoError(t, save("two"))
	require.EqualValues(t, 2, a.count("Sent Items"))

	require.NoError(t, a.mailbox.Create("Gesendet", nil))
	a.mu.Lock()
	a.sent = "Gesendet"
	a.mu.Unlock()
	require.NoError(t, save("one"))
	require.EqualValues(t, 1, a.count("Gesendet"), "what the server says goes before a name")
}
