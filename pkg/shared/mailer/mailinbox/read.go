package mailinbox

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/emersion/go-imap/v2"
)

// headersAtOnce is how many emails' headers one request asks for.
const headersAtOnce = 100

type reader struct {
	dial  func(ctx context.Context, m Mailbox) (*session, error)
	pause func(ctx context.Context, failures int) error
}

var live = reader{dial: dialTLS, pause: pause}

// pause leaves a handler's own dependency a minute to come back.
func pause(ctx context.Context, failures int) error {
	waits := [MaxTries]time.Duration{1: time.Second, 2: 5 * time.Second, 3: 15 * time.Second, 4: 40 * time.Second}
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-time.After(waits[failures]):
		return nil
	}
}

func (r reader) folders(ctx context.Context, m Mailbox) ([]string, error) {
	if err := m.check(false); err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, foldersTimeout)
	defer cancel()
	s, err := r.dial(ctx, m)
	if err != nil {
		return nil, err
	}
	defer s.close()
	return s.folders()
}

// reading is one Read of one folder.
type reading struct {
	reader
	session  *session
	store    Store
	handler  Handler
	user     string
	validity uint32

	givenUp int
	lastErr error
}

func (r reader) read(ctx context.Context, m Mailbox, store Store, h Handler) error {
	if err := m.check(true); err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, readTimeout)
	defer cancel()

	validity, last, err := store.Position(ctx)
	if err != nil {
		return fmt.Errorf("read the mailbox's position: %w", err)
	}
	s, err := r.dial(ctx, m)
	if err != nil {
		return err
	}
	defer s.close()
	box, err := s.open(m.Folder)
	if err != nil {
		return err
	}

	rd := &reading{reader: r, session: s, store: store, handler: h, user: m.User, validity: box.UIDValidity}
	switch validity {
	case 0:
		return rd.begin(ctx, box)
	case box.UIDValidity:
		err = rd.goOn(ctx, last)
	default:
		err = rd.startAgain(ctx, box)
	}
	if rd.givenUp > 0 {
		err = errors.Join(err, fmt.Errorf("%s failed %d times on %d of the emails, which it will not get again; the last time: %w",
			h.Name(), MaxTries, rd.givenUp, rd.lastErr))
	}
	return err
}

// begin takes the position, and marks the recent emails already there: were the
// mailbox rebuilt, nothing else would tell them from new ones.
func (r *reading) begin(ctx context.Context, box *imap.SelectData) error {
	newest, err := r.session.newest(box)
	if err != nil {
		return err
	}
	if err := r.save(ctx, newest); err != nil {
		return err
	}
	uids, err := r.session.search(&imap.SearchCriteria{Since: time.Now().Add(-Memory)})
	if err != nil {
		return err
	}
	return r.each(uids, func(e envelope) error {
		if e.uid > newest {
			return nil
		}
		return r.markSeen(ctx, e)
	})
}

func (r *reading) goOn(ctx context.Context, last uint32) error {
	uids, err := r.session.search(&imap.SearchCriteria{UID: []imap.UIDSet{{{Start: imap.UID(last) + 1}}}})
	if err != nil {
		return err
	}
	return r.each(uids, func(e envelope) error {
		// "last+1:*" answers the newest email even when it is older than that.
		if e.uid <= last {
			return nil
		}
		if err := r.handOver(ctx, e); err != nil {
			return err
		}
		return r.save(ctx, e.uid)
	})
}

// startAgain reads a rebuilt mailbox, whose emails all have new numbers: what
// was handed over is told by Seen, and what is older than Seen remembers by its
// date. The position is saved at the end only, because from then on neither
// check is made of an email with a higher number.
func (r *reading) startAgain(ctx context.Context, box *imap.SelectData) error {
	newest, err := r.session.newest(box)
	if err != nil {
		return err
	}
	since := time.Now().Add(-Memory)
	uids, err := r.session.search(&imap.SearchCriteria{Since: since})
	if err != nil {
		return err
	}
	err = r.each(uids, func(e envelope) error {
		newest = max(newest, e.uid)
		// The provider may have given every email the day of the rebuild.
		if e.mail.Date.Before(since) {
			return nil
		}
		return r.handOver(ctx, e)
	})
	if err != nil {
		return err
	}
	return r.save(ctx, newest)
}

// each gives the emails' headers in order, a few at a time.
func (r *reading) each(uids []imap.UID, do func(envelope) error) error {
	for len(uids) > 0 {
		n := min(headersAtOnce, len(uids))
		envelopes, err := r.session.envelopes(uids[:n], r.user)
		if err != nil {
			return err
		}
		for _, e := range envelopes {
			if err := do(e); err != nil {
				return err
			}
		}
		uids = uids[n:]
	}
	return nil
}

func (r *reading) handOver(ctx context.Context, e envelope) error {
	if e.mail.Automatic && !r.handler.Automatic() {
		return nil
	}
	seen, err := r.store.Seen(ctx, e.hash)
	if err != nil {
		return fmt.Errorf("look up whether an email was read: %w", err)
	}
	if seen {
		return nil
	}
	found, err := r.session.content(&e)
	if err != nil || !found {
		return err
	}
	claimed, err := r.claim(ctx, e.mail)
	if ctx.Err() != nil && !claimed {
		return ctx.Err()
	}
	if errors.Is(err, ErrLater) {
		return fmt.Errorf("%s stopped at an email, which it gets again at the next reading: %w", r.handler.Name(), err)
	}
	if err != nil {
		r.givenUp, r.lastErr = r.givenUp+1, err
	}
	// Nothing is kept of an email nobody claims.
	if !claimed && err == nil {
		return nil
	}
	return r.markSeen(ctx, e)
}

func (r *reading) claim(ctx context.Context, m Mail) (claimed bool, err error) {
	for try := 1; ; try++ {
		tryCtx, cancel := context.WithTimeout(ctx, claimTimeout)
		claimed, err = r.handler.Claim(tryCtx, m)
		cancel()
		if err == nil {
			return claimed, nil
		}
		if errors.Is(err, ErrLater) || try == MaxTries || r.pause(ctx, try) != nil {
			return false, err
		}
	}
}

// markSeen and save outlive a stop: the email is already handed over.
func (r *reading) markSeen(ctx context.Context, e envelope) error {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), storeTimeout)
	defer cancel()
	if err := r.store.MarkSeen(ctx, e.hash); err != nil {
		return fmt.Errorf("remember an email as read: %w", err)
	}
	return nil
}

func (r *reading) save(ctx context.Context, uid uint32) error {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), storeTimeout)
	defer cancel()
	if err := r.store.Save(ctx, r.validity, uid); err != nil {
		return fmt.Errorf("save the mailbox's position: %w", err)
	}
	return nil
}
