package email

import (
	"strings"
	"testing"

	"github.com/misty-org/misty-server/internal/platform/db"
)

func TestNewReportsEmailSaysHowManyAndWhereToReadThem(t *testing.T) {
	for _, test := range []struct {
		open, private int
		want          []string
		without       string
	}{
		{1, 0, []string{"1 report is open."}, "direct or group"},
		{1, 1, []string{"1 report is open.", "It is from a direct or group chat, so only you can see it."}, "of them"},
		{3, 1, []string{"3 reports are open.", "1 of them is from a direct or group chat"}, "2 of them"},
		{5, 2, []string{"5 reports are open.", "2 of them are from direct or group chats"}, "1 of them"},
	} {
		message, ok := messageFor(db.OutgoingEmail{ID: "row", Kind: db.EmailNewReports, Recipient: "owner@example.com",
			Detail: db.EmailDetail{OpenReports: test.open, PrivateReports: test.private}})
		if !ok || message.To != "owner@example.com" || message.Subject != "New reports on your Misty server" {
			t.Fatalf("message = %+v %v", message, ok)
		}
		for _, want := range append(test.want, "misty dev server reports --ssh your-server") {
			if !strings.Contains(message.Text, want) || !strings.Contains(message.HTML, want) {
				t.Errorf("%d open, %d private: no %q in %q", test.open, test.private, want, message.Text)
			}
		}
		if strings.Contains(message.Text, test.without) {
			t.Errorf("%d open, %d private: %q in %q", test.open, test.private, test.without, message.Text)
		}
	}
	if _, ok := messageFor(db.OutgoingEmail{Kind: db.EmailNewReports}); ok {
		t.Fatal("an email about no reports was made")
	}
}
