package api

import (
	"net/http"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/misty-org/misty-server/internal/platform/db"
)

const maxMemoryChangesBytes = 1 << 20

// spaces narrows memory to the Spaces a Bot's run may read. A person reads all of theirs.
func (c memoryCaller) spaces() []string {
	if !c.IsBot {
		return nil
	}
	return append([]string{}, c.AllowedSpaceIDs...)
}

func answerMemory(w http.ResponseWriter, value any, err error) {
	if err != nil {
		writeMemoryFileError(w, err, value)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	if value == nil {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	writeJSON(w, http.StatusOK, value)
}

func MemoryGraph(database *db.Database) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if userID, ok := requireHumanOwner(w, r, database); ok {
			graph, err := database.MemoryGraph(r.Context(), userID, chi.URLParam(r, "spaceID"))
			answerMemory(w, graph, err)
		}
	}
}

func PermissionDocuments(database *db.Database) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		caller, ok := authenticateMemoryCaller(w, r, database)
		if !ok {
			return
		}
		spaceID := chi.URLParam(r, "spaceID")
		if !caller.allowsSpace(spaceID) {
			writeJSON(w, http.StatusForbidden, map[string]string{"code": "bot_space_forbidden"})
			return
		}
		documents, err := database.PermissionDocuments(r.Context(), caller.UserID, spaceID)
		answerMemory(w, map[string]any{"documents": documents}, err)
	}
}

func SetMemoryPlace(database *db.Database) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, ok := requireHumanOwner(w, r, database)
		if !ok {
			return
		}
		var in struct {
			Kind     string `json:"kind"`
			PlaceID  string `json:"place_id"`
			Remember bool   `json:"remember"`
		}
		if decodeJSON(w, r, &in) != nil {
			return
		}
		answerMemory(w, nil, database.SetMemoryPlace(r.Context(), userID, chi.URLParam(r, "spaceID"), in.Kind, in.PlaceID, in.Remember))
	}
}

func GetMemoryFact(database *db.Database) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if caller, ok := authenticateMemoryCaller(w, r, database); ok {
			fact, err := database.MemoryFact(r.Context(), caller.UserID, caller.spaces(), chi.URLParam(r, "factID"))
			answerMemory(w, fact, err)
		}
	}
}

// RememberFact keeps what someone asked an agent to remember. Outside marks something that came from the web.
func RememberFact(database *db.Database) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		caller, ok := authenticateMemoryCaller(w, r, database)
		if !ok {
			return
		}
		var in struct {
			Statement  string             `json:"statement"`
			About      []db.MemorySubject `json:"about"`
			SessionID  string             `json:"session_id"`
			ReplacesID string             `json:"replaces_id"`
			Outside    bool               `json:"outside"`
		}
		if decodeJSON(w, r, &in) != nil {
			return
		}
		fact := db.NewMemoryFact{Statement: in.Statement, About: in.About, ReplacesID: in.ReplacesID, Origin: "agent", NeedsLook: in.Outside}
		if in.Outside {
			fact.Origin = "website"
		}
		if caller.JobID != "" {
			fact.Sources = []db.MemorySource{{Kind: "job", PlaceID: caller.JobID, HappenedAt: time.Now().UTC()}}
		} else if in.SessionID != "" {
			fact.Sources = []db.MemorySource{{Kind: "chat", PlaceID: in.SessionID, HappenedAt: time.Now().UTC()}}
		}
		kept, err := database.RememberFact(r.Context(), caller.UserID, fact)
		answerMemory(w, kept, err)
	}
}

func UpdateMemoryFact(database *db.Database) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, ok := requireHumanOwner(w, r, database)
		if !ok {
			return
		}
		var patch db.MemoryFactPatch
		if decodeJSON(w, r, &patch) != nil {
			return
		}
		fact, err := database.UpdateMemoryFact(r.Context(), userID, chi.URLParam(r, "factID"), patch)
		answerMemory(w, fact, err)
	}
}

func ForgetMemoryFact(database *db.Database) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if caller, ok := authenticateMemoryCaller(w, r, database); ok {
			answerMemory(w, nil, database.ForgetMemoryFact(r.Context(), caller.UserID, chi.URLParam(r, "factID"), true))
		}
	}
}

func RestoreMemoryFact(database *db.Database) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if userID, ok := requireHumanOwner(w, r, database); ok {
			answerMemory(w, nil, database.ForgetMemoryFact(r.Context(), userID, chi.URLParam(r, "factID"), false))
		}
	}
}

func ForgetMemoryEvent(database *db.Database, forget bool) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if userID, ok := requireHumanOwner(w, r, database); ok {
			answerMemory(w, nil, database.ForgetMemoryEvent(r.Context(), userID, chi.URLParam(r, "eventID"), forget))
		}
	}
}

func GetMemoryEvent(database *db.Database) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if caller, ok := authenticateMemoryCaller(w, r, database); ok {
			event, err := database.MemoryEvent(r.Context(), caller.UserID, chi.URLParam(r, "eventID"))
			answerMemory(w, event, err)
		}
	}
}

