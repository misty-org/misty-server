package main

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/google/uuid"

	"github.com/misty-org/misty-server/internal/platform/db"
	"github.com/misty-org/misty-server/internal/platform/security"
	"github.com/misty-org/misty-server/internal/spaces"
)

const fixtureThumbprint = "AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA"

type fixture struct {
	database *db.Database
	signer   *security.SessionSigner
}

type handler func(ctx context.Context, body json.RawMessage) (any, error)

func main() {
	addr := flag.String("addr", "127.0.0.1:0", "where to listen")
	flag.Parse()
	database := &db.Database{}
	if err := database.Start(); err != nil {
		log.Fatal(err)
	}
	defer database.Stop()
	signer, err := security.SessionSignerFromEnv()
	if err != nil {
		log.Fatal(err)
	}
	f := &fixture{database: database, signer: signer}
	mux := http.NewServeMux()
	for path, h := range map[string]handler{
		"/users":               f.user,
		"/spaces":              f.space,
		"/spaces/delete":       f.deleteSpace,
		"/members/remove":      f.removeMember,
		"/files":               f.file,
		"/projects/remove":     f.removeProjectMember,
		"/tokens/person":       f.personToken,
		"/tokens/integration":  f.integrationToken,
		"/integrations":        f.integration,
		"/integrations/rename": f.renameIntegration,
		"/signals/session":     f.sessionEnded,
		"/signals/integration": f.integrationEnded,
	} {
		mux.Handle(path, serve(h))
	}
	listener, err := net.Listen("tcp", *addr)
	if err != nil {
		log.Fatal(err)
	}
	server := &http.Server{Handler: mux, ReadHeaderTimeout: 10 * time.Second}
	go func() {
		signals := make(chan os.Signal, 1)
		signal.Notify(signals, syscall.SIGINT, syscall.SIGTERM)
		<-signals
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = server.Shutdown(ctx)
	}()
	fmt.Printf("fixture listening on %s\n", listener.Addr().String())
	if err := server.Serve(listener); err != nil && !errors.Is(err, http.ErrServerClosed) {
		log.Fatal(err)
	}
}

func serve(h handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body json.RawMessage
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		out, err := h(r.Context(), body)
		w.Header().Set("Content-Type", "application/json")
		if err != nil {
			w.WriteHeader(http.StatusUnprocessableEntity)
			_ = json.NewEncoder(w).Encode(map[string]string{"error": err.Error()})
			return
		}
		_ = json.NewEncoder(w).Encode(out)
	})
}

func read[T any](body json.RawMessage) (T, error) {
	var value T
	err := json.Unmarshal(body, &value)
	return value, err
}

func randomHex(n int) string {
	raw := make([]byte, n)
	_, _ = rand.Read(raw)
	return hex.EncodeToString(raw)
}

func (f *fixture) user(_ context.Context, body json.RawMessage) (any, error) {
	in, err := read[struct {
		Username string `json:"username"`
	}](body)
	if err != nil {
		return nil, err
	}
	user, err := f.database.CreateUserWithUsername(in.Username, in.Username+"@collab.test", "collab-runtime-"+randomHex(8))
	if err != nil {
		return nil, err
	}
	return map[string]string{"id": user.ID, "username": in.Username}, nil
}

func (f *fixture) space(ctx context.Context, body json.RawMessage) (any, error) {
	in, err := read[struct {
		Owner   string   `json:"owner"`
		Members []string `json:"members"`
		Name    string   `json:"name"`
	}](body)
	if err != nil {
		return nil, err
	}
	space, err := f.database.TestingCreateSpace(ctx, in.Owner, in.Name)
	if err != nil {
		return nil, err
	}
	projectName := "Work"
	project, err := f.database.CreateSpaceProject(ctx, in.Owner, space.ID, db.SpaceProjectInput{Name: &projectName})
	if err != nil {
		return nil, err
	}
	for _, member := range in.Members {
		user, err := f.database.GetUserByID(member)
		if err != nil {
			return nil, err
		}
		invite, err := f.database.TestingInviteToSpace(ctx, in.Owner, space.ID, user.Email)
		if err != nil {
			return nil, err
		}
		if _, err := f.database.RespondToSpaceInvite(ctx, member, invite.ID, true); err != nil {
			return nil, err
		}
		if _, err := f.database.AddProjectMember(ctx, in.Owner, space.ID, project.ID, member, db.ProjectRoleMember); err != nil {
			return nil, err
		}
	}
	return map[string]string{"id": space.ID, "name": space.Name, "project": project.ID}, nil
}

func (f *fixture) deleteSpace(ctx context.Context, body json.RawMessage) (any, error) {
	in, err := read[struct {
		Owner string `json:"owner"`
		Space string `json:"space"`
		Name  string `json:"name"`
	}](body)
	if err != nil {
		return nil, err
	}
	return map[string]bool{"ok": true}, f.database.DeleteSpace(ctx, in.Owner, in.Space, in.Name)
}

func (f *fixture) removeMember(ctx context.Context, body json.RawMessage) (any, error) {
	in, err := read[struct {
		Owner  string `json:"owner"`
		Space  string `json:"space"`
		Member string `json:"member"`
	}](body)
	if err != nil {
		return nil, err
	}
	return map[string]bool{"ok": true}, f.database.RemoveSpaceMember(ctx, in.Owner, in.Space, in.Member)
}

