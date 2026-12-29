package db

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/lib/pq"
	. "github.com/misty-org/misty-server/internal/platform/db"
)

// grownTables are the ones that get longer with every run. What runs all day never reads one of them from end to end.
var grownTables = []string{"owner_runs", "owner_run_passes", "owner_run_changes", "owner_run_sources", "owner_run_documents", "owner_run_requests",
	"owner_bot_jobs", "owner_bot_questions", "owner_bot_exchanges", "owner_bot_automation_runs", "owner_bot_audit_log", "owner_queued_messages"}

// grow gives each person 250 families of three runs, with what such runs leave behind.
func (f rolesFixture) grow(t *testing.T, owners []string) {
	t.Helper()
	for _, owner := range owners {
		f.exec(t, `INSERT INTO owner_bots(id,server_id,owner_user_id,name,thread_id,default_device_id)
			SELECT 'bot_'||side||$1,'srv_test',$1,'Bot','thr_'||side||$1,$2 FROM unnest(ARRAY['a_','b_']) side`, owner, memoryDevice)
		f.exec(t, `INSERT INTO owner_bot_automations(id,owner_user_id,bot_id,device_id,name,cron_expr,prompt) VALUES('auto_'||$1,$1,'bot_a_'||$1,$2,'Report','0 9 * * *','Do it')`, owner, memoryDevice)
	}
	const families = `FROM unnest($1::text[]) owner, generate_series(1,250) n`
	list := pq.Array(owners)
	f.exec(t, `INSERT INTO owner_runs(id,owner_user_id,device_id,kind,session_id,parent_run_id,root_run_id,first_run_id,depth,state,started_at,finished_at)
		SELECT id,owner,$2,'agent','',CASE WHEN part>0 THEN root ELSE '' END,root,id,least(part,1),CASE WHEN n<=240 THEN 'done' ELSE 'running' END,
			now()-make_interval(hours=>250-n),CASE WHEN n<=240 THEN now()-make_interval(hours=>250-n) END
		`+families+`, generate_series(0,2) part, LATERAL (SELECT 'r_'||n||'_'||owner root) r, LATERAL (SELECT root||'_'||part id) i`, list, memoryDevice)
	f.exec(t, `UPDATE owner_runs SET root_run_id=root_run_id||'_0',parent_run_id=CASE WHEN parent_run_id<>'' THEN parent_run_id||'_0' ELSE '' END WHERE id LIKE 'r\_%'`)
	f.exec(t, `INSERT INTO owner_run_passes(token_hash,owner_user_id,run_id,expires_at) SELECT 'hash_'||id,owner_user_id,id,started_at+interval '1 hour' FROM owner_runs`)
	f.exec(t, `INSERT INTO owner_run_documents(run_id,space_id,page,version) SELECT id,'',page,'1.0' FROM owner_runs, unnest(ARRAY['tasks','social']) page`)
	f.exec(t, `INSERT INTO owner_run_sources(root_run_id,space_id,page,place) SELECT DISTINCT root_run_id,'','tasks',place FROM owner_runs, unnest(ARRAY['a','b','c']) place`)
	f.exec(t, `INSERT INTO owner_run_requests(root_run_id,key,owner_user_id,route,body_hash,state,busy_until,created_at)
		SELECT root_run_id,id,owner_user_id,'POST /x','h','unknown',started_at,started_at FROM owner_runs`)
	f.exec(t, `INSERT INTO owner_run_changes(owner_user_id,space_id,page,created_at)
		SELECT owner_user_id,'','tasks',started_at FROM owner_runs, generate_series(1,3) k`)
	f.exec(t, `INSERT INTO owner_bot_jobs(id,owner_user_id,bot_id,session_id,device_id,state,title,created_at,updated_at,finished_at,seen_at)
		SELECT 'j_'||n||owner,owner,'bot_a_'||owner,'s_'||n,$2,'completed','Old',made,made,made,made `+families+`, LATERAL (SELECT now()-make_interval(hours=>250-n) made) a`, list, memoryDevice)
	f.exec(t, `INSERT INTO owner_bot_questions(id,owner_user_id,bot_id,kind,action,summary,state,run_id,expires_at,created_at)
		SELECT 'q_'||id,owner_user_id,'bot_a_'||owner_user_id,'approval','x','May I?',CASE WHEN state='running' THEN 'pending' ELSE 'timed_out' END,id,
			started_at+interval '24 hours',started_at FROM owner_runs`)
	f.exec(t, `INSERT INTO owner_bot_exchanges(id,owner_user_id,kind,from_bot_id,to_bot_id,from_job_id,to_job_id,prompt,state,expires_at,created_at)
		SELECT 'x_'||n||owner,owner,'ask','bot_a_'||owner,'bot_b_'||owner,'j_'||n||owner,'t_'||n||owner,'Do it',CASE WHEN n>247 THEN 'queued' ELSE 'completed' END,
			made+interval '1 day',made `+families+`, LATERAL (SELECT now()-make_interval(hours=>250-n) made) a`, list)
	f.exec(t, `INSERT INTO owner_bot_automation_runs(id,owner_user_id,automation_id,bot_id,device_id,scheduled_for,state,started_at)
		SELECT 'ar_'||n||owner,owner,'auto_'||owner,'bot_a_'||owner,$2,made,'completed',made `+families+`, LATERAL (SELECT now()-make_interval(hours=>250-n) made) a`, list, memoryDevice)
	f.exec(t, `INSERT INTO owner_bot_audit_log(id,owner_user_id,bot_id,event_kind,summary,created_at)
		SELECT 'l_'||n||'_'||k||owner,owner,'bot_a_'||owner,'x','Did it',now()-make_interval(hours=>250-n) `+families+`, generate_series(1,4) k`, list)
	f.exec(t, `INSERT INTO owner_queued_messages(id,owner_user_id,session_id,target_device_id,from_device_id,from_jkt,op,args,proof,bot_id,position,state)
		SELECT 'm_'||n||owner,owner,'s_'||n,$2,$2,'k','bot.message','{}','p','bot_a_'||owner,n,'waiting' `+families, list, memoryDevice)
	for _, table := range grownTables {
		f.exec(t, `ANALYZE `+table)
	}
}

