package email

import (
	"strconv"
	"strings"

	"github.com/misty-org/misty-server/internal/platform/db"
)

const reportsCommand = "misty dev server reports --ssh your-server"

func newReportsEmail(detail db.EmailDetail) (subject, text, htmlBody string) {
	subject = "New reports on your Misty server"
	opening := "Someone reported a message or a person on your Misty server. "
	if detail.OpenReports == 1 {
		opening += "1 report is open."
	} else {
		opening += strconv.Itoa(detail.OpenReports) + " reports are open."
	}
	paragraphs := []string{opening}
	switch {
	case detail.PrivateReports == 1 && detail.OpenReports == 1:
		paragraphs = append(paragraphs, "It is from a direct or group chat, so only you can see it.")
	case detail.PrivateReports == 1:
		paragraphs = append(paragraphs, "1 of them is from a direct or group chat, so only you can see it.")
	case detail.PrivateReports > 1:
		paragraphs = append(paragraphs, strconv.Itoa(detail.PrivateReports)+" of them are from direct or group chats, so only you can see them.")
	}
	paragraphs = append(paragraphs, "To read and settle them, run this in a terminal, with your server's SSH host in place of your-server:")
	development := "For a development server, leave out --ssh your-server."
	closing := "This email leaves out names and messages to keep them private. Misty sends at most one of these an hour."
	text = strings.Join(append(append([]string{}, paragraphs...), reportsCommand, development, closing), "\n\n") + "\n"
	htmlBody = htmlStart
	for _, p := range paragraphs {
		htmlBody += paragraph(p)
	}
	return subject, text, htmlBody + monospace(reportsCommand) + paragraph(development) + paragraph(closing) + htmlEnd
}
