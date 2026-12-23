package spacechat

import (
	"net/http"
	"strconv"
	"strings"
	"testing"

	"github.com/misty-org/misty-server/test/testkit/apitest"
)

func TestAMemberReportsAMessageAndAnAdminSettlesIt(t *testing.T) {
	s := apitest.Start(t)
	ana, ben, cat := s.Person("ana"), s.Person("ben"), s.Person("cat")
	space := ana.Space("Harbor")
	ana.Invite(space, ben)
	ana.Invite(space, cat)
	bad := postSpaceMessage(ben, space, "buy my coins")

	sent := fileReport(cat, space, map[string]any{"message_id": bad.ID, "reason": "spam", "note": " third time today "})
	if !sent.Created || sent.Report.ReportedUserID != ben.ID || sent.Report.Note != "third time today" || sent.Report.SeenBy != "space_admins" {
		t.Fatalf("filed %+v", sent)
	}
	listed := ana.Do(http.MethodGet, "/v1/spaces/"+space+"/reports", nil).Want(http.StatusOK)
	if strings.Contains(listed.Body.String(), cat.ID) || strings.Contains(listed.Body.String(), cat.Username) {
		t.Fatal("the admin can see who made the report")
	}
	if listed.Header().Get("Cache-Control") != "no-store" {
		t.Fatal("reports may be cached")
	}
	got := theReport(t, spaceReports(ana, space), sent.Report.ID)
	if got.Status != "open" || got.Reason != "spam" || got.Reported.UserID != ben.ID || got.Message.Content[0].Text != "buy my coins" {
		t.Fatalf("admin sees %+v", got)
	}
	refused(t, cat.Do(http.MethodGet, "/v1/spaces/"+space+"/reports", nil))
	settle := "/v1/spaces/" + space + "/reports/" + sent.Report.ID
	refused(t, cat.Do(http.MethodPatch, settle, map[string]string{"status": "dismissed"}))
	ana.Do(http.MethodPatch, settle, map[string]string{"status": "open"}).Want(http.StatusBadRequest)
	ana.Do(http.MethodPatch, settle, map[string]string{"status": "actioned"}).Want(http.StatusOK)
	ana.Do(http.MethodPatch, settle, map[string]string{"status": "dismissed"}).Want(http.StatusConflict)
	if open := spaceReports(ana, space); len(open) != 0 {
		t.Fatalf("still open: %+v", open)
	}
	done := theReport(t, reportsAt(ana, "/v1/spaces/"+space+"/reports?status=settled"), sent.Report.ID)
	if done.Status != "actioned" || done.SettledBy != "space" || done.SettledByUserID != ana.ID {
		t.Fatalf("settled %+v", done)
	}
	ana.Do(http.MethodGet, "/v1/spaces/"+space+"/reports?status=nonsense", nil).Want(http.StatusBadRequest)
}

func TestSomeoneOutsideTheSpaceCannotReport(t *testing.T) {
	s := apitest.Start(t)
	ana, eve := s.Person("ana"), s.Person("eve")
	space := ana.Space("Harbor")
	said := postSpaceMessage(ana, space, "hello")
	file(eve, space, map[string]any{"message_id": said.ID, "reason": "spam"}).Want(http.StatusForbidden)
	file(eve, space, map[string]any{"user_id": ana.ID, "reason": "spam"}).Want(http.StatusForbidden)
	refused(t, eve.Do(http.MethodGet, "/v1/spaces/"+space+"/reports", nil))

	elsewhere := eve.Space("Elsewhere")
	file(eve, elsewhere, map[string]any{"message_id": said.ID, "reason": "spam"}).Want(http.StatusNotFound)
	file(eve, elsewhere, map[string]any{"user_id": ana.ID, "reason": "spam"}).Want(http.StatusNotFound)
}

