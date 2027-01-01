package db

import (
	"reflect"
	"slices"
	"testing"

	"github.com/misty-org/misty-server/internal/permit"
	"github.com/misty-org/misty-server/internal/spaces"
)

const testSpace, testChannel = "space:s", "channel:c"

func permitsOf(facts permit.Facts, chain []string, rules ...permit.Rule) permits {
	facts.Member = true
	return permits{person: "ana", facts: facts, chain: chain, rules: rules}
}

func TestPermitsOfAMemberAnAdministratorAndTheOwner(t *testing.T) {
	everyone := placeRule(testSpace, "everyone", spaces.DefaultEveryonePermissions(), nil)
	at := []string{testSpace}
	if got, want := permitsOf(permit.Facts{}, at, everyone).List(), append(spaces.DefaultEveryonePermissions(), spaces.PermissionSpaceLeave); !sameSet(got, want) {
		t.Errorf("a member holds %v, want %v", got, want)
	}
	if got := permitsOf(permit.Facts{Owner: true}, at, everyone).List(); !sameSet(got, spaces.OwnerPermissions()) {
		t.Errorf("the owner holds %v", got)
	}
	admin := permitsOf(permit.Facts{Roles: []string{"admin"}}, at, everyone, placeRule(testSpace, "role:admin", []string{PermissionAdministrator}, nil))
	for _, right := range spaces.AllPermissions() {
		if admin.Has(right) == spaces.IsOwnerOnlyPermission(right) {
			t.Errorf("an administrator holds %s: %v", right, admin.Has(right))
		}
	}
	if permitsOf(permit.Facts{Roles: []string{"odd"}}, at, everyone, placeRule(testSpace, "role:odd", []string{spaces.PermissionSpaceDelete}, nil)).Has(spaces.PermissionSpaceDelete) {
		t.Error("a role carried space.delete, which is the owner's alone")
	}
	if got := permitsOf(permit.Facts{OnlyLook: true}, at, everyone).List(); !sameSet(got, []string{PermissionMessagesRead, spaces.PermissionStorageViewOwn, spaces.PermissionSpaceLeave}) {
		t.Errorf("in a timeout someone holds %v, want looking and leaving", got)
	}
	if (permits{}).Has(PermissionMessagesRead) {
		t.Error("no permits at all allow reading")
	}
}

func TestChannelRulesSayNothingAboutTheSpacesOwnRights(t *testing.T) {
	chain := []string{testSpace, "category:k", testChannel}
	rules := []permit.Rule{
		placeRule(testSpace, "everyone", []string{PermissionMessagesRead, PermissionMessagesPin}, nil),
		placeRule(testSpace, "role:keeper", []string{PermissionChannelsManage}, nil),
		placeRule("category:k", "everyone", nil, []string{PermissionMessagesRead}),
	}
	keeper := permit.Facts{Roles: []string{"keeper"}}
	if got := permitsOf(keeper, chain, rules...).List(); len(got) != 0 {
		t.Errorf("in a channel someone can't read they hold %v", got)
	}
	opened := append(slices.Clone(rules), placeRule(testChannel, "person:ana", []string{PermissionMessagesRead}, []string{PermissionChannelsManage}))
	held := permitsOf(keeper, chain, opened...)
	if !held.Has(PermissionChannelsManage) {
		t.Error("a channel's rule took channels.manage away")
	}
	if held.Has(PermissionMessagesPin) {
		t.Error("something came along from a closed category")
	}
	held.facts.Frozen = true
	if held.Has(PermissionMessagesPin) || !held.Has(PermissionMessagesRead) || !held.Has(PermissionChannelsManage) {
		t.Errorf("in an archived channel someone holds %v, want reading and managing", held.List())
	}
}

func TestInADirectMessageNobodyIsInCharge(t *testing.T) {
	quiet := placeRule(testSpace, "everyone", []string{PermissionMessagesManage, PermissionMentionEveryone, PermissionThreadsPrivate}, nil)
	admin := placeRule(testSpace, "role:admin", []string{PermissionAdministrator}, nil)
	rules := append([]permit.Rule{quiet, admin}, privateChatRules(testChannel, "ana", []permit.Rule{quiet, admin})...)
	chat := []string{PermissionMessagesRead, PermissionMessagesWrite, PermissionAttachmentUpload, PermissionMessagesReact,
		PermissionThreadsCreate, PermissionMessagesPin, PermissionVoiceConnect, PermissionVoiceSpeak, PermissionVoiceVideo, PermissionVoiceScreen}
	for _, c := range []struct {
		name  string
		facts permit.Facts
		who   string
		want  []string
	}{
		{"the Space's owner", permit.Facts{Owner: true, Listed: true}, "ana", chat},
		{"an administrator", permit.Facts{Roles: []string{"admin"}, Listed: true}, "bo", chat},
		{"someone whose roles don't let them read", permit.Facts{Listed: true}, "cy", nil},
		{"the owner, not in it", permit.Facts{Owner: true}, "ana", nil},
		{"after a block", permit.Facts{Owner: true, Listed: true, OnlyLook: true}, "ana", []string{PermissionMessagesRead}},
		{"after the other one left", permit.Facts{Owner: true, Listed: true, Frozen: true}, "ana", []string{PermissionMessagesRead}},
	} {
		c.facts.Private = true
		held := permitsOf(c.facts, []string{testSpace, testChannel}, rules...)
		held.person = c.who
		if got := held.List(); !sameSet(got, c.want) {
			t.Errorf("%s holds %v, want %v", c.name, got, c.want)
		}
	}
}

func sameSet(a, b []string) bool {
	return reflect.DeepEqual(slices.Sorted(slices.Values(a)), slices.Sorted(slices.Values(b)))
}
