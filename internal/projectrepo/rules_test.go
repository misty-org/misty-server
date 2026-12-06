package projectrepo

import (
	"bytes"
	"crypto/ed25519"
	"errors"
	"testing"
)

type device struct {
	signer Signer
	key    ed25519.PrivateKey
	id     string
}

func newDevice(seed byte, userID, username string) device {
	key := ed25519.NewKeyFromSeed(bytes.Repeat([]byte{seed}, ed25519.SeedSize))
	return device{
		signer: Signer{UserID: userID, Username: username, PublicKey: key.Public().(ed25519.PublicKey), Member: true, Usable: true},
		key:    key, id: "dev_" + username,
	}
}

func (d device) sign(u Update) Update {
	u.UserID, u.DeviceID = d.signer.UserID, d.id
	u.Signature = ed25519.Sign(d.key, u.SignedBytes())
	return u
}

func (d device) approve(u Update) Approval {
	a := Approval{ProjectID: u.ProjectID, TargetBranch: u.Branch, SourceBranch: u.SourceBranch, SourceHash: u.SourceHash,
		UserID: d.signer.UserID, DeviceID: d.id, CreatedMS: 1}
	a.Signature = ed25519.Sign(d.key, a.SignedBytes())
	return a
}

func allPacks([]byte) bool { return true }

func firstUpdate(branch string) Update {
	return Update{ProjectID: "prj_a", Branch: branch, Seq: 1, Target: target(), CreatedMS: 1}
}

func TestOwnBranchAccepted(t *testing.T) {
	matt := newDevice(1, "usr_matt", "matt")
	check := Check{Update: matt.sign(firstUpdate("matt/login")), Pusher: matt.signer, KnownPacks: allPacks}
	if err := check.Decide(); err != nil {
		t.Fatal(err)
	}
}

func TestRefusals(t *testing.T) {
	matt := newDevice(1, "usr_matt", "matt")
	ana := newDevice(2, "usr_ana", "ana")
	signed := matt.sign(firstUpdate("matt/login"))
	tampered := signed
	tampered.Branch = "matt/other"
	revoked := matt.signer
	revoked.Usable = false
	outsider := matt.signer
	outsider.Member = false
	cases := map[string]struct {
		check Check
		want  error
	}{
		"someone else's prefix":   {Check{Update: matt.sign(firstUpdate("ana/b1")), Pusher: matt.signer, KnownPacks: allPacks}, ErrBranchForbidden},
		"someone else's branch":   {Check{Update: matt.sign(firstUpdate("matt/x")), Pusher: matt.signer, Branch: BranchState{Exists: true, OwnerUserID: "usr_ana", Seq: 1, HeadHash: make([]byte, 32)}, KnownPacks: allPacks}, ErrBranchForbidden},
		"main without merge role": {Check{Update: matt.sign(firstUpdate("main")), Pusher: matt.signer, KnownPacks: allPacks}, ErrMainProtected},
		"tampered after signing":  {Check{Update: tampered, Pusher: matt.signer, KnownPacks: allPacks}, ErrBadSignature},
		"other device's key":      {Check{Update: signed, Pusher: Signer{UserID: "usr_matt", Username: "matt", PublicKey: ana.signer.PublicKey, Member: true, Usable: true}, KnownPacks: allPacks}, ErrBadSignature},
		"revoked device":          {Check{Update: signed, Pusher: revoked, KnownPacks: allPacks}, ErrDeviceRefused},
		"not a member":            {Check{Update: signed, Pusher: outsider, KnownPacks: allPacks}, ErrNotMember},
		"replayed first update":   {Check{Update: signed, Pusher: matt.signer, Branch: BranchState{Exists: true, OwnerUserID: "usr_matt", Seq: 1, HeadHash: signed.Hash()}, KnownPacks: allPacks}, ErrStale},
		"unknown pack":            {Check{Update: matt.sign(Update{ProjectID: "prj_a", Branch: "matt/login", Seq: 1, Target: target(), Packs: [][]byte{make([]byte, 32)}}), Pusher: matt.signer, KnownPacks: func([]byte) bool { return false }}, ErrUnknownPack},
	}
	for name, tc := range cases {
		if err := tc.check.Decide(); !errors.Is(err, tc.want) {
			t.Errorf("%s: got %v, want %v", name, err, tc.want)
		}
	}
}