func TestARemovedMemberCannotReportButCanStillBeReported(t *testing.T) {
	s := apitest.Start(t)
	ana, ben, cat := s.Person("ana"), s.Person("ben"), s.Person("cat")
	space := ana.Space("Harbor")
	ana.Invite(space, ben)
	ana.Invite(space, cat)
	bens, cats := postSpaceMessage(ben, space, "from ben"), postSpaceMessage(cat, space, "from cat")
	early := fileReport(ben, space, map[string]any{"message_id": cats.ID, "reason": "other"})
	removeMember(ana, space, ben)

	file(ben, space, map[string]any{"message_id": cats.ID, "reason": "spam"}).Want(http.StatusForbidden)
	file(ben, space, map[string]any{"user_id": cat.ID, "reason": "spam"}).Want(http.StatusForbidden)
	theReport(t, spaceReports(ana, space), early.Report.ID)

	late := fileReport(cat, space, map[string]any{"message_id": bens.ID, "reason": "harassment"})
	if got := theReport(t, spaceReports(ana, space), late.Report.ID); got.Reported.UserID != ben.ID {
		t.Fatalf("reported %+v", got)
	}
	file(cat, space, map[string]any{"user_id": ben.ID, "reason": "harassment"}).Want(http.StatusNotFound)
}

func TestAReportKeepsTheMessageAsItWasReported(t *testing.T) {
	s := apitest.Start(t)
	ana, ben, cat := s.Person("ana"), s.Person("ben"), s.Person("cat")
	space := ana.Space("Harbor")
	ana.Invite(space, ben)
	ana.Invite(space, cat)
	bad := postSpaceMessage(ben, space, "something awful")
	path := "/v1/spaces/" + space + "/messages/" + bad.ID
	sent := fileReport(cat, space, map[string]any{"message_id": bad.ID, "reason": "hate"})
	ben.Do(http.MethodPut, path, says("something nice")).Want(http.StatusOK)
	if got := theReport(t, spaceReports(ana, space), sent.Report.ID); got.Message.Content[0].Text != "something awful" {
		t.Fatalf("after the edit the report says %+v", got.Message)
	}
	ben.Do(http.MethodDelete, path, nil).Want(http.StatusNoContent)
	if got := theReport(t, spaceReports(ana, space), sent.Report.ID); got.Message.Content[0].Text != "something awful" || got.MessageID != bad.ID {
		t.Fatalf("after the deletion the report says %+v", got)
	}
	file(ana, space, map[string]any{"message_id": bad.ID, "reason": "hate"}).Want(http.StatusNotFound)
}

func TestReportingTheSameThingTwiceKeepsOneOpenReport(t *testing.T) {
	s := apitest.Start(t)
	ana, ben, cat := s.Person("ana"), s.Person("ben"), s.Person("cat")
	space := ana.Space("Harbor")
	ana.Invite(space, ben)
	ana.Invite(space, cat)
	bad := postSpaceMessage(ben, space, "again and again")
	for _, body := range []map[string]any{{"message_id": bad.ID, "reason": "spam", "note": "first"}, {"user_id": ben.ID, "reason": "spam", "note": "first"}} {
		first := fileReport(cat, space, body)
		body["reason"], body["note"] = "hate", "second"
		var again filed
		file(cat, space, body).Want(http.StatusOK).Decode(&again)
		if again.Created || again.Report.ID != first.Report.ID || again.Report.Reason != "spam" || again.Report.Note != "first" {
			t.Fatalf("the repeat gave %+v, want %+v", again, first)
		}
		ana.Do(http.MethodPatch, "/v1/spaces/"+space+"/reports/"+first.Report.ID, map[string]string{"status": "dismissed"}).Want(http.StatusOK)
		if next := fileReport(cat, space, body); next.Report.ID == first.Report.ID {
			t.Fatal("a settled report took a new one")
		}
	}
	if open := spaceReports(ana, space); len(open) != 2 {
		t.Fatalf("%d open reports, want 2", len(open))
	}
	anas := fileReport(ana, space, map[string]any{"message_id": bad.ID, "reason": "spam"})
	theReport(t, spaceReports(ana, space), anas.Report.ID)
}

