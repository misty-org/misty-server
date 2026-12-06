package db

import (
	"bytes"
	"crypto/ed25519"
	"encoding/binary"
	"errors"
	"testing"

	. "github.com/misty-org/misty-server/internal/platform/db"
	"github.com/misty-org/misty-server/internal/projectrepo"
)

func refTarget(epoch uint64) []byte {
	target := []byte(projectrepo.RefMagic)
	target = binary.BigEndian.AppendUint64(target, epoch)
	return append(target, bytes.Repeat([]byte{7}, 40)...)
}

func signedUpdate(projectID, branch string, seq uint64, prev []byte, user *User, device keyDevice) projectrepo.Update {
	update := projectrepo.Update{ProjectID: projectID, Branch: branch, Seq: seq, Prev: prev, Target: refTarget(0),
		UserID: user.ID, DeviceID: device.id, CreatedMS: seq}
	update.Signature = ed25519.Sign(device.key, update.SignedBytes())
	return update
}

func signedApproval(projectID, branch string, head []byte, user *User, device keyDevice) ([]byte, []byte) {
	approval := projectrepo.Approval{ProjectID: projectID, TargetBranch: projectrepo.MainBranch, SourceBranch: branch,
		SourceHash: head, UserID: user.ID, DeviceID: device.id, CreatedMS: 1}
	record := approval.SignedBytes()
	return record, ed25519.Sign(device.key, record)
}

func TestApprovalsCountOnlyForTheBranchHeadTheyName(t *testing.T) {
	f := newRolesFixture(t, "approvals")
	crewDevice, restDevice := newKeyDevice(11), newKeyDevice(12)
	f.confirmSelf(t, f.crew, crewDevice)
	f.confirmSelf(t, f.rest, restDevice)
	project, err := f.database.CreateSpaceProject(f.ctx, f.crew.ID, f.space.ID, SpaceProjectInput{Name: words("Approvals")})
	if err != nil {
		t.Fatal(err)
	}
	f.join(t, f.crew, project.ID, f.rest)
	if mine, err := f.database.ClaimProjectGenesis(f.ctx, f.crew.ID, crewDevice.id, project.ID); err != nil || !mine {
		t.Fatalf("ClaimProjectGenesis() = %v, %v", mine, err)
	}
	branch := f.rest.Username + "/feature"
	first := signedUpdate(project.ID, branch, 1, nil, f.rest, restDevice)
	if _, err := f.database.AcceptProjectBranchUpdate(f.ctx, f.rest.ID, first); err != nil {
		t.Fatalf("the owner couldn't start their branch: %v", err)
	}

	record, signature := signedApproval(project.ID, branch, first.Hash(), f.rest, restDevice)
	if err := f.database.AddProjectApproval(f.ctx, f.rest.ID, project.ID, record, signature); !errors.Is(err, projectrepo.ErrBranchForbidden) {
		t.Fatalf("a branch's owner approved their own branch: %v", err)
	}
	record, signature = signedApproval(project.ID, branch, first.Hash(), f.crew, crewDevice)
	if err := f.database.AddProjectApproval(f.ctx, f.rest.ID, project.ID, record, signature); !errors.Is(err, projectrepo.ErrMalformed) {
		t.Fatalf("someone posted another member's approval: %v", err)
	}
	forged := append([]byte(nil), signature...)
	forged[0] ^= 1
	if err := f.database.AddProjectApproval(f.ctx, f.crew.ID, project.ID, record, forged); !errors.Is(err, projectrepo.ErrBadSignature) {
		t.Fatalf("an approval with a broken signature was kept: %v", err)
	}
	if err := f.database.AddProjectApproval(f.ctx, f.crew.ID, project.ID, record, signature); err != nil {
		t.Fatalf("a reviewer couldn't approve: %v", err)
	}
	if approvals, err := f.database.ProjectApprovals(f.ctx, f.rest.ID, project.ID, branch); err != nil || len(approvals) != 1 || approvals[0].UserID != f.crew.ID {
		t.Fatalf("approvals of the branch's head = %#v, %v", approvals, err)
	}
	if _, err := f.database.ProjectApprovals(f.ctx, f.owner.ID, project.ID, branch); !errors.Is(err, ErrProjectNotFound) {
		t.Fatalf("someone outside the Project read its approvals: %v", err)
	}

	second := signedUpdate(project.ID, branch, 2, first.Hash(), f.rest, restDevice)
	if _, err := f.database.AcceptProjectBranchUpdate(f.ctx, f.rest.ID, second); err != nil {
		t.Fatal(err)
	}
	if approvals, err := f.database.ProjectApprovals(f.ctx, f.rest.ID, project.ID, branch); err != nil || len(approvals) != 0 {
		t.Fatalf("an approval outlived the head it named: %#v, %v", approvals, err)
	}
	if err := f.database.AddProjectApproval(f.ctx, f.crew.ID, project.ID, record, signature); !errors.Is(err, projectrepo.ErrSourceStale) {
		t.Fatalf("an approval of an old head was kept: %v", err)
	}
}
