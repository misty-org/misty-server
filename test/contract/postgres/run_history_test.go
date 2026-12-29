package db

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	. "github.com/misty-org/misty-server/internal/platform/db"
)

func TestOldHistoryGoesAndOpenWorkStays(t *testing.T) {
	f := newRolesFixture(t, "history")
	asker, helper := f.twoBots(t)
	now := time.Now().UTC()
	// Of each kind: one that is over and old, one that is over and new, and one that is old but still open.
	for id, job := range map[string][2]string{"job_old": {"completed", "400 days"}, "job_new": {"completed", "300 days"}, "job_open": {"running", "400 days"}} {
		f.exec(t, `INSERT INTO owner_bot_jobs(id,owner_user_id,bot_id,session_id,device_id,state,title,created_at,updated_at,finished_at)
			VALUES($1,$2,$3,$1,$4,$5,'Old',now()-$6::interval,now()-$6::interval,CASE WHEN $5='completed' THEN now()-$6::interval END)`,
			id, f.crew.ID, asker, memoryDevice, job[0], job[1])
	}
	for id, exchange := range map[string][2]string{"ex_old": {"completed", "100 days"}, "ex_new": {"completed", "80 days"}, "ex_open": {"running", "100 days"}} {
		f.exchange(t, asker, helper, id, "")
		f.exec(t, `UPDATE owner_bot_exchanges SET state=$2,created_at=now()-$3::interval WHERE id=$1`, id, exchange[0], exchange[1])
	}
	f.run(t, f.crew, "run_kept", "")
	for id, question := range map[string][3]string{"q_old": {"timed_out", "40 days", ""}, "q_new": {"timed_out", "20 days", ""},
		"q_open": {"pending", "40 days", ""}, "q_run": {"allowed_run", "40 days", "run_kept"}} {
		f.exec(t, `INSERT INTO owner_bot_questions(id,owner_user_id,bot_id,kind,action,summary,state,run_id,expires_at,created_at)
			VALUES($1,$2,'','approval','x','May I?',$3,$5,now()+interval '1 day',now()-$4::interval)`, id, f.crew.ID, question[0], question[1], question[2])
	}
	f.automation(t, asker, "auto_1", nil)
	for id, run := range map[string][2]string{"arun_old": {"completed", "100 days"}, "arun_new": {"failed", "80 days"}, "arun_open": {"waiting", "100 days"}} {
		f.exec(t, `INSERT INTO owner_bot_automation_runs(id,owner_user_id,automation_id,bot_id,device_id,scheduled_for,state,started_at)
			VALUES($1,$2,'auto_1',$3,$4,now()-$6::interval,$5,now()-$6::interval)`, id, f.crew.ID, asker, memoryDevice, run[0], run[1])
	}
	for id, age := range map[string]string{"log_old": "370 days", "log_new": "360 days"} {
		f.exec(t, `INSERT INTO owner_bot_audit_log(id,owner_user_id,bot_id,event_kind,summary,created_at) VALUES($1,$2,$3,'x','Did it',now()-$4::interval)`, id, f.crew.ID, asker, age)
	}
	for _, age := range []int{500, 100} {
		f.exec(t, `INSERT INTO owner_bot_usage_daily(owner_user_id,bot_id,day_key,working_seconds) VALUES($1,$2,$3,60)`,
			f.crew.ID, asker, now.AddDate(0, 0, -age).Format(time.DateOnly))
	}
	for _, name := range BotHistory() {
		if gone, err := f.database.PurgeBotHistory(f.ctx, name, now, 500); err != nil || gone != 1 {
			t.Errorf("%s let go of %d, %v; want the old one", name, gone, err)
		}
	}
	for table, want := range map[string][]string{"owner_bot_jobs": {"job_new", "job_open"}, "owner_bot_exchanges": {"ex_new", "ex_open"},
		"owner_bot_questions": {"q_new", "q_open", "q_run"}, "owner_bot_automation_runs": {"arun_new", "arun_open"}, "owner_bot_audit_log": {"log_new"}} {
		left := []string{}
		rows, err := f.database.Conn.Query(`SELECT id FROM ` + table + ` ORDER BY id`)
		if err != nil {
			t.Fatal(err)
		}
		for rows.Next() {
			var id string
			if err := rows.Scan(&id); err != nil {
				t.Fatal(err)
			}
			left = append(left, id)
		}
		if err := errors.Join(rows.Err(), rows.Close()); err != nil || !slices.Equal(left, want) {
			t.Errorf("%s has %v, want %v", table, left, want)
		}
	}
	if _, err := f.database.PurgeBotHistory(f.ctx, "users", now, 500); !errors.Is(err, ErrOwnerSyncInvalid) {
		t.Fatalf("an unknown kind = %v", err)
	}

	// It works in small steps.
	for n := range 7 {
		f.exec(t, `INSERT INTO owner_bot_audit_log(id,owner_user_id,bot_id,event_kind,summary,created_at) VALUES($1,$2,$3,'x','Did it',now()-interval '2 years')`, fmt.Sprintf("log_%d", n), f.crew.ID, asker)
	}
	steps := []int{}
	for range 3 {
		gone, err := f.database.PurgeBotHistory(f.ctx, "bot-audit-log", now, 4)
		if err != nil {
			t.Fatal(err)
		}
		steps = append(steps, gone)
	}
	if !slices.Equal(steps, []int{4, 3, 0}) {
		t.Fatalf("steps of four = %v", steps)
	}
}

