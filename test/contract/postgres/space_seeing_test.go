package db

import (
	"context"
	"math/rand/v2"
	"slices"
	"testing"

	"github.com/lib/pq"
	. "github.com/misty-org/misty-server/internal/platform/db"
	"github.com/misty-org/misty-server/internal/spaces"
)

// Who sees a channel is answered twice: by the Space the server keeps in memory, and by permit_sees in the database. Here
// rows change at random without telling the server, and after each change both must say the same, in a list and a search too.
func TestMemoryAndDatabaseAgreeOnWhoSeesWhat(t *testing.T) {
	f := newChannelsFixture(t, "seeing")
	d, ctx, space := f.database, f.ctx, f.space.ID
	random := rand.New(rand.NewPCG(3, 9))
	category, err := d.CreateSpaceChannelCategory(ctx, f.owner.ID, space, "Team")
	if err != nil {
		t.Fatal(err)
	}
	open, moved := f.channel(t, "Open").ID, f.channel(t, "Moved").ID
	group, _, err := d.CreateSpaceChannel(ctx, f.owner.ID, space, NewSpaceChannel{Title: "Group", Audience: ChannelAudienceGroup, ParticipantUserIDs: []string{f.crew.ID, f.rest.ID}})
	if err != nil {
		t.Fatal(err)
	}
	places := []string{open, moved, group.ID}
	for _, place := range places {
		f.say(t, f.owner, place, "zeppelin")
	}
	roles := []string{f.everyone(t).ID, f.role(t, "One").ID, f.role(t, "Two", spaces.PermissionMessagesRead).ID}
	people := []string{f.owner.ID, f.crew.ID, f.rest.ID}
	pick := func(from []string) string { return from[random.IntN(len(from))] }
	rule := func(column, place string) {
		exec(t, d, `DELETE FROM permit_rules WHERE `+column+`=$1 AND random()<0.5`, place)
		allow, deny := []string{spaces.PermissionMessagesRead}, []string{}
		if random.IntN(2) == 0 {
			allow, deny = deny, allow
		}
		holder, who := "role_id", pick(roles)
		if random.IntN(3) == 0 {
			holder, who = "user_id", pick(people)
		}
		exec(t, d, `INSERT INTO permit_rules(`+column+`,`+holder+`,allow,deny) VALUES($1,$2,$3,$4) ON CONFLICT DO NOTHING`, place, who, pq.Array(allow), pq.Array(deny))
	}
	steps := []func(){
		func() { rule("conversation_id", pick(places[:2])) },
		func() { rule("category_id", category.ID) },
		func() {
			exec(t, d, `UPDATE space_conversations SET category_id=CASE WHEN category_id=$1 THEN NULL ELSE $1 END WHERE id=$2`, category.ID, moved)
		},
		func() {
			exec(t, d, `UPDATE permit_rules SET allow=CASE WHEN 'messages.read'=ANY(allow) THEN '{}'::text[] ELSE '{messages.read}' END WHERE space_id IS NOT NULL AND role_id=$1`, pick(roles))
		},
		func() {
			exec(t, d, `UPDATE permit_rules SET allow=CASE WHEN 'administrator'=ANY(allow) THEN '{}'::text[] ELSE '{administrator}' END WHERE space_id IS NOT NULL AND role_id=$1`, roles[1])
		},
		func() {
			exec(t, d, `INSERT INTO space_member_roles(space_id,user_id,role_id) VALUES($1,$2,$3) ON CONFLICT DO NOTHING`, space, pick(people), pick(roles[1:]))
		},
		func() {
			exec(t, d, `DELETE FROM space_member_roles WHERE space_id=$1 AND user_id=$2`, space, pick(people))
		},
		func() {
			exec(t, d, `DELETE FROM space_conversation_members WHERE conversation_id=$1 AND user_id=$2`, group.ID, pick(people))
		},
		func() {
			exec(t, d, `INSERT INTO space_conversation_members(conversation_id,user_id) VALUES($1,$2) ON CONFLICT DO NOTHING`, group.ID, pick(people))
		},
		func() {
			exec(t, d, `UPDATE space_members SET timed_out_until=CASE WHEN timed_out_until IS NULL THEN now()+interval '1 day' END WHERE space_id=$1 AND user_id=$2`, space, pick(people))
		},
	}
	hidden := 0
	for round := range 150 {
		steps[random.IntN(len(steps))]()
		for _, person := range people {
			listed, err := d.SpaceConversations(ctx, person, space)
			if err != nil {
				t.Fatal(err)
			}
			hits, err := d.SearchSpaces(ctx, person, "zeppelin", "", 20)
			if err != nil {
				t.Fatal(err)
			}
			for _, place := range places {
				in := func(c SpaceConversation) bool { return c.ID == place }
				var sees bool
				var message string
				if err := d.Conn.QueryRow(`SELECT permit_sees($1,'channel',$2),(SELECT min(id) FROM space_messages WHERE conversation_id=$2)`, person, place).Scan(&sees, &message); err != nil {
					t.Fatal(err)
				}
				_, err := d.SpacePinnedMessages(ctx, person, space, place)
				found := slices.ContainsFunc(hits, func(hit SpaceSearchHit) bool { return hit.ID == message })
				if opens, lists := err == nil, slices.ContainsFunc(listed, in); opens != sees || lists != sees || found != sees {
					t.Fatalf("round %d: the database says %v, but it opened=%v listed=%v found=%v", round, sees, opens, lists, found)
				}
				if !sees {
					hidden++
				}
			}
		}
	}
	if hidden < 100 || hidden > 1250 {
		t.Fatalf("%d of 1350 answers were no, so this says little", hidden)
	}
}

