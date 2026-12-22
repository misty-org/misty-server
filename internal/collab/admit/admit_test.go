package admit

import (
	"context"
	"testing"

	"github.com/misty-org/misty-server/internal/collab/wire"
)

func TestPeopleAndFiles(t *testing.T) {
	gate := Gate{
		Member: func(_ context.Context, spaceID, userID string) (Member, error) {
			if spaceID != "sp" {
				return Member{}, ErrSpaceMissing
			}
			if userID != "ana" {
				return Member{}, ErrNotMember
			}
			return Member{Name: "Ana"}, nil
		},
		File: func(_ context.Context, _, fileID, _ string) (FileAccess, error) {
			switch fileID {
			case "art_edit":
				return FileAccess{Read: true, Write: true}, nil
			case "art_view":
				return FileAccess{Read: true}, nil
			}
			return FileAccess{}, ErrFileMissing
		},
	}
	ana := Who{Kind: KindPerson, ID: "ana"}
	if grant, err := gate.Check(context.Background(), ana, "sp", "k"); err != nil || grant.Role != RoleEdit || grant.Who.Identity.Name != "Ana" {
		t.Fatalf("member %+v %v", grant, err)
	}
	if grant, err := gate.CheckFile(context.Background(), ana, "sp", "art_edit"); err != nil || grant.Role != RoleEdit {
		t.Fatalf("edit file %+v %v", grant, err)
	}
	if grant, _ := gate.CheckFile(context.Background(), ana, "sp", "art_view"); grant.Role != RoleView {
		t.Fatalf("view file %+v", grant)
	}
	cases := map[string]int{"missing-space": wire.CloseNotFound, "not-member": wire.CloseForbidden, "missing-file": wire.CloseNotFound}
	for name, want := range cases {
		who, space, file := ana, "sp", "art_edit"
		switch name {
		case "missing-space":
			space = "gone"
		case "not-member":
			who = Who{Kind: KindPerson, ID: "sam"}
		case "missing-file":
			file = "art_gone"
		}
		if _, err := gate.CheckFile(context.Background(), who, space, file); CodeOf(err) != want {
			t.Errorf("%s gave %v", name, err)
		}
	}
	gate.File = nil
	if _, err := gate.CheckFile(context.Background(), ana, "sp", "art_edit"); CodeOf(err) != wire.CloseForbidden {
		t.Fatalf("a gate with no file check let a person in: %v", err)
	}
	if _, err := gate.Authenticate(""); CodeOf(err) != wire.CloseUnauthorized {
		t.Fatalf("an empty token: %v", err)
	}
}

func TestATicketWithAProofMustNameItsKey(t *testing.T) {
	gate := Gate{VerifyPerson: func(token string) (PersonToken, error) {
		if token != "ticket" {
			return PersonToken{}, ErrUnauthorized
		}
		return PersonToken{UserID: "ana", SessionID: "ses_a", JKT: "key-a"}, nil
	}}
	if who, err := gate.Identify(TokenCredential("ticket")); err != nil || who.ID != "ana" {
		t.Fatalf("a ticket alone %+v %v", who, err)
	}
	if who, err := gate.Identify(ProvenTokenCredential("ticket", "key-a")); err != nil || who.ID != "ana" {
		t.Fatalf("a ticket with its key's proof %+v %v", who, err)
	}
	if _, err := gate.Identify(ProvenTokenCredential("ticket", "key-b")); CodeOf(err) != wire.CloseUnauthorized {
		t.Fatalf("a ticket with another key's proof: %v", err)
	}
	carried := ProvenTokenCredential("", "key-b").WithToken("ticket")
	if _, err := gate.Identify(carried); CodeOf(err) != wire.CloseUnauthorized {
		t.Fatalf("a ticket sent in the first frame lost the socket's proof: %v", err)
	}
}
