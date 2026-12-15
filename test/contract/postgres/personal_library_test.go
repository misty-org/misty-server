package db

import (
	"database/sql"
	"errors"
	"testing"

	. "github.com/misty-org/misty-server/internal/platform/db"
)

func personalInput(id string, version int64, body string) PersonalArtifactInput {
	return PersonalArtifactInput{ID: id, Name: "Poster.md", MIME: "text/markdown", ObjectKey: NewArtifactObjectKey(), Version: version, SHA256: artifactDigest(body), Size: int64(len(body))}
}

func TestPersonalLibraryNoSpaceNeeded(t *testing.T) {
	f := newArtifactsFixture(t, "personal-only")
	actor := f.stranger.ID
	in := personalInput(newArtifactID(), 1, "maya")
	a, err := f.database.SavePersonalArtifact(f.ctx, actor, in)
	if err != nil || a.SpaceID != "" || a.CreatedBy != actor || a.BlobKey != in.ObjectKey {
		t.Fatalf("create %+v %v", a, err)
	}
	if err := f.database.SpaceTx(f.ctx, func(tx *sql.Tx) error {
		var spaces, domains int
		if err := tx.QueryRowContext(f.ctx, `SELECT (SELECT count(*) FROM space_members WHERE user_id=$1),
   (SELECT count(*) FROM security_domains WHERE owner_user_id=$1 AND kind='personal')`, actor).Scan(&spaces, &domains); err != nil {
			return err
		}
		if spaces != 0 || domains != 1 {
			t.Fatalf("spaces %d domains %d", spaces, domains)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{f.owner.ID, f.crew.ID} {
		if _, _, err := f.database.PersonalArtifactContent(f.ctx, id, a.ID, 0); !errors.Is(err, ErrArtifactNotFound) {
			t.Fatal(err)
		}
		if _, err := f.database.DeletePersonalArtifact(f.ctx, id, a.ID, 1); !errors.Is(err, ErrArtifactNotFound) {
			t.Fatal(err)
		}
		if page, err := f.database.PersonalArtifacts(f.ctx, id, "Poster", ""); err != nil || len(page.Artifacts) != 0 {
			t.Fatal(page, err)
		}
	}
	in.ObjectKey = NewArtifactObjectKey()
	retry, err := f.database.SavePersonalArtifact(f.ctx, actor, in)
	if err != nil || retry.BlobKey != a.BlobKey || retry.CurrentVersion != 1 {
		t.Fatal(retry, err)
	}
	if _, err := f.database.SavePersonalArtifact(f.ctx, actor, personalInput(a.ID, 1, "wrong")); err == nil {
		t.Fatal("overwritten")
	}
	if _, err := f.database.SavePersonalArtifact(f.ctx, actor, personalInput(a.ID, 2, "changed")); err != nil {
		t.Fatal(err)
	}
	if _, v, err := f.database.PersonalArtifactContent(f.ctx, actor, a.ID, 1); err != nil || v.SHA256 != a.SHA256 {
		t.Fatal(v, err)
	}
	if _, err := f.database.DeletePersonalArtifact(f.ctx, actor, a.ID, 1); err == nil {
		t.Fatal("stale delete")
	}
	if keys, err := f.database.RetireArtifactBlobs(f.ctx, []string{a.BlobKey}); err != nil || len(keys) != 0 {
		t.Fatal(keys, err)
	}
	keys, err := f.database.DeletePersonalArtifact(f.ctx, actor, a.ID, 2)
	if err != nil || len(keys) != 2 {
		t.Fatal(keys, err)
	}
	if keys, err := f.database.RetireArtifactBlobs(f.ctx, keys); err != nil || len(keys) != 2 {
		t.Fatal(keys, err)
	}
}