// Someone taken out of a private thread stops hearing of it, also of what was said while they were in it.
func TestLeavingAPrivateThreadEndsItEverywhere(t *testing.T) {
	f := newChannelsFixture(t, "thread-left")
	d, ctx, space := f.database, f.ctx, f.space.ID
	channel := f.channel(t, "Talk").ID
	exec(t, d, `INSERT INTO space_conversation_members(conversation_id,user_id) VALUES($1,$2) ON CONFLICT DO NOTHING`, channel, f.crew.ID)
	thread, err := d.StartNamedThread(ctx, f.owner.ID, space, channel, "", "Secret", true, []string{f.crew.ID}, []MessageSpan{{Type: "text", Text: "quokka"}}, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	reply := f.reply(t, f.owner, channel, thread.Root.ID, "quokka again")
	hears := func() (heard, found bool) {
		t.Helper()
		events, _, err := d.SpaceEventsAfter(ctx, f.crew.ID, 1, 1000)
		if err != nil {
			t.Fatal(err)
		}
		hits, err := d.SearchSpaces(ctx, f.crew.ID, "quokka", space, 20)
		if err != nil {
			t.Fatal(err)
		}
		return slices.ContainsFunc(events, func(e SpaceEvent) bool {
			return e.EventType == "message.created" && e.EntityID == reply.ID
		}), len(hits) > 0
	}
	if heard, found := hears(); !heard || !found {
		t.Fatalf("in the thread: heard=%v found=%v", heard, found)
	}
	exec(t, d, `DELETE FROM space_thread_members WHERE root_message_id=$1 AND user_id=$2`, thread.Root.ID, f.crew.ID)
	if heard, found := hears(); heard || found {
		t.Fatalf("taken out of the thread: heard=%v found=%v", heard, found)
	}
}

// The Space's own chat asks for the same right as a channel, and one person who may not hear an event doesn't keep it
// from the others.
func TestTheSpacesOwnChatIsClosedLikeAChannel(t *testing.T) {
	f := newChannelsFixture(t, "general-closed")
	d, ctx, space := f.database, f.ctx, f.space.ID
	if _, _, err := d.TestingCreateSpaceMessage(ctx, f.owner.ID, space, []MessageSpan{{Type: "text", Text: "quokka"}}, nil); err != nil {
		t.Fatal(err)
	}
	var event int64
	if err := d.Conn.QueryRow(`SELECT max(id) FROM space_events WHERE space_id=$1 AND event_type='message.created'`, space).Scan(&event); err != nil {
		t.Fatal(err)
	}
	check := func(name string, want ...string) {
		t.Helper()
		live, err := d.LiveEvents(ctx, []int64{event}, func(string) bool { return true })
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		for _, person := range []string{f.owner.ID, f.crew.ID, f.rest.ID} {
			hits, err := d.SearchSpaces(ctx, person, "quokka", "", 20)
			if err != nil {
				t.Fatalf("%s: %v", name, err)
			}
			heard, found, sees := slices.Contains(live[0].UserIDs, person), len(hits) > 0, false
			if err := d.Conn.QueryRow(`SELECT permit_sees($1,'space',$2)`, person, space).Scan(&sees); err != nil {
				t.Fatal(err)
			}
			if yes := slices.Contains(want, person); heard != yes || found != yes || sees != yes {
				t.Errorf("%s: heard=%v found=%v database=%v, want %v", name, heard, found, sees, yes)
			}
		}
	}
	check("open", f.owner.ID, f.crew.ID, f.rest.ID)
	exec(t, d, `UPDATE permit_rules SET allow='{}' WHERE space_id=$1 AND page IS NULL`, space)
	check("closed to everyone", f.owner.ID)
	exec(t, d, `UPDATE permit_rules SET allow='{messages.read}' WHERE space_id=$1 AND page IS NULL`, space)
	exec(t, d, `INSERT INTO account_second_factors(user_id,totp_sealed,confirmed_at) VALUES($1,'x',now())`, f.owner.ID)
	exec(t, d, `UPDATE spaces SET require_second_factor=true WHERE id=$1`, space)
	check("asks for a second factor", f.owner.ID)
}

// A workspace for some members says so to agents and memory too.
func TestAWorkspaceForSomeMembersIsNotOpen(t *testing.T) {
	f := newChannelsFixture(t, "workspace-closed")
	for id, scope := range map[string]string{"w-open": "space", "w-closed": "restricted"} {
		exec(t, f.database, `INSERT INTO space_shared_workspaces(id,space_id,name,repo_url,base_branch,branch,engine_id,created_by,access_scope)
			VALUES($1,$2,$1,'https://example.test/r','main','misty/shared/'||$1,'e',$3,$4)`, id, f.space.ID, f.crew.ID, scope)
		var open, listed bool
		if err := f.database.Conn.QueryRowContext(context.Background(), `SELECT permit_open('workspace',$1),
			EXISTS(SELECT 1 FROM permit_open_places(ARRAY[$2]) p WHERE p.place_id=$1)`, id, f.space.ID).Scan(&open, &listed); err != nil {
			t.Fatal(err)
		}
		if want := scope == "space"; open != want || listed != want {
			t.Errorf("%s: open=%v listed=%v, want %v", id, open, listed, want)
		}
	}
}
