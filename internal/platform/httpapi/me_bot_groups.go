package api

import (
	"net/http"
	"slices"
	"strconv"

	"github.com/go-chi/chi/v5"
	"github.com/misty-org/misty-server/internal/platform/db"
)

func ListBotGroups(database *db.Database) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, rp, ok := authenticatedUserOrRunPass(w, r, database)
		if !ok {
			return
		}
		includeArchived := r.URL.Query().Get("include_archived") == "true" || r.URL.Query().Get("include_archived") == "1"
		groups, err := database.ListBotGroups(r.Context(), userID, includeArchived)
		if err != nil {
			writeBotError(w, err, nil)
			return
		}
		groups = slices.DeleteFunc(groups, func(group db.OwnerBotGroup) bool { return !rp.allowsGroup(&group) })
		w.Header().Set("Cache-Control", "no-store")
		writeJSON(w, http.StatusOK, map[string]any{"groups": groups})
	}
}

func CreateBotGroup(database *db.Database) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, rp, ok := authenticatedUserOrRunPass(w, r, database)
		if !ok {
			return
		}
		var body struct {
			ID     string   `json:"id"`
			Name   string   `json:"name"`
			BotIDs []string `json:"bot_ids"`
		}
		if decodeJSON(w, r, &body) != nil {
			return
		}
		if !rp.allowsGroup(&db.OwnerBotGroup{BotIDs: body.BotIDs}) {
			writeBotError(w, db.ErrOwnerSyncInvalid, nil)
			return
		}
		group, err := database.CreateBotGroup(r.Context(), userID, db.CreateBotGroupInput{
			ID: body.ID, Name: body.Name, BotIDs: body.BotIDs,
		})
		if err != nil {
			writeBotError(w, err, nil)
			return
		}
		writeJSON(w, http.StatusCreated, group)
	}
}

// allowsGroup keeps a Bot's run to the groups the Bot is in.
func (rp *RunPassContext) allowsGroup(group *db.OwnerBotGroup) bool {
	return rp == nil || rp.BotID == "" || slices.Contains(group.BotIDs, rp.BotID)
}

func botGroupFor(w http.ResponseWriter, r *http.Request, database *db.Database) (*db.OwnerBotGroup, bool) {
	userID, rp, ok := authenticatedUserOrRunPass(w, r, database)
	if !ok {
		return nil, false
	}
	group, err := database.GetBotGroup(r.Context(), userID, chi.URLParam(r, "groupID"))
	if err == nil && !rp.allowsGroup(group) {
		err = db.ErrOwnerSyncNotFound
	}
	if err != nil {
		writeBotError(w, err, nil)
		return nil, false
	}
	return group, true
}

func GetBotGroup(database *db.Database) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		group, ok := botGroupFor(w, r, database)
		if !ok {
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		writeJSON(w, http.StatusOK, group)
	}
}

func UpdateBotGroup(database *db.Database) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		current, ok := botGroupFor(w, r, database)
		if !ok {
			return
		}
		var body struct {
			Name             *string  `json:"name"`
			BotIDs           []string `json:"bot_ids"`
			Archived         *bool    `json:"archived"`
			ExpectedRevision int64    `json:"expected_revision"`
		}
		if decodeJSON(w, r, &body) != nil {
			return
		}
		group, err := database.UpdateBotGroup(r.Context(), current.OwnerUserID, current.ID, db.UpdateBotGroupInput{
			Name: body.Name, BotIDs: body.BotIDs, Archived: body.Archived, ExpectedRevision: body.ExpectedRevision,
		})
		if err != nil {
			writeBotError(w, err, group)
			return
		}
		writeJSON(w, http.StatusOK, group)
	}
}

func ArchiveBotGroup(database *db.Database) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		current, ok := botGroupFor(w, r, database)
		if !ok {
			return
		}
		var body struct {
			Archived         *bool `json:"archived"`
			ExpectedRevision int64 `json:"expected_revision"`
		}
		if decodeOptionalJSON(w, r, &body, maxJSONBodyBytes) != nil {
			return
		}
		archived := true
		if body.Archived != nil {
			archived = *body.Archived
		}
		group, err := database.UpdateBotGroup(r.Context(), current.OwnerUserID, current.ID, db.UpdateBotGroupInput{
			Archived: &archived, ExpectedRevision: body.ExpectedRevision,
		})
		if err != nil {
			writeBotError(w, err, group)
			return
		}
		writeJSON(w, http.StatusOK, group)
	}
}

func PostBotGroupMessage(database *db.Database) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, rp, ok := authenticatedUserOrRunPass(w, r, database)
		if !ok {
			return
		}
		var body struct {
			ID           string `json:"id"`
			SenderKind   string `json:"sender_kind"`
			SenderBotID  string `json:"sender_bot_id"`
			TargetBotID  string `json:"target_bot_id"`
			ExchangeID   string `json:"exchange_id"`
			Body         string `json:"body"`
			TaintPrivate bool   `json:"taint_private"`
			TaintOutside bool   `json:"taint_outside"`
		}
		if decodeJSONUpTo(w, r, &body, 80<<10) != nil {
			return
		}
		if rp != nil {
			body.SenderKind = "bot"
			body.SenderBotID = rp.BotID
		} else if body.SenderKind == "" {
			body.SenderKind = "owner"
		}
		msg, err := database.PostBotGroupMessage(r.Context(), userID, chi.URLParam(r, "groupID"), db.PostBotGroupMessageInput{
			ID: body.ID, SenderKind: body.SenderKind, SenderBotID: body.SenderBotID,
			TargetBotID: body.TargetBotID, ExchangeID: body.ExchangeID, Body: body.Body,
			TaintPrivate: body.TaintPrivate, TaintOutside: body.TaintOutside,
		})
		if err != nil {
			writeBotError(w, err, nil)
			return
		}
		writeJSON(w, http.StatusCreated, msg)
	}
}

func ListBotGroupMessages(database *db.Database) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		group, ok := botGroupFor(w, r, database)
		if !ok {
			return
		}
		limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
		msgs, err := database.ListBotGroupMessages(r.Context(), group.OwnerUserID, group.ID, limit)
		if err != nil {
			writeBotError(w, err, nil)
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		writeJSON(w, http.StatusOK, map[string]any{"messages": msgs})
	}
}