// rowsRead counts the rows of each long table that were read so far, from end to end and through an index.
func (f rolesFixture) rowsRead(t *testing.T) map[string][2]int {
	t.Helper()
	f.exec(t, `SELECT pg_stat_force_next_flush()`)
	rows, err := f.database.Conn.Query(`SELECT relname,seq_tup_read,COALESCE(idx_tup_fetch,0) FROM pg_stat_user_tables WHERE relname=ANY($1)`, pq.Array(grownTables))
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	read := map[string][2]int{}
	for rows.Next() {
		var table string
		var count [2]int
		if err := rows.Scan(&table, &count[0], &count[1]); err != nil {
			t.Fatal(err)
		}
		read[table] = count
	}
	if err := rows.Err(); err != nil || len(read) != len(grownTables) {
		t.Fatalf("the tables = %v, %v", read, err)
	}
	return read
}

func TestManyRunsStayFast(t *testing.T) {
	f := newRolesFixture(t, "scale")
	f.confirmDevice(t, f.crew, memoryDevice)
	owners := []string{f.crew.ID}
	for _, name := range []string{"scale_two", "scale_three", "scale_four"} {
		owner, err := f.database.CreateUserWithUsername(name, name+"@example.com", "password123")
		if err != nil {
			t.Fatal(err)
		}
		owners = append(owners, owner.ID)
	}
	f.grow(t, owners)
	if n := f.count(t, `SELECT count(*) FROM owner_runs`); n != 3000 {
		t.Fatalf("%d runs, want 3000", n)
	}

	tidy := func() error {
		now := time.Now()
		_, runs := f.database.TidyRuns(f.ctx, now)
		_, questions := f.database.TimeoutExpiredBotQuestions(f.ctx, now)
		_, exchanges := f.database.ExpireBotExchanges(f.ctx, now)
		_, automations := f.database.CloseOldAutomationRuns(f.ctx, now)
		return errors.Join(runs, questions, exchanges, automations)
	}
	// It ran a minute ago in real life, so what is measured below is an ordinary minute.
	if err := tidy(); err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithTimeout(f.ctx, time.Minute)
	defer cancel()
	crew, now := f.crew.ID, time.Now()
	automation, helper := "auto_"+crew, "bot_b_"+crew
	started, err := f.database.StartRun(ctx, crew, StartRunInput{ID: "run_busy", Kind: "agent", DeviceID: memoryDevice})
	if err != nil {
		t.Fatal(err)
	}
	f.readRules(t, started.Run, f.space.ID, "tasks")
	look := RunRequest{Tool: "teams.task_list", SpaceID: f.space.ID}
	var question *OwnerBotQuestion
	steps := []struct {
		name string
		do   func() error
	}{
		{"starting a run", func() error {
			_, err := f.database.StartRun(ctx, crew, StartRunInput{ID: "run_busy_child", Kind: "agent", DeviceID: memoryDevice, ParentRunID: "run_busy"})
			return err
		}},
		{"going on with a run", func() error {
			_, err := f.database.StartRun(ctx, crew, StartRunInput{ID: "run_busy_next", Kind: "agent", DeviceID: memoryDevice, ContinuesRunID: "run_busy"})
			return err
		}},
		{"a Bot's job from another Bot", func() error {
			if _, err := f.database.CreateBotJob(ctx, crew, CreateBotJobInput{ID: "t_250" + crew, BotID: helper, SessionID: "s", DeviceID: memoryDevice, State: "running", Title: "Job"}); err != nil {
				return err
			}
			_, err := f.database.StartRun(ctx, crew, StartRunInput{ID: "t_250" + crew, Kind: "bot", BotID: helper, DeviceID: memoryDevice})
			// The asker's run was never made here, and saying so needs the exchange.
			if errors.Is(err, ErrOwnerSyncNotFound) {
				return nil
			}
			return errors.Join(err, errors.New("a run without its asker started"))
		}},
		{"a pass", func() error { _, err := f.database.VerifyRunPass(ctx, started.Pass.Token); return err }},
		{"a new pass", func() error { _, err := f.database.RenewRunPass(ctx, crew, "run_busy", memoryDevice); return err }},
		{"asking what is allowed", func() error { _, err := f.database.CheckRun(ctx, started.Run, look); return err }},
		{"reading", func() error { _, err := f.database.AllowRun(ctx, started.Run, look); return err }},
		{"a change", func() error {
			_, err := f.database.AllowRun(ctx, started.Run, RunRequest{Tool: "teams.task_create", SpaceID: f.space.ID})
			return err
		}},
		{"a key", func() error {
			key := RunRequestKey{Run: started.Run, Key: "K", Route: "POST /x", Hash: "h"}
			if _, err := f.database.ClaimRunRequest(ctx, key); err != nil {
				return err
			}
			return f.database.KeepRunRequest(ctx, key, &RunRequestAnswer{Status: 201, Body: []byte(`{}`)})
		}},
		{"one run", func() error { _, err := f.database.OwnerRun(ctx, crew, "run_busy"); return err }},
		{"the runs going on", func() error { _, err := f.database.OwnerRuns(ctx, crew, true); return err }},
		{"the newest runs", func() error { _, err := f.database.OwnerRuns(ctx, crew, false); return err }},
		{"asking the owner", func() (err error) {
			question, err = f.database.CreateBotQuestion(ctx, crew, CreateBotQuestionInput{RunID: "run_busy", Action: "teams.task_create", Summary: "May I?", SpaceID: f.space.ID})
			return err
		}},
		{"the open questions", func() error { _, err := f.database.ListPendingBotQuestions(ctx, crew, ""); return err }},
		{"what waits", func() error { _, err := f.database.Waiting(ctx, crew); return err }},
		{"taking a question back", func() error {
			_, err := f.database.WithdrawBotQuestion(f.inside(started.Run), crew, question.ID)
			return err
		}},
		{"a Bot's exchanges", func() error { _, err := f.database.ListBotExchanges(ctx, crew, helper, 20); return err }},
		{"an automation's runs", func() error { _, err := f.database.ListAutomationRuns(ctx, crew, automation, 20); return err }},
		{"running an automation now", func() error { _, err := f.database.RunBotAutomationNow(ctx, crew, automation); return err }},
		{"an automation that is due", func() error {
			_, err := f.database.ClaimRequestedAutomationRun(ctx, crew, automation, memoryDevice)
			return err
		}},
		{"stopping a branch", func() error { return f.database.StopRunBranch(ctx, crew, "run_busy_child") }},
		{"stopping a family", func() error { return f.database.StopRun(ctx, crew, "run_busy") }},
		{"the work of each minute", tidy},
	}
	for _, name := range BotHistory() {
		steps = append(steps, struct {
			name string
			do   func() error
		}{"letting go of " + name, func() error { _, err := f.database.PurgeBotHistory(ctx, name, now, 500); return err }})
	}
	// One connection besides the test database's lock, so that its counters are all there is to look at. It reads a table
	// from end to end only where no index helps, whatever the planner makes of a table this small.
	f.database.Conn.SetMaxOpenConns(2)
	f.exec(t, `SET enable_seqscan=off`)
	before := f.rowsRead(t)
	for _, step := range steps {
		if err := step.do(); err != nil {
			t.Fatalf("%s = %v", step.name, err)
		}
		after := f.rowsRead(t)
		for _, table := range slices.Sorted(slices.Values(grownTables)) {
			if whole := after[table][0] - before[table][0]; whole > 0 {
				t.Errorf("%s reads %d rows of %s without an index", step.name, whole, table)
			}
			// One person has 750 runs here and all of them 3000, and no step has to look at that many.
			if read := after[table][1] - before[table][1]; read > 300 {
				t.Errorf("%s reads %d rows of %s", step.name, read, table)
			}
		}
		before = after
	}
}
