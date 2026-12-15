package spacechat

import (
	"bytes"
	"context"
	"net/http"
	"testing"

	"github.com/misty-org/misty-server/test/testkit/apitest"
)

func memberIDs(p *apitest.Person, space string) map[string]string {
	var out struct {
		Members []struct {
			UserID string `json:"user_id"`
			Role   string `json:"role"`
		} `json:"members"`
	}
	p.Do(http.MethodGet, "/v1/spaces/"+space+"/members", nil).Want(http.StatusOK).Decode(&out)
	roles := map[string]string{}
	for _, member := range out.Members {
		roles[member.UserID] = member.Role
	}
	return roles
}

func TestTheOwnerRemovesAMemberAndAMemberLeaves(t *testing.T) {
	s := apitest.Start(t)
	ana, ben, cat, eve := s.Person("ana"), s.Person("ben"), s.Person("cat"), s.Person("eve")
	space := ana.Space("Harbor")
	ana.Invite(space, ben)
	ana.Invite(space, cat)
	if len(memberIDs(ben, space)) != 3 {
		t.Fatal("the member list is incomplete")
	}
	refused(t, eve.Do(http.MethodGet, "/v1/spaces/"+space+"/members", nil))
	refused(t, cat.Do(http.MethodDelete, "/v1/spaces/"+space+"/members/"+ben.ID, nil))
	refused(t, ben.Do(http.MethodDelete, "/v1/spaces/"+space+"/members/"+ana.ID, nil))
	ana.Do(http.MethodDelete, "/v1/spaces/"+space+"/members/"+ben.ID, nil).Want(http.StatusNoContent)
	refused(t, ben.Do(http.MethodGet, "/v1/spaces/"+space, nil))
	cat.Do(http.MethodPost, "/v1/spaces/"+space+"/leave", nil).Want(http.StatusNoContent)
	refused(t, cat.Do(http.MethodGet, "/v1/spaces/"+space+"/messages", nil))
	ana.Do(http.MethodPost, "/v1/spaces/"+space+"/leave", nil).Want(http.StatusBadRequest)
	refused(t, eve.Do(http.MethodPost, "/v1/spaces/"+space+"/leave", nil))
	if roles := memberIDs(ana, space); len(roles) != 1 || roles[ana.ID] != "owner" {
		t.Fatalf("members after removal and leaving: %v", roles)
	}
}

func TestAMemberWithRemovePermissionRemovesOnlyThoseBelowThem(t *testing.T) {
	s := apitest.Start(t)
	ana, ben, cat := s.Person("ana"), s.Person("ben"), s.Person("cat")
	space := ana.Space("Harbor")
	ana.Invite(space, ben)
	ana.Invite(space, cat)
	bouncers := role(ana, space, "Bouncers", "members.remove")
	grant(ana, space, ben, bouncers)
	refused(t, ben.Do(http.MethodDelete, "/v1/spaces/"+space+"/members/"+ana.ID, nil))
	ben.Do(http.MethodDelete, "/v1/spaces/"+space+"/members/"+cat.ID, nil).Want(http.StatusNoContent)
	refused(t, cat.Do(http.MethodGet, "/v1/spaces/"+space, nil))
}

func TestOwnershipIsTransferredToAMember(t *testing.T) {
	s := apitest.Start(t)
	ana, ben, eve := s.Person("ana"), s.Person("ben"), s.Person("eve")
	space := ana.Space("Harbor")
	ana.Invite(space, ben)
	refused(t, ben.Do(http.MethodPost, "/v1/spaces/"+space+"/transfer", map[string]string{"user_id": ben.ID}))
	refused(t, ana.Do(http.MethodPost, "/v1/spaces/"+space+"/transfer", map[string]string{"user_id": eve.ID}))
	ana.Do(http.MethodPost, "/v1/spaces/"+space+"/transfer", map[string]string{"user_id": ana.ID}).Want(http.StatusBadRequest)
	ana.Do(http.MethodPost, "/v1/spaces/"+space+"/transfer", map[string]string{"user_id": ben.ID}).Want(http.StatusNoContent)
	roles := memberIDs(ana, space)
	if roles[ben.ID] != "owner" || roles[ana.ID] != "member" {
		t.Fatalf("roles after transfer: %v", roles)
	}
	refused(t, ana.Do(http.MethodDelete, "/v1/spaces/"+space, map[string]string{"confirmation": "Harbor"}))
	ana.Do(http.MethodPost, "/v1/spaces/"+space+"/leave", nil).Want(http.StatusNoContent)
	ben.Do(http.MethodDelete, "/v1/spaces/"+space, map[string]string{"confirmation": "Harbor"}).Want(http.StatusNoContent)
}

