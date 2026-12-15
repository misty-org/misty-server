package spacechat

import (
	"net/http"
	"testing"

	"github.com/misty-org/misty-server/test/testkit/apitest"
)

type spaceRole struct {
	ID          string   `json:"id"`
	Name        string   `json:"name"`
	Color       string   `json:"color"`
	Position    int      `json:"position"`
	Permissions []string `json:"permissions"`
	IsDefault   bool     `json:"is_default"`
}

func roles(p *apitest.Person, space string) []spaceRole {
	var out []spaceRole
	p.Do(http.MethodGet, "/v1/spaces/"+space+"/roles", nil).Want(http.StatusOK).Decode(&out)
	return out
}

func TestARoleIsCreatedRenamedReorderedAndDeleted(t *testing.T) {
	s := apitest.Start(t)
	ana := s.Person("ana")
	space := ana.Space("Harbor")
	first := role(ana, space, "Crew", "messages.read")
	second := role(ana, space, "Captains", "messages.manage")
	var renamed spaceRole
	ana.Do(http.MethodPatch, "/v1/spaces/"+space+"/roles/"+first, map[string]any{"name": "Deckhands", "color": "#1A2B3C"}).
		Want(http.StatusOK).Decode(&renamed)
	if renamed.Name != "Deckhands" || renamed.Color != "#1a2b3c" {
		t.Fatalf("rename gave %+v", renamed)
	}
	var reordered []spaceRole
	ana.Do(http.MethodPut, "/v1/spaces/"+space+"/roles/order", map[string]any{"role_ids": []string{first, second}}).
		Want(http.StatusOK).Decode(&reordered)
	positions := map[string]int{}
	for _, item := range reordered {
		positions[item.ID] = item.Position
	}
	if positions[first] <= positions[second] {
		t.Fatalf("the first role listed is not on top: %+v", reordered)
	}
	ana.Do(http.MethodPut, "/v1/spaces/"+space+"/roles/order", map[string]any{"role_ids": []string{first}}).Want(http.StatusBadRequest)
	ana.Do(http.MethodPut, "/v1/spaces/"+space+"/roles/order", map[string]any{"role_ids": []string{first, first}}).Want(http.StatusBadRequest)
	ana.Do(http.MethodDelete, "/v1/spaces/"+space+"/roles/"+second, nil).Want(http.StatusNoContent)
	for _, item := range roles(ana, space) {
		if item.ID == second {
			t.Fatal("a deleted role is still listed")
		}
	}
	refused(t, ana.Do(http.MethodDelete, "/v1/spaces/"+space+"/roles/"+second, nil))
}

func TestARoleNeedsAValidNameColorAndPermissions(t *testing.T) {
	s := apitest.Start(t)
	ana := s.Person("ana")
	space := ana.Space("Harbor")
	ana.Do(http.MethodPost, "/v1/spaces/"+space+"/roles", map[string]any{"permissions": []string{}}).Want(http.StatusBadRequest)
	ana.Do(http.MethodPost, "/v1/spaces/"+space+"/roles", map[string]any{"name": "  "}).Want(http.StatusBadRequest)
	ana.Do(http.MethodPost, "/v1/spaces/"+space+"/roles", map[string]any{"name": "Everyone"}).Want(http.StatusBadRequest)
	ana.Do(http.MethodPost, "/v1/spaces/"+space+"/roles", map[string]any{"name": "Crew", "color": "red"}).Want(http.StatusBadRequest)
	ana.Do(http.MethodPost, "/v1/spaces/"+space+"/roles", map[string]any{"name": "Crew", "permissions": []string{"launch.rockets"}}).
		Want(http.StatusBadRequest)
}

func TestTheEveryoneRoleKeepsItsNameAndCannotBeDeleted(t *testing.T) {
	s := apitest.Start(t)
	ana := s.Person("ana")
	space := ana.Space("Harbor")
	everyone := ""
	for _, item := range roles(ana, space) {
		if item.IsDefault {
			everyone = item.ID
		}
	}
	if everyone == "" {
		t.Fatal("no default role is listed")
	}
	ana.Do(http.MethodPatch, "/v1/spaces/"+space+"/roles/"+everyone, map[string]any{"name": "All hands"}).Want(http.StatusBadRequest)
	ana.Do(http.MethodPatch, "/v1/spaces/"+space+"/roles/"+everyone, map[string]any{"permissions": []string{"messages.read"}}).
		Want(http.StatusOK)
	ana.Do(http.MethodDelete, "/v1/spaces/"+space+"/roles/"+everyone, nil).Want(http.StatusBadRequest)
}

