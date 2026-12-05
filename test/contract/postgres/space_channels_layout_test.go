package db

import (
	"errors"
	"testing"

	. "github.com/misty-org/misty-server/internal/platform/db"
	"github.com/misty-org/misty-server/internal/spaces"
)

type channelsFixture struct {
	rolesFixture
	stranger *User
}

func newChannelsFixture(t *testing.T, prefix string) channelsFixture {
	t.Helper()
	f := newRolesFixture(t, prefix)
	stranger, err := f.database.CreateUser(prefix+"-stranger@example.com", "password123")
	if err != nil {
		t.Fatal(err)
	}
	return channelsFixture{rolesFixture: f, stranger: stranger}
}

func (f channelsFixture) channel(t *testing.T, title string) *SpaceConversation {
	t.Helper()
	channel, err := f.database.CreateSpaceConversation(f.ctx, f.owner.ID, f.space.ID, title, nil)
	if err != nil {
		t.Fatalf("CreateSpaceConversation(%s) error = %v", title, err)
	}
	return channel
}

func (f channelsFixture) grant(t *testing.T, user *User, name string, permissions ...string) {
	t.Helper()
	role := f.role(t, name, permissions...)
	if _, err := f.database.SetSpaceMemberRoles(f.ctx, f.owner.ID, f.space.ID, user.ID, []string{role.ID}); err != nil {
		t.Fatalf("SetSpaceMemberRoles(%s) error = %v", name, err)
	}
}

func categoryNames(categories []SpaceChannelCategory) []string {
	out := []string{}
	for _, category := range categories {
		out = append(out, category.Name)
	}
	return out
}

func channelOrder(t *testing.T, f channelsFixture, categoryID string) []string {
	t.Helper()
	conversations, err := f.database.SpaceConversations(f.ctx, f.owner.ID, f.space.ID)
	if err != nil {
		t.Fatal(err)
	}
	byPosition := map[int]string{}
	for _, conversation := range conversations {
		inCategory := conversation.CategoryID != nil && *conversation.CategoryID == categoryID
		if conversation.Kind == "standard" && (inCategory || categoryID == "" && conversation.CategoryID == nil) {
			byPosition[conversation.Position] = conversation.Title
		}
	}
	out := []string{}
	for position := 0; position < len(byPosition); position++ {
		title, ok := byPosition[position]
		if !ok {
			t.Fatalf("positions in %q have a gap: %v", categoryID, byPosition)
		}
		out = append(out, title)
	}
	return out
}

func sameStrings(got, want []string) bool {
	if len(got) != len(want) {
		return false
	}
	for index := range got {
		if got[index] != want[index] {
			return false
		}
	}
	return true
}