func TestTheTidyJobLetsOldRunsGo(t *testing.T) {
	f := newRolesFixture(t, "tidy")
	f.confirmDevice(t, f.crew, memoryDevice)
	for _, id := range []string{"old", "half", "new"} {
		f.run(t, f.crew, "run_"+id, "")
		f.run(t, f.crew, "run_"+id+"_child", "run_"+id)
	}
	f.exec(t, `UPDATE owner_runs SET state='done',finished_at=now()-interval '40 days',started_at=now()-interval '41 days' WHERE root_run_id='run_old' OR id='run_half'`)
	keep := RunRequestKey{Run: f.runNow(t, f.crew, "run_new"), Key: "K1", Route: "POST /x", Hash: "h"}
	drop := keep
	drop.Key = "K2"
	for _, key := range []RunRequestKey{keep, drop} {
		if _, err := f.database.ClaimRunRequest(f.ctx, key); err != nil {
			t.Fatal(err)
		}
		if err := f.database.KeepRunRequest(f.ctx, key, &RunRequestAnswer{Status: 201, Body: []byte(`{}`)}); err != nil {
			t.Fatal(err)
		}
	}
	f.exec(t, `UPDATE owner_run_requests SET created_at=now()-CASE key WHEN 'K1' THEN interval '6 days' ELSE interval '8 days' END`)
	f.exec(t, `UPDATE owner_run_passes SET expires_at=now()-interval '2 days' WHERE run_id='run_half'`)
	if _, err := f.database.TidyRuns(f.ctx, time.Now()); err != nil {
		t.Fatal(err)
	}
	if n := f.count(t, `SELECT count(*) FROM owner_runs WHERE root_run_id='run_old'`); n != 0 {
		t.Errorf("%d runs of an old family are left", n)
	}
	if n := f.count(t, `SELECT count(*) FROM owner_runs`); n != 4 {
		t.Errorf("%d runs are left, want the families that are new or still going", n)
	}
	if n := f.count(t, `SELECT count(*) FROM owner_run_requests WHERE key='K1'`); n != 1 {
		t.Error("a key went after six days")
	}
	if n := f.count(t, `SELECT count(*) FROM owner_run_requests WHERE key='K2'`); n != 0 {
		t.Error("a key is still there after eight days")
	}
	if n := f.count(t, `SELECT count(*) FROM owner_run_passes WHERE run_id='run_half'`); n != 0 {
		t.Error("a pass that ran out two days ago is still there")
	}
}