func (f *fixture) file(ctx context.Context, body json.RawMessage) (any, error) {
	in, err := read[struct {
		User    string `json:"user"`
		Space   string `json:"space"`
		Project string `json:"project"`
	}](body)
	if err != nil {
		return nil, err
	}
	content := []byte("words " + randomHex(8))
	sum := sha256.Sum256(content)
	started, err := f.database.StartArtifactUpload(ctx, in.User, in.Space, hex.EncodeToString(sum[:]), int64(len(content)), time.Now().Add(time.Hour))
	if err != nil {
		return nil, err
	}
	if started.Upload.State != "ready" {
		if err := f.database.MarkArtifactUploadLanded(ctx, in.User, in.Space, started.Upload.ID); err != nil {
			return nil, err
		}
	}
	written, err := f.database.CreateArtifact(ctx, db.ArtifactCreateInput{UserID: in.User, SpaceID: in.Space, ProjectID: in.Project,
		ID: "art_" + uuid.NewString(), Name: "notes.md", MIME: "text/markdown", UploadID: started.Upload.ID})
	if err != nil {
		return nil, err
	}
	return map[string]string{"id": written.Artifact.ID}, nil
}

func (f *fixture) removeProjectMember(ctx context.Context, body json.RawMessage) (any, error) {
	in, err := read[struct {
		Owner   string `json:"owner"`
		Space   string `json:"space"`
		Project string `json:"project"`
		Member  string `json:"member"`
	}](body)
	if err != nil {
		return nil, err
	}
	return map[string]bool{"ok": true}, f.database.RemoveProjectMember(ctx, in.Owner, in.Space, in.Project, in.Member)
}

func (f *fixture) personToken(_ context.Context, body json.RawMessage) (any, error) {
	in, err := read[struct {
		User    string `json:"user"`
		Session string `json:"session"`
		TTL     int    `json:"ttl_seconds"`
	}](body)
	if err != nil {
		return nil, err
	}
	if in.Session == "" {
		in.Session = randomHex(16)
	}
	ttl := time.Duration(in.TTL) * time.Second
	if ttl <= 0 {
		ttl = time.Hour
	}
	holder, err := f.database.GetSessionUserID(security.HashToken(in.Session))
	if err != nil {
		return nil, err
	}
	if holder == "" {
		if err := f.database.CreateSession(security.HashToken(in.Session), in.User, fixtureThumbprint); err != nil {
			return nil, err
		}
	}
	token, err := f.signer.Mint(in.User, security.SessionPublicID(in.Session), "room", fixtureThumbprint, time.Now().Add(ttl))
	if err != nil {
		return nil, err
	}
	return map[string]string{"token": token, "session": in.Session, "public_session": security.SessionPublicID(in.Session)}, nil
}

func (f *fixture) integration(ctx context.Context, body json.RawMessage) (any, error) {
	in, err := read[struct {
		Owner     string   `json:"owner"`
		Space     string   `json:"space"`
		Name      string   `json:"name"`
		Access    []string `json:"access"`
		KeyPrefix string   `json:"key_prefix"`
	}](body)
	if err != nil {
		return nil, err
	}
	_, hash, err := spaces.NewIntegrationToken()
	if err != nil {
		return nil, err
	}
	created, err := f.database.CreateSpaceIntegration(ctx, in.Owner, in.Space, db.SpaceIntegrationInput{Name: in.Name,
		Avatar: json.RawMessage(`{"emoji":"🤖"}`), Access: in.Access, KeyPrefix: in.KeyPrefix}, hash)
	if err != nil {
		return nil, err
	}
	return created, nil
}

func (f *fixture) integrationToken(ctx context.Context, body json.RawMessage) (any, error) {
	in, err := read[struct {
		Owner string `json:"owner"`
		Space string `json:"space"`
		ID    string `json:"id"`
	}](body)
	if err != nil {
		return nil, err
	}
	listed, err := f.database.SpaceIntegrations(ctx, in.Owner, in.Space)
	if err != nil {
		return nil, err
	}
	for _, integration := range listed {
		if integration.ID != in.ID {
			continue
		}
		token, err := f.signer.MintIntegration(security.IntegrationClaims{Subject: integration.ID, SpaceID: in.Space,
			Access: integration.Access, KeyPrefix: integration.KeyPrefix, Name: integration.Name}, time.Now().Add(time.Hour))
		if err != nil {
			return nil, err
		}
		return map[string]string{"token": token, "name": integration.Name}, nil
	}
	return nil, errors.New("no such integration")
}

func (f *fixture) renameIntegration(ctx context.Context, body json.RawMessage) (any, error) {
	in, err := read[struct {
		Owner string `json:"owner"`
		Space string `json:"space"`
		ID    string `json:"id"`
		Name  string `json:"name"`
	}](body)
	if err != nil {
		return nil, err
	}
	return f.database.UpdateSpaceIntegration(ctx, in.Owner, in.Space, in.ID, db.SpaceIntegrationPatch{Name: &in.Name})
}

func (f *fixture) sessionEnded(ctx context.Context, body json.RawMessage) (any, error) {
	in, err := read[struct {
		Session string `json:"session"`
	}](body)
	if err != nil {
		return nil, err
	}
	return map[string]bool{"ok": true}, f.database.SignalCollabSessionEnded(ctx, security.SessionPublicID(in.Session))
}

func (f *fixture) integrationEnded(ctx context.Context, body json.RawMessage) (any, error) {
	in, err := read[struct {
		Owner string `json:"owner"`
		Space string `json:"space"`
		ID    string `json:"id"`
	}](body)
	if err != nil {
		return nil, err
	}
	return map[string]bool{"ok": true}, f.database.RemoveSpaceIntegration(ctx, in.Owner, in.Space, in.ID)
}