func TestAMemberWithoutRolePermissionCannotManageRoles(t *testing.T) {
	s := apitest.Start(t)
	ana, ben, eve := s.Person("ana"), s.Person("ben"), s.Person("eve")
	space := ana.Space("Harbor")
	ana.Invite(space, ben)
	crew := role(ana, space, "Crew")
	if len(roles(ben, space)) < 2 {
		t.Fatal("a member does not see the roles")
	}
	refused(t, eve.Do(http.MethodGet, "/v1/spaces/"+space+"/roles", nil))
	refused(t, ben.Do(http.MethodPost, "/v1/spaces/"+space+"/roles", map[string]any{"name": "Mine"}))
	refused(t, ben.Do(http.MethodPatch, "/v1/spaces/"+space+"/roles/"+crew, map[string]any{"name": "Mine"}))
	refused(t, ben.Do(http.MethodDelete, "/v1/spaces/"+space+"/roles/"+crew, nil))
	refused(t, ben.Do(http.MethodPut, "/v1/spaces/"+space+"/roles/order", map[string]any{"role_ids": []string{crew}}))
	refused(t, ben.Do(http.MethodPut, "/v1/spaces/"+space+"/members/"+ben.ID+"/roles", map[string]any{"role_ids": []string{crew}}))
}

func TestARoleManagerCannotReachARoleAboveTheirOwn(t *testing.T) {
	s := apitest.Start(t)
	ana, ben := s.Person("ana"), s.Person("ben")
	space := ana.Space("Harbor")
	ana.Invite(space, ben)
	high := role(ana, space, "High")
	managers := role(ana, space, "Managers", "roles.manage")
	ana.Do(http.MethodPut, "/v1/spaces/"+space+"/roles/order", map[string]any{"role_ids": []string{high, managers}}).Want(http.StatusOK)
	grant(ana, space, ben, managers)
	low := role(ben, space, "Low")
	ben.Do(http.MethodPatch, "/v1/spaces/"+space+"/roles/"+low, map[string]any{"name": "Lower"}).Want(http.StatusOK)
	refused(t, ben.Do(http.MethodPatch, "/v1/spaces/"+space+"/roles/"+high, map[string]any{"name": "Mine"}))
	refused(t, ben.Do(http.MethodDelete, "/v1/spaces/"+space+"/roles/"+high, nil))
	var member struct {
		RoleIDs []string `json:"role_ids"`
	}
	ben.Do(http.MethodPut, "/v1/spaces/"+space+"/members/"+ben.ID+"/roles", map[string]any{"role_ids": []string{managers, high}}).
		Want(http.StatusOK).Decode(&member)
	for _, held := range member.RoleIDs {
		if held == high {
			t.Fatal("a role manager gave themselves a role above their own")
		}
	}
	ben.Do(http.MethodDelete, "/v1/spaces/"+space+"/roles/"+low, nil).Want(http.StatusNoContent)
}

func TestAssigningRolesShowsOnTheMember(t *testing.T) {
	s := apitest.Start(t)
	ana, ben, eve := s.Person("ana"), s.Person("ben"), s.Person("eve")
	space := ana.Space("Harbor")
	ana.Invite(space, ben)
	crew := role(ana, space, "Crew")
	var member struct {
		PortraitSlot *int     `json:"portrait_slot"`
		UserID       string   `json:"user_id"`
		RoleIDs      []string `json:"role_ids"`
	}
	ana.Do(http.MethodPut, "/v1/spaces/"+space+"/members/"+ben.ID+"/roles", map[string]any{"role_ids": []string{crew}}).
		Want(http.StatusOK).Decode(&member)
	if member.PortraitSlot == nil || *member.PortraitSlot != 1 || len(member.RoleIDs) != 1 || member.RoleIDs[0] != crew {
		t.Fatalf("assigned roles %+v", member)
	}
	ana.Do(http.MethodPut, "/v1/spaces/"+space+"/members/"+ben.ID+"/roles", map[string]any{"role_ids": []string{"role_missing"}}).
		Want(http.StatusBadRequest)
	refused(t, ana.Do(http.MethodPut, "/v1/spaces/"+space+"/members/"+eve.ID+"/roles", map[string]any{"role_ids": []string{crew}}))
	ana.Do(http.MethodPut, "/v1/spaces/"+space+"/members/"+ben.ID+"/roles", map[string]any{"role_ids": []string{}}).Want(http.StatusOK)
}