func TestAReportFromADirectChatReachesOnlyTheOperator(t *testing.T) {
	s, operator := startWithOperator(t)
	ana, ben, cat := s.Person("ana"), s.Person("ben"), s.Person("cat")
	space := ana.Space("Harbor")
	ana.Invite(space, ben)
	ana.Invite(space, cat)
	direct := newChannel(ben, space, map[string]any{"audience": "direct", "user_id": cat.ID})
	group := newChannel(ben, space, map[string]any{"audience": "group", "participant_user_ids": []string{ana.ID, cat.ID}})
	inDirect, inGroup := postIn(ben, space, direct.ID, "meet me alone"), postIn(ben, space, group.ID, "meet us alone")

	refused(t, file(ana, space, map[string]any{"message_id": inDirect.ID, "reason": "harassment"}))
	refused(t, file(ana, space, map[string]any{"user_id": ben.ID, "conversation_id": direct.ID, "reason": "harassment"}))
	ids := []string{}
	for _, body := range []map[string]any{
		{"message_id": inDirect.ID, "reason": "harassment"},
		{"user_id": ben.ID, "conversation_id": direct.ID, "reason": "harassment"},
		{"message_id": inGroup.ID, "reason": "harassment"},
	} {
		sent := fileReport(cat, space, body)
		if sent.Report.SeenBy != "operator" {
			t.Fatalf("filed %+v", sent)
		}
		ids = append(ids, sent.Report.ID)
		refused(t, ana.Do(http.MethodPatch, "/v1/spaces/"+space+"/reports/"+sent.Report.ID, map[string]string{"status": "dismissed"}))
	}
	if seen := reportsAt(ana, "/v1/spaces/"+space+"/reports?status=all"); len(seen) != 0 {
		t.Fatalf("the admin sees private reports: %+v", seen)
	}
	listed := reportsAt(operator, "/operator/v1/reports?space_id="+space)
	if len(listed) != len(ids) {
		t.Fatalf("the operator sees %d reports, want %d", len(listed), len(ids))
	}
	got := theReport(t, listed, ids[0])
	if !got.Private || got.SpaceName != "Harbor" || got.Reporter == nil || got.Reporter.UserID != cat.ID || got.Message.Content[0].Text != "meet me alone" {
		t.Fatalf("the operator sees %+v", got)
	}
	public := fileReport(cat, space, map[string]any{"user_id": ben.ID, "reason": "harassment"})
	theReport(t, spaceReports(ana, space), public.Report.ID)
}

func TestTheOperatorListsAndSettlesReports(t *testing.T) {
	s, operator := startWithOperator(t)
	ana, ben := s.Person("ana"), s.Person("ben")
	space := ana.Space("Harbor")
	ana.Invite(space, ben)
	ids := []string{}
	for _, text := range []string{"one", "two", "three"} {
		said := postSpaceMessage(ana, space, text)
		ids = append(ids, fileReport(ben, space, map[string]any{"message_id": said.ID, "reason": "other"}).Report.ID)
	}
	list := "/operator/v1/reports?space_id=" + space
	ana.Do(http.MethodGet, list, nil).Want(http.StatusUnauthorized)
	ana.Do(http.MethodPatch, "/operator/v1/reports/"+ids[0], map[string]string{"status": "dismissed"}).Want(http.StatusUnauthorized)
	operator.Do(http.MethodGet, "/operator/v1/reports?status=nonsense", nil).Want(http.StatusBadRequest)

	page := reportsAt(operator, list+"&limit=2")
	if len(page) != 2 || page[0].ID != ids[2] || page[1].ID != ids[1] {
		t.Fatalf("first page %+v", page)
	}
	rest := reportsAt(operator, list+"&limit=2&before="+strconv.FormatInt(page[1].Seq, 10))
	if len(rest) != 1 || rest[0].ID != ids[0] {
		t.Fatalf("second page %+v", rest)
	}
	operator.Do(http.MethodPatch, "/operator/v1/reports/report_missing", map[string]string{"status": "dismissed"}).Want(http.StatusNotFound)
	operator.Do(http.MethodPatch, "/operator/v1/reports/"+ids[0], map[string]string{"status": "actioned"}).Want(http.StatusOK)
	operator.Do(http.MethodPatch, "/operator/v1/reports/"+ids[0], map[string]string{"status": "actioned"}).Want(http.StatusConflict)
	settled := reportsAt(operator, list+"&status=settled")
	if len(settled) != 1 || settled[0].SettledBy != "operator" || settled[0].SettledByUserID != "" {
		t.Fatalf("settled %+v", settled)
	}
}

