package db

import (
	"strings"
	"testing"

	. "github.com/misty-org/misty-server/internal/platform/db"
)

const reportsOwner = "reports-owner@example.com"

func (f reportsFixture) hourPasses(t *testing.T) {
	t.Helper()
	exec(t, f.database, `UPDATE email_outbox SET updated_at=updated_at-interval '61 minutes' WHERE kind='new_reports'`)
}

func TestTheOwnerIsEmailedAboutNewReportsAtMostOnceAnHour(t *testing.T) {
	t.Setenv("MISTY_OWNER_EMAIL", reportsOwner)
	f, mail := newReportsFixture(t), &fakeMailjet{}
	sentAfter := func(want int, when string) {
		t.Helper()
		deliverAll(t, f.database, mail)
		if len(mail.sent) != want {
			t.Fatalf("%s: %d emails, want %d", when, len(mail.sent), want)
		}
	}
	sentAfter(0, "before any report")
	first := f.report(t, f.cat, f.ben)
	sentAfter(1, "after the first report")
	if got := mail.sent[0]; got.To != reportsOwner || !strings.Contains(got.Text, "1 report is open.") {
		t.Fatalf("sent %+v", got)
	}
	f.hourPasses(t)
	sentAfter(1, "an hour later with nothing new")

	f.report(t, f.ben, f.cat)
	sentAfter(2, "after a second report, an hour later")
	f.report(t, f.owner, f.ben)
	sentAfter(2, "after a third report within the hour")
	f.hourPasses(t)
	sentAfter(3, "once the hour is over")
	if got := mail.sent[2]; !strings.Contains(got.Text, "3 reports are open.") {
		t.Fatalf("sent %+v", got)
	}

	fourth := f.report(t, f.owner, f.cat)
	f.hourPasses(t)
	for _, id := range []string{first, fourth} {
		if _, err := f.database.SettleOperatorReport(f.ctx, id, "dismissed"); err != nil {
			t.Fatal(err)
		}
	}
	sentAfter(3, "after the only new report was settled")
}

func TestTheReportsEmailCarriesNoNamesOrMessages(t *testing.T) {
	t.Setenv("MISTY_OWNER_EMAIL", reportsOwner)
	f, mail := newReportsFixture(t), &fakeMailjet{}
	direct, _, err := f.database.CreateSpaceChannel(f.ctx, f.ben.ID, f.space.ID, NewSpaceChannel{Audience: ChannelAudienceDirect, PeerUserID: f.cat.ID})
	if err != nil {
		t.Fatal(err)
	}
	said, _, err := f.database.CreateSpaceConversationMessageWithReferencesAndClientNonce(f.ctx, f.ben.ID, f.space.ID, direct.ID,
		[]MessageSpan{{Type: "text", Text: "a private sentence"}}, nil, nil, "", "")
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := f.database.CreateSpaceReport(f.ctx, f.cat.ID, f.space.ID, NewSpaceReport{MessageID: said.ID, Reason: "harassment", Note: "a private note"}); err != nil {
		t.Fatal(err)
	}
	deliverAll(t, f.database, mail)
	if len(mail.sent) != 1 || !strings.Contains(mail.sent[0].Text, "only you can see it") {
		t.Fatalf("sent %+v", mail.sent)
	}
	stored := text(t, f.database, `SELECT row_to_json(e)::text FROM email_outbox e WHERE kind='new_reports'`)
	for _, secret := range []string{"a private sentence", "a private note", "harassment", f.space.Name, f.space.ID, f.ben.ID, f.cat.ID, f.ben.Username, f.cat.Username, f.ben.Email} {
		if strings.Contains(mail.sent[0].Subject+mail.sent[0].Text+mail.sent[0].HTML+stored, secret) {
			t.Errorf("the email or its record holds %q", secret)
		}
	}
}

func TestAFailedReportsEmailIsRetriedWithoutASecondOne(t *testing.T) {
	t.Setenv("MISTY_OWNER_EMAIL", reportsOwner)
	f, mail := newReportsFixture(t), &fakeMailjet{failures: 1}
	f.report(t, f.cat, f.ben)
	deliverAll(t, f.database, mail)
	f.report(t, f.ben, f.cat)
	f.hourPasses(t)
	deliverAll(t, f.database, mail)
	if n := count(t, f.database, `SELECT count(*) FROM email_outbox WHERE kind='new_reports'`); n != 1 || len(mail.sent) != 0 {
		t.Fatalf("%d rows and %d sent while one waits", n, len(mail.sent))
	}
	exec(t, f.database, `UPDATE email_outbox SET send_after=now() WHERE kind='new_reports'`)
	deliverAll(t, f.database, mail)
	if len(mail.sent) != 1 {
		t.Fatalf("%d sent after the retry", len(mail.sent))
	}
	f.hourPasses(t)
	deliverAll(t, f.database, mail)
	if len(mail.sent) != 2 || !strings.Contains(mail.sent[1].Text, "2 reports are open.") {
		t.Fatalf("the report made while the first email waited was not mentioned: %+v", mail.sent)
	}
}

func TestWithoutAnOwnerNoReportsEmailIsQueued(t *testing.T) {
	f, mail := newReportsFixture(t), &fakeMailjet{}
	t.Setenv("MISTY_OWNER_EMAIL", "")
	f.report(t, f.cat, f.ben)
	deliverAll(t, f.database, mail)
	if n := count(t, f.database, `SELECT count(*) FROM email_outbox WHERE kind='new_reports'`); n != 0 || len(mail.sent) != 0 {
		t.Fatalf("%d rows, %d sent", n, len(mail.sent))
	}
}