func TestBoostsAreReadByMembersOnly(t *testing.T) {
	s := apitest.Start(t)
	ana, ben, eve := s.Person("ana"), s.Person("ben"), s.Person("eve")
	space := ana.Space("Harbor")
	ana.Invite(space, ben)
	if err := s.Database.SetSpaceBoosts(context.Background(), space, ben.ID, 3); err != nil {
		t.Fatal(err)
	}
	var state struct {
		SpaceID  string `json:"space_id"`
		Boosters []struct {
			UserID string `json:"user_id"`
			Boosts int64  `json:"boosts"`
		} `json:"boosters"`
	}
	ana.Do(http.MethodGet, "/v1/spaces/"+space+"/boosts", nil).Want(http.StatusOK).Decode(&state)
	if state.SpaceID != space || len(state.Boosters) != 1 || state.Boosters[0].UserID != ben.ID || state.Boosters[0].Boosts != 3 {
		t.Fatalf("boosts %+v", state)
	}
	refused(t, eve.Do(http.MethodGet, "/v1/spaces/"+space+"/boosts", nil))
	s.Anonymous().Do(http.MethodGet, "/v1/spaces/"+space+"/boosts", nil).Want(http.StatusUnauthorized)
}

func TestASpacePictureIsUploadedServedAndRemoved(t *testing.T) {
	s := apitest.Start(t)
	ana, ben, eve := s.Person("ana"), s.Person("ben"), s.Person("eve")
	space := ana.Space("Harbor")
	ana.Invite(space, ben)
	path := "/v1/spaces/" + space + "/avatar"
	ben.Do(http.MethodGet, path, nil).Want(http.StatusNotFound)
	picture := pngBytes(t, 8)
	uploaded := ana.Do(http.MethodPut, path, picture, apitest.Header{"Content-Type": "image/png"}).Want(http.StatusOK).Map()
	if uploaded["avatar_version"].(float64) < 1 {
		t.Fatalf("upload gave %v", uploaded)
	}
	served := ben.Do(http.MethodGet, path, nil).Want(http.StatusOK)
	if !bytes.Equal(served.Body.Bytes(), picture) || served.Header().Get("Content-Type") != "image/png" {
		t.Fatalf("served %d bytes as %q", served.Body.Len(), served.Header().Get("Content-Type"))
	}
	refused(t, eve.Do(http.MethodGet, path, nil))
	refused(t, ben.Do(http.MethodPut, path, picture))
	refused(t, eve.Do(http.MethodDelete, path, nil))
	ana.Do(http.MethodDelete, path, nil).Want(http.StatusOK)
	ben.Do(http.MethodGet, path, nil).Want(http.StatusNotFound)
	ana.Do(http.MethodPost, path, nil).Want(http.StatusMethodNotAllowed)
}

func TestASpacePictureMustBeAReasonablePNG(t *testing.T) {
	s := apitest.Start(t)
	ana := s.Person("ana")
	space := ana.Space("Harbor")
	path := "/v1/spaces/" + space + "/avatar"
	ana.Do(http.MethodPut, path, []byte("GIF89a not a png")).Want(http.StatusBadRequest)
	ana.Do(http.MethodPut, path, []byte{}).Want(http.StatusRequestEntityTooLarge)
	ana.Do(http.MethodPut, path, pngBytes(t, 4100)).Want(http.StatusBadRequest)
	ana.Do(http.MethodPut, path, bytes.Repeat([]byte{1}, 5<<20+2)).Want(http.StatusRequestEntityTooLarge)
	s.Anonymous().Do(http.MethodPut, path, pngBytes(t, 4)).Want(http.StatusUnauthorized)
}

