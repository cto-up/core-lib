package mailinbox

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/emersion/go-imap/v2"
)

// ErrNoSentFolder: the mailbox has no folder for what is sent, or none that can
// be told apart.
var ErrNoSentFolder = errors.New("this mailbox has no folder for sent emails")

// sentNames are those of a server that does not say which folder it is.
var sentNames = []string{"sent", "sent items", "sent messages", "sent mail", "inbox.sent", "inbox/sent", "envoyés", "éléments envoyés", "messages envoyés"}

// SaveSent leaves a copy of an email that was sent in the mailbox's folder for
// them, marked read, unless the server has put one there already. messageID is
// without its angle brackets. It sends nothing.
func SaveSent(ctx context.Context, m Mailbox, messageID string, raw []byte) error {
	return live.saveSent(ctx, m, messageID, raw)
}

func (r reader) saveSent(ctx context.Context, m Mailbox, messageID string, raw []byte) error {
	if err := m.check(false); err != nil {
		return err
	}
	if len(raw) > MaxMessage {
		return fmt.Errorf("the email is %d bytes; the limit is %d", len(raw), MaxMessage)
	}
	ctx, cancel := context.WithTimeout(ctx, foldersTimeout)
	defer cancel()
	s, err := r.dial(ctx, m)
	if err != nil {
		return err
	}
	defer s.close()
	folder, err := s.sentFolder()
	if err != nil {
		return err
	}
	if _, err := s.open(folder); err != nil {
		return err
	}
	there, err := s.search(&imap.SearchCriteria{Header: []imap.SearchCriteriaHeaderField{{Key: "Message-ID", Value: messageID}}})
	if err != nil || len(there) > 0 {
		return err
	}
	return s.append(folder, raw)
}

func (s *session) sentFolder() (string, error) {
	var options *imap.ListOptions
	if caps := s.client.Caps(); caps.Has(imap.CapSpecialUse) && caps.Has(imap.CapListExtended) {
		options = &imap.ListOptions{ReturnSpecialUse: true}
	}
	list, err := s.client.List("", "*", options).Collect()
	if err != nil {
		return "", s.failed("list the folders", err)
	}
	for _, f := range list {
		if slices.Contains(f.Attrs, imap.MailboxAttrSent) {
			return f.Mailbox, nil
		}
	}
	for _, name := range sentNames {
		for _, f := range list {
			if strings.EqualFold(f.Mailbox, name) && !slices.Contains(f.Attrs, imap.MailboxAttrNoSelect) {
				return f.Mailbox, nil
			}
		}
	}
	return "", ErrNoSentFolder
}

func (s *session) append(folder string, raw []byte) error {
	cmd := s.client.Append(folder, int64(len(raw)), &imap.AppendOptions{Flags: []imap.Flag{imap.FlagSeen}, Time: time.Now()})
	_, err := cmd.Write(raw)
	if err = errors.Join(err, cmd.Close()); err == nil {
		_, err = cmd.Wait()
	}
	if err != nil {
		return s.failed("leave a copy of a sent email", err)
	}
	return nil
}
