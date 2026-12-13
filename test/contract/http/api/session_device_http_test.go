package api

import (
	"net/http"
	"testing"

	"github.com/google/uuid"
)

func TestAForgedDeviceHeaderCannotActAsAnotherDevice(t *testing.T) {
	f := newArtifactFixture(t, "forged device")
	made := f.create(f.owner, f.base, "notes.md", "notes", nil)
	item := f.base + "/" + made.ID
	ownerElsewhere := newArtifactTestPerson(t, f.database, f.owner.id, "dev_"+uuid.NewString())

	writes := []struct {
		method, target string
		body           any
	}{
		{http.MethodPost, f.base + "/uploads", map[string]any{"sha256": artifactSHA([]byte("x")), "size": 1}},
		{http.MethodPatch, item, map[string]any{"name": "renamed.md"}},
		{http.MethodPost, item + "/versions/1/restore", nil},
		{http.MethodDelete, item + "/versions/1", nil},
		{http.MethodPost, item + "/versions/clear", nil},
		{http.MethodDelete, item, nil},
	}
	forgers := map[string]artifactTestPerson{
		"the owner naming their other computer": {id: f.owner.id, token: f.owner.token, device: ownerElsewhere.device},
		"the other computer naming the first":   {id: f.owner.id, token: ownerElsewhere.token, device: f.owner.device},
		"a member naming the owner's computer":  {id: f.member.id, token: f.member.token, device: f.owner.device},
		"the owner naming a computer of no one": {id: f.owner.id, token: f.owner.token, device: "dev_" + uuid.NewString()},
	}
	for name, forger := range forgers {
		for _, write := range writes {
			if code := artifactCode(t, f.call(forger, write.method, write.target, write.body), http.StatusForbidden); code != "device_mismatch" {
				t.Fatalf("%s: %s %s = %q", name, write.method, write.target, code)
			}
		}
	}
	if kept := f.read(f.owner, made.ID); kept.Name != "notes.md" || kept.VersionCount != 1 {
		t.Fatalf("a forged request changed the artifact: %+v", kept)
	}

	headerless := f.owner
	headerless.device = ""
	renamed := artifactJSON[artifactTestArtifact](t, f.call(headerless, http.MethodPatch, item, map[string]any{"name": "renamed.md"}), http.StatusOK)
	if renamed.Name != "renamed.md" {
		t.Fatalf("the session's own computer could not rename: %+v", renamed)
	}
	moved := artifactJSON[artifactTestArtifact](t, f.call(ownerElsewhere, http.MethodPatch, item, map[string]any{"name": "moved.md"}), http.StatusOK)
	if moved.Name != "moved.md" {
		t.Fatalf("the other computer could not act as itself: %+v", moved)
	}
}
