package email

import (
	"context"
	"errors"
	"testing"

	"github.com/tlalocweb/hulation/config"
	"github.com/tlalocweb/hulation/pkg/mailer"
	"github.com/tlalocweb/hulation/pkg/notifier"
)

func TestPushOnlyContentCannotBecomeEmail(t *testing.T) {
	b := New(mailer.New(&config.MailerConfig{Host: "127.0.0.1", Port: 1, From: "sender@example.test"}))
	env := notifier.Envelope{Subject: "Visitor title", Recipients: []notifier.DeviceAddr{{Channel: notifier.ChannelEmail, UserID: "owner", Email: "reader@example.test"}}}
	results, err := b.Deliver(context.Background(), env)
	if err != nil || len(results) != 1 {
		t.Fatalf("delivery results: %v, %v", results, err)
	}
	if results[0].OK || !errors.Is(results[0].Err, mailer.ErrInvalidMessage) {
		t.Fatalf("push-only content was accepted as email: %+v", results[0])
	}
}

func TestUnsupportedContentDoesNotAffectOtherChannels(t *testing.T) {
	results, err := New(nil).Deliver(context.Background(), notifier.Envelope{Subject: "Visitor title", Recipients: []notifier.DeviceAddr{{Channel: notifier.ChannelAPNS, UserID: "owner"}}})
	if err != nil || len(results) != 0 {
		t.Fatalf("email backend consumed a push recipient: %v, %v", results, err)
	}
}

type recordingSender struct{ messages []mailer.Message }

func (s *recordingSender) Send(_ context.Context, msg mailer.Message) error {
	s.messages = append(s.messages, msg)
	return nil
}

func TestEmailUsesOnlyExplicitChannelContent(t *testing.T) {
	recorder := &recordingSender{}
	b := &Backend{m: recorder}
	env := notifier.Envelope{Subject: "Visitor title\r\nBcc: extra@example.test", EmailSubject: "Weekly summary", HTMLBody: "<p>Summary</p>", Recipients: []notifier.DeviceAddr{
		{Channel: notifier.ChannelEmail, UserID: "first", Email: "first@example.test"},
		{Channel: notifier.ChannelEmail, UserID: "second", Email: "second@example.test"},
		{Channel: notifier.ChannelAPNS, UserID: "push"},
	}}
	results, err := b.Deliver(context.Background(), env)
	if err != nil || len(results) != 2 || len(recorder.messages) != 2 {
		t.Fatalf("delivery results: %v, %v, sends=%d", results, err, len(recorder.messages))
	}
	for i, msg := range recorder.messages {
		if !results[i].OK || msg.Subject != env.EmailSubject || msg.HTML != env.HTMLBody || len(msg.To) != 1 || msg.To[0] != env.Recipients[i].Email {
			t.Fatalf("mixed channel content or recipients: %+v, %+v", results[i], msg)
		}
	}
}

func TestEmailRequiresBothExplicitContentFields(t *testing.T) {
	for _, missing := range []string{"subject", "body"} {
		t.Run(missing, func(t *testing.T) {
			recorder := &recordingSender{}
			env := notifier.Envelope{EmailSubject: "Summary", HTMLBody: "<p>Summary</p>", Recipients: []notifier.DeviceAddr{{Channel: notifier.ChannelEmail, UserID: "owner", Email: "reader@example.test"}}}
			if missing == "subject" {
				env.EmailSubject = ""
			} else {
				env.HTMLBody = ""
			}
			results, err := (&Backend{m: recorder}).Deliver(context.Background(), env)
			if err != nil || len(results) != 1 || !errors.Is(results[0].Err, mailer.ErrInvalidMessage) || len(recorder.messages) != 0 {
				t.Fatalf("incomplete email dispatched: %v, %v, sends=%d", results, err, len(recorder.messages))
			}
		})
	}
}

func TestExplicitEmailRetainsUnconfiguredProviderError(t *testing.T) {
	env := notifier.Envelope{EmailSubject: "Summary", HTMLBody: "<p>Summary</p>", Recipients: []notifier.DeviceAddr{{Channel: notifier.ChannelEmail, UserID: "owner", Email: "reader@example.test"}}}
	results, err := New(nil).Deliver(context.Background(), env)
	if err != nil || len(results) != 1 || !errors.Is(results[0].Err, notifier.ErrNotConfigured) {
		t.Fatalf("missing provider result: %v, %v", results, err)
	}
}