func TestAnAdminDoesNotSeeReportsAboutThemselvesOrChannelsTheyCannotRead(t *testing.T) {
	s := apitest.Start(t)
	ana, ben, cat := s.Person("ana"), s.Person("ben"), s.Person("cat")
	space := ana.Space("Harbor")
	ana.Invite(space, ben)
	ana.Invite(space, cat)
	everyone := everyoneRole(t, ana, space)
	crew := role(ana, space, "Crew")
	grant(ana, space, cat, crew)
	grant(ana, space, ben, role(ana, space, "Moderators", "members.remove"))
	hidden := newChannel(ana, space, map[string]any{"title": "crew-only", "overwrites": []map[string]any{
		{"role_id": everyone, "deny": []string{"messages.read"}},
		{"role_id": crew, "allow": []string{"messages.read"}},
	}})
	secret, bens := postIn(ana, space, hidden.ID, "crew business"), postSpaceMessage(ben, space, "mod business")
	refused(t, file(ben, space, map[string]any{"message_id": secret.ID, "reason": "other"}))
	inHidden := fileReport(cat, space, map[string]any{"message_id": secret.ID, "reason": "other"})
	aboutBen := fileReport(cat, space, map[string]any{"message_id": bens.ID, "reason": "other"})
	open := fileReport(ben, space, map[string]any{"user_id": cat.ID, "reason": "other"})

	seen := spaceReports(ben, space)
	if len(seen) != 1 || seen[0].ID != open.Report.ID {
		t.Fatalf("the moderator sees %+v", seen)
	}
	for _, id := range []string{inHidden.Report.ID, aboutBen.Report.ID} {
		ben.Do(http.MethodPatch, "/v1/spaces/"+space+"/reports/"+id, map[string]string{"status": "dismissed"}).Want(http.StatusNotFound)
	}
	if seen := spaceReports(ana, space); len(seen) != 2 {
		t.Fatalf("the owner sees %+v", seen)
	}
}

func TestAReportNeedsOneSubjectAndAKnownReason(t *testing.T) {
	s := apitest.Start(t)
	ana, ben := s.Person("ana"), s.Person("ben")
	space := ana.Space("Harbor")
	ana.Invite(space, ben)
	mine, theirs := postSpaceMessage(ana, space, "mine"), postSpaceMessage(ben, space, "theirs")
	for _, body := range []map[string]any{
		{"reason": "spam"},
		{"message_id": theirs.ID, "user_id": ben.ID, "reason": "spam"},
		{"message_id": theirs.ID},
		{"message_id": theirs.ID, "reason": "boring"},
		{"message_id": theirs.ID, "reason": "spam", "note": strings.Repeat("é", 1001)},
		{"message_id": theirs.ID, "reason": "spam", "note": "a\x00b"},
		{"message_id": mine.ID, "reason": "spam"},
		{"user_id": ana.ID, "reason": "spam"},
	} {
		file(ana, space, body).Want(http.StatusBadRequest)
	}
	file(ana, space, map[string]any{"message_id": "space_message_missing", "reason": "spam"}).Want(http.StatusNotFound)
	fileReport(ana, space, map[string]any{"message_id": theirs.ID, "reason": "spam", "note": strings.Repeat("é", 1000)})
}

func TestReportsAreRateLimited(t *testing.T) {
	s := apitest.Start(t)
	ana, ben := s.Person("ana"), s.Person("ben")
	space := ana.Space("Harbor")
	ana.Invite(space, ben)
	for range 10 {
		if code := file(ana, space, map[string]any{"user_id": ben.ID, "reason": "spam"}).Code; code >= 300 {
			t.Fatalf("report gave %d", code)
		}
	}
	file(ana, space, map[string]any{"user_id": ben.ID, "reason": "spam"}).Want(http.StatusTooManyRequests)
}