func TestChannelCategoriesAreManagedOnlyByThoseWhoManageChannels(t *testing.T) {
	f := newChannelsFixture(t, "categories-rights")
	if _, err := f.database.CreateSpaceChannelCategory(f.ctx, f.rest.ID, f.space.ID, "Rest's"); !errors.Is(err, ErrSpaceForbidden) {
		t.Fatalf("a plain member made a category: %v", err)
	}
	if _, err := f.database.CreateSpaceChannelCategory(f.ctx, f.stranger.ID, f.space.ID, "Stranger's"); !errors.Is(err, ErrSpaceForbidden) {
		t.Fatalf("a stranger made a category: %v", err)
	}
	if _, err := f.database.SpaceChannelCategories(f.ctx, f.stranger.ID, f.space.ID); !errors.Is(err, ErrSpaceForbidden) {
		t.Fatalf("a stranger listed categories: %v", err)
	}
	for _, name := range []string{"", "   ", string(make([]rune, 81))} {
		if _, err := f.database.CreateSpaceChannelCategory(f.ctx, f.owner.ID, f.space.ID, name); !errors.Is(err, ErrSpaceInvalid) {
			t.Fatalf("category named %q: %v", name, err)
		}
	}
	f.grant(t, f.crew, "Builders", spaces.PermissionChannelsManage)
	built, err := f.database.CreateSpaceChannelCategory(f.ctx, f.crew.ID, f.space.ID, "  Builds  ")
	if err != nil || built.Name != "Builds" || built.Position != 1 {
		t.Fatalf("CreateSpaceChannelCategory(crew) = %#v, %v", built, err)
	}
	newName := "Rest's builds"
	if _, err := f.database.UpdateSpaceChannelCategory(f.ctx, f.rest.ID, f.space.ID, built.ID, SpaceChannelCategoryChange{Name: &newName}); !errors.Is(err, ErrSpaceForbidden) {
		t.Fatalf("a plain member renamed a category: %v", err)
	}
	if err := f.database.DeleteSpaceChannelCategory(f.ctx, f.rest.ID, f.space.ID, built.ID); !errors.Is(err, ErrSpaceForbidden) {
		t.Fatalf("a plain member deleted a category: %v", err)
	}
	if err := f.database.DeleteSpaceChannelCategory(f.ctx, f.owner.ID, f.space.ID, "space_category_missing"); !errors.Is(err, ErrSpaceNotFound) {
		t.Fatalf("deleting a missing category: %v", err)
	}
	listed, err := f.database.SpaceChannelCategories(f.ctx, f.rest.ID, f.space.ID)
	if err != nil || !sameStrings(categoryNames(listed), []string{"Channels", "Builds"}) {
		t.Fatalf("SpaceChannelCategories(rest) = %v, %v", categoryNames(listed), err)
	}
	events, _, err := f.database.SpaceEventsAfter(f.ctx, f.rest.ID, 0, 1000)
	if err != nil {
		t.Fatal(err)
	}
	seen := false
	for _, event := range events {
		seen = seen || event.EventType == "channel_category.created" && event.EntityID == built.ID
	}
	if !seen {
		t.Fatal("a member who reads the Space should see the new category")
	}
}

func TestChannelCategoriesKeepTheOrderTheyArePlacedIn(t *testing.T) {
	f := newChannelsFixture(t, "categories-order")
	ids := map[string]string{}
	for _, name := range []string{"Alpha", "Beta", "Gamma"} {
		category, err := f.database.CreateSpaceChannelCategory(f.ctx, f.owner.ID, f.space.ID, name)
		if err != nil {
			t.Fatal(err)
		}
		ids[name] = category.ID
	}
	first := ""
	moved, err := f.database.UpdateSpaceChannelCategory(f.ctx, f.owner.ID, f.space.ID, ids["Gamma"], SpaceChannelCategoryChange{AfterID: &first})
	if err != nil || moved.Position != 0 {
		t.Fatalf("moving Gamma first = %#v, %v", moved, err)
	}
	afterAlpha, renamed := ids["Alpha"], "Bravo"
	if _, err := f.database.UpdateSpaceChannelCategory(f.ctx, f.owner.ID, f.space.ID, ids["Beta"], SpaceChannelCategoryChange{Name: &renamed, AfterID: &afterAlpha}); err != nil {
		t.Fatal(err)
	}
	listed, err := f.database.SpaceChannelCategories(f.ctx, f.owner.ID, f.space.ID)
	if err != nil || !sameStrings(categoryNames(listed), []string{"Gamma", "Channels", "Alpha", "Bravo"}) {
		t.Fatalf("order = %v, %v", categoryNames(listed), err)
	}
	self, unknown := ids["Alpha"], "space_category_unknown"
	for _, after := range []*string{&self, &unknown} {
		if _, err := f.database.UpdateSpaceChannelCategory(f.ctx, f.owner.ID, f.space.ID, ids["Alpha"], SpaceChannelCategoryChange{AfterID: after}); !errors.Is(err, ErrSpaceInvalid) {
			t.Fatalf("placing after %s: %v", *after, err)
		}
	}
	blank := " "
	if _, err := f.database.UpdateSpaceChannelCategory(f.ctx, f.owner.ID, f.space.ID, ids["Alpha"], SpaceChannelCategoryChange{Name: &blank}); !errors.Is(err, ErrSpaceInvalid) {
		t.Fatalf("blank rename: %v", err)
	}
}

