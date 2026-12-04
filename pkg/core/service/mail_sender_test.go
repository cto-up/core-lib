package service

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestJudge(t *testing.T) {
	for name, tc := range map[string]struct {
		sent, bounced, complained int64
		warn                      bool
		stop                      string
	}{
		"nothing sent":                       {},
		"200 emails, 1% bounced":             {sent: 200, bounced: 2},
		"200 emails, over 1%":                {sent: 200, bounced: 3, warn: true},
		"200 emails, over 1.5%":              {sent: 200, bounced: 4, stop: MailStoppedByBounces},
		"exactly 1.5%":                       {sent: 1000, bounced: 15, warn: true},
		"a small sender, four bounces":       {sent: 10, bounced: 4},
		"a small sender, five bounces":       {sent: 199, bounced: 5, stop: MailStoppedByBounces},
		"one complaint warns":                {sent: 300, complained: 1, warn: true},
		"two complaints over 0.1% stop":      {sent: 300, complained: 2, stop: MailStoppedByComplaints},
		"two complaints in many emails warn": {sent: 5000, complained: 2, warn: true},
	} {
		t.Run(name, func(t *testing.T) {
			require.Equal(t, verdict{warn: tc.warn, stopReason: tc.stop},
				judge(MailFigures{Sent: tc.sent, Bounced: tc.bounced, Complained: tc.complained}))
		})
	}
}
