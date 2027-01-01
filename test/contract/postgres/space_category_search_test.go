package db

import (
	"testing"

	. "github.com/misty-org/misty-server/internal/platform/db"
	"github.com/misty-org/misty-server/internal/spaces"
)

// Go decides who opens a channel. SQL decides who finds it in a search, whether an agent asks before repeating it, and
// what the Space's memory may read. A category's rules must count the same in all of them.
func TestACategoryClosesItsChannelsEverywhere(t *testing.T) {
	f := newChannelsFixture(t, "category-search")
	channel := f.channel(t, "Payroll")
	category, err := f.database.CreateSpaceChannelCategory(f.ctx, f.owner.ID, f.space.ID, "Private")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.database.PlaceSpaceChannel(f.ctx, f.owner.ID, f.space.ID, channel.ID, category.ID, ""); err != nil {
		t.Fatal(err)
	}
	f.say(t, f.owner, channel.ID, "zeppelin salaries")
	everyone, insiders := f.everyone(t).ID, f.role(t, "Insiders").ID
	if _, err := f.database.SetSpaceMemberRoles(f.ctx, f.owner.ID, f.space.ID, f.crew.ID, []string{insiders}); err != nil {
		t.Fatal(err)
	}
	read := []string{spaces.PermissionMessagesRead}

	for _, c := range []struct {
		name              string
		category, channel []SpaceConversationOverwrite
		crew, rest        bool
	}{
		{name: "no rules", crew: true, rest: true},
		{name: "category closed to everyone", category: []SpaceConversationOverwrite{{RoleID: everyone, Deny: read}}},
		{name: "category open to one role", category: []SpaceConversationOverwrite{{RoleID: everyone, Deny: read}, {RoleID: insiders, Allow: read}}, crew: true},
		{name: "category keeps one person out", category: []SpaceConversationOverwrite{{UserID: f.rest.ID, Deny: read}}, crew: true},
		{name: "channel opens a closed category to one role", category: []SpaceConversationOverwrite{{RoleID: everyone, Deny: read}},
			channel: []SpaceConversationOverwrite{{RoleID: insiders, Allow: read}}, crew: true},
		{name: "channel closes an open category", category: []SpaceConversationOverwrite{{RoleID: insiders, Allow: read}},
			channel: []SpaceConversationOverwrite{{RoleID: everyone, Deny: read}}},
	} {
		if _, err := f.database.SetSpaceChannelCategoryOverwrites(f.ctx, f.owner.ID, f.space.ID, category.ID, c.category); err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		if _, err := f.database.SetSpaceConversationOverwrites(f.ctx, f.owner.ID, f.space.ID, channel.ID, c.channel); err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		for who, person := range map[string]struct {
			id   string
			want bool
		}{"owner": {f.owner.ID, true}, "insider": {f.crew.ID, c.crew}, "member": {f.rest.ID, c.rest}} {
			_, openErr := f.database.SpacePinnedMessages(f.ctx, person.id, f.space.ID, channel.ID)
			hits, err := f.database.SearchSpaces(f.ctx, person.id, "zeppelin", f.space.ID, 20)
			if err != nil {
				t.Fatalf("%s: %s searched: %v", c.name, who, err)
			}
			if opened, found := openErr == nil, len(hits) > 0; opened != person.want || found != person.want {
				t.Errorf("%s: %s opened=%v found=%v, want %v", c.name, who, opened, found, person.want)
			}
		}
		var open, remembered bool
		if err := f.database.Conn.QueryRow(`SELECT misty_open_place('channel',$1),
			EXISTS(SELECT 1 FROM misty_memory_places(ARRAY[$2]) p WHERE p.place_id=$1)`, channel.ID, f.space.ID).Scan(&open, &remembered); err != nil {
			t.Fatal(err)
		}
		if everybody := c.crew && c.rest; open != everybody || remembered != everybody {
			t.Errorf("%s: open to agents=%v, to memory=%v, want %v", c.name, open, remembered, everybody)
		}
	}
}