func OfferHowTo(database *db.Database) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		caller, ok := authenticateMemoryCaller(w, r, database)
		if !ok {
			return
		}
		var in struct {
			Title   string `json:"title"`
			Content string `json:"content"`
			Reason  string `json:"reason"`
		}
		if decodeJSON(w, r, &in) != nil {
			return
		}
		answerMemory(w, nil, database.OfferHowTo(r.Context(), caller.UserID, in.Title, in.Content, in.Reason))
	}
}

type memoryAsk struct {
	SessionID string `json:"session_id"`
	Asked     string `json:"asked"`
	Limit     int    `json:"limit"`
	// SpaceIDs narrows a computer's own question to the Spaces of the Bot it starts.
	SpaceIDs *[]string `json:"space_ids"`
}

func (c memoryCaller) memorySpaces(in memoryAsk) []string {
	if c.IsBot || in.SpaceIDs == nil {
		return c.spaces()
	}
	return append([]string{}, *in.SpaceIDs...)
}

func (c memoryCaller) memorySession(in memoryAsk) string {
	if c.IsBot {
		return c.JobID
	}
	return in.SessionID
}

func RecallMemory(database *db.Database) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		caller, ok := authenticateMemoryCaller(w, r, database)
		if !ok {
			return
		}
		var in memoryAsk
		if decodeJSON(w, r, &in) != nil {
			return
		}
		if strings.TrimSpace(in.Asked) == "" {
			writeMemoryFileError(w, db.ErrMemoryInvalid, nil)
			return
		}
		hits, err := database.RecallMemory(r.Context(), caller.UserID, caller.memorySpaces(in), caller.memorySession(in), in.Asked, in.Limit)
		answerMemory(w, map[string]any{"hits": hits}, err)
	}
}

func MemoryBrief(database *db.Database) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		caller, ok := authenticateMemoryCaller(w, r, database)
		if !ok {
			return
		}
		var in memoryAsk
		if decodeJSON(w, r, &in) != nil {
			return
		}
		brief, err := database.MemoryBrief(r.Context(), caller.UserID, caller.memorySpaces(in), caller.memorySession(in), in.Asked)
		answerMemory(w, brief, err)
	}
}

func GetMemoryRefresh(database *db.Database) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if userID, ok := requireHumanOwner(w, r, database); ok {
			refresh, err := database.MemoryRefresh(r.Context(), userID)
			answerMemory(w, refresh, err)
		}
	}
}

// UpdateMemoryRefresh saves the choice and wakes the chosen computer, so "Refresh now" doesn't wait for its clock.
func UpdateMemoryRefresh(database *db.Database, realtime *RealtimeService) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, ok := requireHumanOwner(w, r, database)
		if !ok {
			return
		}
		var patch db.MemoryRefreshPatch
		if decodeJSON(w, r, &patch) != nil {
			return
		}
		refresh, err := database.UpdateMemoryRefresh(r.Context(), userID, patch)
		if err == nil && refresh.DeviceID != "" {
			if found, err := database.HostControlTarget(r.Context(), userID, refresh.DeviceID); err == nil && found.Known {
				realtime.wakeHost(found)
			}
		}
		answerMemory(w, refresh, err)
	}
}

func StartMemoryRefresh(database *db.Database) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, ok := requireHumanOwner(w, r, database)
		if !ok {
			return
		}
		var in struct {
			DeviceID string `json:"device_id"`
		}
		if decodeJSON(w, r, &in) != nil {
			return
		}
		start, err := database.StartMemoryRefresh(r.Context(), userID, in.DeviceID)
		answerMemory(w, start, err)
	}
}

func SaveMemoryChanges(database *db.Database) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, ok := requireHumanOwner(w, r, database)
		if !ok {
			return
		}
		var in db.MemoryChanges
		if decodeJSONUpTo(w, r, &in, maxMemoryChangesBytes) != nil {
			return
		}
		learned, err := database.SaveMemoryChanges(r.Context(), userID, in)
		answerMemory(w, map[string]any{"learned": learned}, err)
	}
}

func FinishMemoryRefresh(database *db.Database) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, ok := requireHumanOwner(w, r, database)
		if !ok {
			return
		}
		var in struct {
			DeviceID string `json:"device_id"`
			Failed   bool   `json:"failed"`
			Learned  int    `json:"learned"`
			Tokens   int    `json:"tokens"`
		}
		if decodeJSON(w, r, &in) != nil {
			return
		}
		refresh, err := database.FinishMemoryRefresh(r.Context(), userID, in.DeviceID, in.Failed, in.Learned, in.Tokens)
		answerMemory(w, refresh, err)
	}
}

func AnswerMemoryOffer(database *db.Database) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, ok := requireHumanOwner(w, r, database)
		if !ok {
			return
		}
		var in struct {
			Keep    bool   `json:"keep"`
			SpaceID string `json:"space_id"`
		}
		if decodeJSON(w, r, &in) != nil {
			return
		}
		file, err := database.AnswerMemoryOffer(r.Context(), userID, chi.URLParam(r, "offerID"), in.SpaceID, in.Keep)
		answerMemory(w, map[string]any{"file": file}, err)
	}
}