func TestChannelsMoveBetweenCategoriesAndLandInChannelsWhenTheirCategoryGoes(t *testing.T) {
	f := newChannelsFixture(t, "categories-channels")
	builds, err := f.database.CreateSpaceChannelCategory(f.ctx, f.owner.ID, f.space.ID, "Builds")
	if err != nil {
		t.Fatal(err)
	}
	loose := f.channel(t, "loose")
	inside, err := f.database.CreateSpaceChannelInCategory(f.ctx, f.owner.ID, f.space.ID, "inside", nil, nil, false, builds.ID)
	if err != nil || inside.CategoryID == nil || *inside.CategoryID != builds.ID || inside.Position != 0 {
		t.Fatalf("CreateSpaceChannelInCategory = %#v, %v", inside, err)
	}
	if _, err := f.database.CreateSpaceChannelInCategory(f.ctx, f.owner.ID, f.space.ID, "lost", nil, nil, false, "space_category_other"); !errors.Is(err, ErrSpaceInvalid) {
		t.Fatalf("a channel in a missing category: %v", err)
	}
	placed, err := f.database.PlaceSpaceChannel(f.ctx, f.owner.ID, f.space.ID, loose.ID, builds.ID, inside.ID)
	if err != nil || placed.CategoryID == nil || *placed.CategoryID != builds.ID {
		t.Fatalf("PlaceSpaceChannel = %#v, %v", placed, err)
	}
	if got := channelOrder(t, f, builds.ID); !sameStrings(got, []string{"inside", "loose"}) {
		t.Fatalf("Builds = %v", got)
	}
	if _, err := f.database.PlaceSpaceChannel(f.ctx, f.owner.ID, f.space.ID, loose.ID, builds.ID, ""); err != nil {
		t.Fatal(err)
	}
	if got := channelOrder(t, f, builds.ID); !sameStrings(got, []string{"loose", "inside"}) {
		t.Fatalf("Builds after moving loose first = %v", got)
	}
	if _, err := f.database.PlaceSpaceChannel(f.ctx, f.rest.ID, f.space.ID, loose.ID, "", ""); !errors.Is(err, ErrSpaceForbidden) {
		t.Fatalf("a plain member moved a channel: %v", err)
	}
	if _, err := f.database.PlaceSpaceChannel(f.ctx, f.owner.ID, f.space.ID, loose.ID, builds.ID, "space_conversation_elsewhere"); !errors.Is(err, ErrSpaceInvalid) {
		t.Fatalf("placing after a channel not in the category: %v", err)
	}
	if _, err := f.database.PlaceSpaceChannel(f.ctx, f.owner.ID, f.space.ID, "space_conversation_missing", "", ""); !errors.Is(err, ErrSpaceNotFound) {
		t.Fatalf("placing a missing channel: %v", err)
	}
	home := ""
	categories, err := f.database.SpaceChannelCategories(f.ctx, f.owner.ID, f.space.ID)
	if err != nil {
		t.Fatal(err)
	}
	for _, category := range categories {
		if category.Default {
			home = category.ID
		}
	}
	if home == "" {
		t.Fatal("the Space has no Channels category")
	}
	before := channelOrder(t, f, home)
	if err := f.database.DeleteSpaceChannelCategory(f.ctx, f.owner.ID, f.space.ID, builds.ID); err != nil {
		t.Fatal(err)
	}
	want := append(append([]string{}, before...), "loose", "inside")
	if got := channelOrder(t, f, home); !sameStrings(got, want) {
		t.Fatalf("Channels after the category went = %v, want %v", got, want)
	}
	if listed, err := f.database.SpaceChannelCategories(f.ctx, f.owner.ID, f.space.ID); err != nil || !sameStrings(categoryNames(listed), []string{"Channels"}) {
		t.Fatalf("categories after delete = %v, %v", categoryNames(listed), err)
	}
}