func TestLongListsHaveAnEnd(t *testing.T) {
	f := newRolesFixture(t, "lists")
	f.confirmDevice(t, f.crew, memoryDevice)
	f.bot(t, f.crew, "bot_lists")
	f.exec(t, `INSERT INTO owner_pages(id,owner_user_id,bot_id,title,body,origin,updated_at)
		SELECT 'page_'||lpad(n::text,4,'0'),$1,'bot_lists','Page','Words','agent',now()-make_interval(mins=>n) FROM generate_series(1,230) n`, f.crew.ID)
	first, more, err := f.database.ListPages(f.ctx, f.crew.ID, "", false, ListWindow{})
	if err != nil || len(first) != 200 || !more || first[0].ID != "page_0001" {
		t.Fatalf("the first pages = %d, more %v, %v", len(first), more, err)
	}
	rest, more, err := f.database.ListPages(f.ctx, f.crew.ID, "", false, ListWindow{Offset: 200})
	if err != nil || len(rest) != 30 || more || rest[29].ID != "page_0230" {
		t.Fatalf("the rest = %d, more %v, %v", len(rest), more, err)
	}
	if few, more, err := f.database.ListPages(f.ctx, f.crew.ID, "bot_lists", false, ListWindow{Limit: 5, Offset: 10}); err != nil || len(few) != 5 || !more || few[0].ID != "page_0011" {
		t.Fatalf("five from the eleventh = %+v, %v, %v", few, more, err)
	}
	// Long texts end a list sooner, and never leave it empty.
	f.exec(t, `UPDATE owner_pages SET body=$1`, strings.Repeat("x", 200<<10))
	if long, more, err := f.database.ListPages(f.ctx, f.crew.ID, "", false, ListWindow{}); err != nil || len(long) == 0 || len(long) > 45 || !more {
		t.Fatalf("long pages = %d, more %v, %v", len(long), more, err)
	}

	for n := range 12 {
		if _, _, err := f.database.WriteMemoryFile(f.ctx, f.crew.ID, WriteMemoryFileInput{SpaceID: f.space.ID, Path: fmt.Sprintf("how-tos/%02d.md", n), Content: "Do it"}); err != nil {
			t.Fatal(err)
		}
	}
	f.exec(t, `UPDATE memory_files SET updated_at=now()-make_interval(mins=>substr(path,9,2)::int)`)
	files, more, err := f.database.ListMemoryFilesPart(f.ctx, f.crew.ID, ListMemoryFilesFilter{Window: ListWindow{Limit: 5}})
	if err != nil || len(files) != 5 || !more || files[0].Path != "how-tos/00.md" || files[4].Path != "how-tos/04.md" {
		t.Fatalf("the newest five files = %+v, %v, %v", files, more, err)
	}
	if all, err := f.database.ListMemoryFiles(f.ctx, f.crew.ID, ListMemoryFilesFilter{}); err != nil || len(all) != 12 {
		t.Fatalf("all files = %d, %v", len(all), err)
	}

	f.exec(t, `INSERT INTO owner_bot_questions(id,owner_user_id,bot_id,kind,action,summary,state,expires_at,created_at)
		SELECT 'q_'||lpad(n::text,4,'0'),$1,'bot_lists','approval','x','May I?','pending',now()+interval '1 day',now()-make_interval(mins=>n) FROM generate_series(1,250) n`, f.crew.ID)
	if open, err := f.database.ListPendingBotQuestions(f.ctx, f.crew.ID, ""); err != nil || len(open) != 200 || !slices.ContainsFunc(open, func(q OwnerBotQuestion) bool { return q.ID == "q_0001" }) ||
		slices.ContainsFunc(open, func(q OwnerBotQuestion) bool { return q.ID == "q_0250" }) {
		t.Fatalf("open questions = %d, %v", len(open), err)
	}
	if waiting, err := f.database.Waiting(f.ctx, f.crew.ID); err != nil || len(waiting) != 200 || waiting[0].ID != "q_0001" {
		t.Fatalf("what waits = %d, %v", len(waiting), err)
	}
	f.exec(t, `INSERT INTO owner_bot_automations(id,owner_user_id,bot_id,device_id,name,cron_expr,prompt,created_at)
		SELECT 'auto_'||n,$1,'bot_lists',$2,'Report','0 9 * * *','Do it',now()-make_interval(mins=>n) FROM generate_series(1,1005) n`, f.crew.ID, memoryDevice)
	if automations, err := f.database.ListBotAutomations(f.ctx, f.crew.ID, "", false); err != nil || len(automations) != 1000 || automations[0].ID != "auto_1" {
		t.Fatalf("automations = %d, %v", len(automations), err)
	}
	f.exec(t, `INSERT INTO owner_runs(id,owner_user_id,device_id,kind,session_id,root_run_id,title,state,started_at,finished_at)
		SELECT 'r_'||n,$1,$2,'agent','','r_'||n,'',CASE WHEN n<=150 THEN 'done' ELSE 'running' END,now()-make_interval(mins=>n),CASE WHEN n<=150 THEN now() END
		FROM generate_series(1,290) n`, f.crew.ID, memoryDevice)
	if runs, err := f.database.OwnerRuns(f.ctx, f.crew.ID, false); err != nil || len(runs) != 100 || runs[0].ID != "r_1" {
		t.Fatalf("the newest runs = %d, %v", len(runs), err)
	}
	if active, err := f.database.OwnerRuns(f.ctx, f.crew.ID, true); err != nil || len(active) != 140 {
		t.Fatalf("the runs going on = %d, %v; want them all", len(active), err)
	}
}