func TestASpacePictureOutlineIsSetByThoseAllowed(t *testing.T) {
	s := apitest.Start(t)
	ana, ben := s.Person("ana"), s.Person("ben")
	space := ana.Space("Harbor")
	ana.Invite(space, ben)
	path := "/v1/spaces/" + space + "/avatar/decoration"
	saved := ana.Do(http.MethodPut, path, map[string]string{"outline": "#1A2B3C"}).Want(http.StatusOK).Map()
	if saved["avatar_decoration"].(map[string]any)["outline"] != "#1a2b3c" {
		t.Fatalf("decoration %v", saved)
	}
	got := ben.Do(http.MethodGet, "/v1/spaces/"+space, nil).Want(http.StatusOK).Map()
	if got["avatar_decoration"].(map[string]any)["outline"] != "#1a2b3c" {
		t.Fatalf("the Space shows %v", got["avatar_decoration"])
	}
	ana.Do(http.MethodPut, path, map[string]string{"outline": "red"}).Want(http.StatusBadRequest)
	ana.Do(http.MethodPut, path, map[string]string{"glow": "#ffffff"}).Want(http.StatusBadRequest)
	refused(t, ben.Do(http.MethodPut, path, map[string]string{"outline": "#000000"}))
	ana.Do(http.MethodPut, path, map[string]any{"outline": nil}).Want(http.StatusOK)
}

func TestAMembersPictureIsServedOnlyInsideTheSpace(t *testing.T) {
	s := apitest.Start(t)
	ana, ben, eve := s.Person("ana"), s.Person("ben"), s.Person("eve")
	space := ana.Space("Harbor")
	ana.Invite(space, ben)
	path := "/v1/spaces/" + space + "/members/" + ben.ID + "/avatar"
	ana.Do(http.MethodGet, path, nil).Want(http.StatusNotFound)
	picture := pngBytes(t, 6)
	ben.Do(http.MethodPut, "/v1/me/avatar", picture, apitest.Header{"Content-Type": "image/png"}).Want(http.StatusOK)
	served := ana.Do(http.MethodGet, path, nil).Want(http.StatusOK)
	if !bytes.Equal(served.Body.Bytes(), picture) {
		t.Fatal("the member's picture differs")
	}
	refused(t, eve.Do(http.MethodGet, path, nil))
	refused(t, ana.Do(http.MethodGet, "/v1/spaces/"+space+"/members/"+eve.ID+"/avatar", nil))
}

func TestSpacePortraitSlotsAreStableForMembers(t *testing.T) {
	s := apitest.Start(t)
	ana, ben, cat, dan := s.Person("ana"), s.Person("ben"), s.Person("cat"), s.Person("dan")
	space := ana.Space("Harbor")
	ana.Invite(space, ben)
	ana.Invite(space, cat)
	ben.Do(http.MethodPost, "/v1/spaces/"+space+"/leave", nil).Want(http.StatusNoContent)
	ana.Invite(space, dan)
	var out struct {
		Members []struct {
			UserID string `json:"user_id"`
			Slot   *int   `json:"portrait_slot"`
		} `json:"members"`
	}
	cat.Do(http.MethodGet, "/v1/spaces/"+space+"/members", nil).Want(http.StatusOK).Decode(&out)
	want := map[string]int{ana.ID: 0, cat.ID: 2, dan.ID: 1}
	for _, m := range out.Members {
		slot, ok := want[m.UserID]
		if !ok || m.Slot == nil || *m.Slot != slot {
			t.Fatalf("unexpected portrait slot for %s", m.UserID)
		}
		delete(want, m.UserID)
	}
	if len(want) != 0 {
		t.Fatal("missing members")
	}
}