func TestSequenceChains(t *testing.T) {
	matt := newDevice(1, "usr_matt", "matt")
	first := matt.sign(firstUpdate("matt/login"))
	next := matt.sign(Update{ProjectID: "prj_a", Branch: "matt/login", Seq: 2, Prev: first.Hash(), Target: target()})
	state := BranchState{Exists: true, OwnerUserID: "usr_matt", Seq: 1, HeadHash: first.Hash()}
	if err := (Check{Update: next, Pusher: matt.signer, Branch: state, KnownPacks: allPacks}).Decide(); err != nil {
		t.Fatal(err)
	}
	wrongPrev := matt.sign(Update{ProjectID: "prj_a", Branch: "matt/login", Seq: 2, Prev: make([]byte, 32), Target: target()})
	if err := (Check{Update: wrongPrev, Pusher: matt.signer, Branch: state, KnownPacks: allPacks}).Decide(); !errors.Is(err, ErrStale) {
		t.Fatalf("got %v", err)
	}
}

func TestMainNeedsApprovals(t *testing.T) {
	mod := newDevice(1, "usr_mod", "mod")
	mod.signer.CanMerge = true
	ana := newDevice(2, "usr_ana", "ana")
	rev := newDevice(3, "usr_rev", "rev")
	rev.signer.CanReview = true
	sourceHash := bytes.Repeat([]byte{9}, 32)
	merge := Update{ProjectID: "prj_a", Branch: "main", Seq: 1, Target: target(), SourceBranch: "ana/b1", SourceHash: sourceHash}
	source := BranchState{Exists: true, OwnerUserID: "usr_ana", Seq: 3, HeadHash: sourceHash}
	approvers := map[string]Signer{SignerKey("usr_rev", rev.id): rev.signer, SignerKey("usr_ana", ana.id): ana.signer}
	rules := Rules{ApprovalsRequired: 1}

	none := mod.sign(merge)
	if err := (Check{Update: none, Pusher: mod.signer, Source: source, Rules: rules, Approvers: approvers, KnownPacks: allPacks}).Decide(); !errors.Is(err, ErrApprovals) {
		t.Fatalf("no approvals: %v", err)
	}
	selfApproved := merge
	selfApproved.Approvals = []Approval{ana.approve(merge)}
	if err := (Check{Update: mod.sign(selfApproved), Pusher: mod.signer, Source: source, Rules: rules, Approvers: approvers, KnownPacks: allPacks}).Decide(); !errors.Is(err, ErrApprovals) {
		t.Fatalf("source owner approving own work: %v", err)
	}
	approved := merge
	approved.Approvals = []Approval{rev.approve(merge)}
	if err := (Check{Update: mod.sign(approved), Pusher: mod.signer, Source: source, Rules: rules, Approvers: approvers, KnownPacks: allPacks}).Decide(); err != nil {
		t.Fatalf("approved merge: %v", err)
	}
	moved := source
	moved.HeadHash = bytes.Repeat([]byte{8}, 32)
	if err := (Check{Update: mod.sign(approved), Pusher: mod.signer, Source: moved, Rules: rules, Approvers: approvers, KnownPacks: allPacks}).Decide(); !errors.Is(err, ErrSourceStale) {
		t.Fatalf("source moved after approval: %v", err)
	}
}

func TestBranchNames(t *testing.T) {
	for _, ok := range []string{"main", "matt/login", "matt/b2/fix-1", "ana_b/v1.2"} {
		if !ValidBranchName(ok) {
			t.Errorf("%q refused", ok)
		}
	}
	for _, bad := range []string{"", "matt", "matt/", "Matt/x", "ma/x", "matt/../x", "matt/.hidden", "matt/x.lock", "matt//x", "matt/x y", "matt/x\x00", "matt/-x"} {
		if ValidBranchName(bad) {
			t.Errorf("%q accepted", bad)
		}
	}
}

func target() []byte { return append([]byte(RefMagic), make([]byte, 40)...) }