func TestSeveralChangesTogetherOrNone(t *testing.T) {
	f := newRolesFixture(t, "together")
	f.confirmDevice(t, f.crew, memoryDevice)
	f.bot(t, f.crew, "bot_together")
	page := func(ctx context.Context, id string) error {
		_, err := f.database.CreatePage(ctx, f.crew.ID, CreateOwnerPageInput{ID: id, BotID: "bot_together", Title: "Report"})
		return err
	}
	broken := errors.New("halfway")
	if err := f.database.Together(f.ctx, func(ctx context.Context) error {
		return errors.Join(page(ctx, "page_1"), page(ctx, "page_2"), broken)
	}); !errors.Is(err, broken) {
		t.Fatalf("a failure halfway = %v", err)
	}
	if n := f.count(t, `SELECT count(*) FROM owner_pages`); n != 0 {
		t.Fatalf("%d pages are left of a change that failed", n)
	}
	if err := f.database.Together(f.ctx, func(ctx context.Context) error { return errors.Join(page(ctx, "page_1"), page(ctx, "page_2")) }); err != nil {
		t.Fatal(err)
	}
	if n := f.count(t, `SELECT count(*) FROM owner_pages`); n != 2 {
		t.Fatalf("%d pages, want both", n)
	}
	// A watch knows whether anything was kept, whatever the answer says.
	ctx, watch := WatchWrites(f.ctx)
	_ = f.database.Together(ctx, func(ctx context.Context) error { return errors.Join(page(ctx, "page_3"), broken) })
	if _, err := f.database.GetBotJob(ctx, f.crew.ID, "job_nowhere"); err == nil || watch.Kept() {
		t.Fatalf("a rolled back change and a look = kept %v", watch.Kept())
	}
	if err := page(ctx, "page_3"); err != nil || !watch.Kept() {
		t.Fatalf("a kept change = %v, kept %v", err, watch.Kept())
	}
}
