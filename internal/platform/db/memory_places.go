package db

import (
	"cmp"
	"context"
	"database/sql"
	"errors"
	"slices"
	"strings"

	"github.com/lib/pq"
	"github.com/misty-org/misty-server/internal/agentrules"
)

// MemoryPlace is somewhere everyone in a Space can open, so agents may learn from it while Remember is on.
type MemoryPlace struct {
	Kind      string `json:"kind"`
	ID        string `json:"id"`
	Name      string `json:"name"`
	Remember  bool   `json:"remember"`
	CanChange bool   `json:"can_change"`
	parentID  string
	group     bool
}

// learning is what may be remembered from one page. The words name nothing that is private.
type learning struct{ page, kind, shared, own, never string }

var memoryPages = []learning{
	{agentrules.Social, "channel", "Channels that everyone in the Space can open", "", "Private channels, direct messages and groups"},
	{agentrules.Tasks, "team", "Tasks and comments in open teams", "", "Private teams"},
	{agentrules.Library, "page", "Shared notebooks and pages", "", "Anything marked Private"},
	{agentrules.Work, "workspace", "", "", "Shared chats, code and files"},
	{agentrules.MyWork, "", "", "What you and your agents say in chats", "Code and files"},
	{agentrules.Bots, "", "", "What each job reported", "Pages a Bot is signed in to"},
	{agentrules.Calendar, "", "", "", "All of it"},
}

func learningFrom(page string) learning {
	at := slices.IndexFunc(memoryPages, func(l learning) bool { return l.page == page })
	if at < 0 {
		return learning{page: page}
	}
	return memoryPages[at]
}

// switches are the places of a page that have a switch of their own. A page follows its notebook, so it has none.
func (l learning) switches(places []MemoryPlace) []MemoryPlace {
	own := []MemoryPlace{}
	for _, place := range places {
		if l.kind != "" && place.Kind == l.kind && place.parentID == "" {
			own = append(own, place)
		}
	}
	return own
}

func (l learning) words(places []MemoryPlace) []string {
	off := []string{}
	if l.shared != "" {
		for _, place := range l.switches(places) {
			if !place.Remember {
				off = append(off, place.Name)
			}
		}
	}
	lines := []string{}
	for _, line := range []struct{ name, text string }{
		{"Shared memory may use", l.shared}, {"Your own memory may use", l.own},
		{"Never remembered", l.never}, {"Turned off by people", strings.Join(off, ", ")},
	} {
		if line.text != "" {
			lines = append(lines, line.name+": "+line.text)
		}
	}
	return lines
}

// memoryDocument tells a model what it may learn from: a Space's own places, or with no Space what is only the person's.
func memoryDocument(spaceName string, places []MemoryPlace) string {
	texts := []string{}
	for _, page := range memoryPages {
		if (spaceName != "" && page.shared != "") || (spaceName == "" && page.own != "") {
			texts = append(texts, strings.Join(append([]string{agentrules.PageIn(page.page, spaceName)}, page.words(places)...), "\n"))
		}
	}
	return strings.Join(texts, "\n\n")
}

func memoryPlacesTx(ctx context.Context, tx *sql.Tx, spaceID string) ([]MemoryPlace, error) {
	rows, err := tx.QueryContext(ctx, `SELECT kind,place_id,parent_id,name,is_group,remember
		FROM misty_memory_places(ARRAY[$1]::text[]) ORDER BY lower(name),place_id`, spaceID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []MemoryPlace{}
	for rows.Next() {
		var place MemoryPlace
		if err := rows.Scan(&place.Kind, &place.ID, &place.parentID, &place.Name, &place.group, &place.Remember); err != nil {
			return nil, err
		}
		out = append(out, place)
	}
	return out, rows.Err()
}

// controlsMemoryPlaceTx holds for whoever controls who can open a place: a channel's manager, a team's admin, or the
// person who made a page. The Space's owner controls channels and teams.
func controlsMemoryPlaceTx(ctx context.Context, tx *sql.Tx, access *memberAccess, spaceID, kind, placeID string) (bool, error) {
	switch kind {
	case "channel":
		permissions, _, err := channelPermissionsForTx(ctx, tx, access, access.userID, spaceID, placeID)
		if err != nil {
			return false, err
		}
		return permissions.Has(PermissionChannelsManage), nil
	case "team":
		err := requireTeamAdminTx(ctx, tx, placeID, access.userID)
		if errors.Is(err, ErrSpaceForbidden) {
			return false, nil
		}
		return err == nil, err
	case "workspace":
		return false, nil
	default:
		var maker string
		err := tx.QueryRowContext(ctx, `SELECT created_by FROM space_artifacts WHERE id=$1 AND space_id=$2`, placeID, spaceID).Scan(&maker)
		return maker == access.userID, err
	}
}

// SetMemoryPlace turns "Agents can remember this" on or off. Turned off, what was learned there is gone from memory at
// once, because a fact only shows while its places are open to it.
func (db *Database) SetMemoryPlace(ctx context.Context, userID, spaceID, kind, placeID string, remember bool) error {
	return db.SpaceTx(ctx, func(tx *sql.Tx) error {
		access, err := memberAccessTx(ctx, tx, spaceID, userID)
		if err != nil {
			return err
		}
		places, err := memoryPlacesTx(ctx, tx, spaceID)
		if err != nil {
			return err
		}
		if !slices.ContainsFunc(places, func(place MemoryPlace) bool {
			return place.Kind == kind && place.Kind != "workspace" && place.ID == placeID && place.parentID == ""
		}) {
			return ErrSpaceNotFound
		}
		controls, err := controlsMemoryPlaceTx(ctx, tx, access, spaceID, kind, placeID)
		if err != nil {
			return err
		}
		if !controls {
			return ErrSpaceForbidden
		}
		if remember {
			_, err = tx.ExecContext(ctx, `DELETE FROM memory_exclusions WHERE kind=$1 AND place_id=$2`, kind, placeID)
		} else {
			_, err = tx.ExecContext(ctx, `INSERT INTO memory_exclusions(kind,place_id,space_id,set_by_user_id) VALUES($1,$2,$3,$4)
				ON CONFLICT DO NOTHING`, kind, placeID, spaceID, userID)
		}
		return cmp.Or(err, tellMemorySpaceTx(ctx, tx, spaceID))
	})
}

// AccountTopicMemory says that what someone's agents remember changed. It carries nothing of it.
const AccountTopicMemory = "memory"

func tellMemoryTx(ctx context.Context, tx *sql.Tx, userID string) error {
	return notifyAccountEventTx(ctx, tx, AccountEvent{UserID: userID, Topic: AccountTopicMemory})
}

func tellMemorySpaceTx(ctx context.Context, tx *sql.Tx, spaceID string) error {
	members, err := idsTx(ctx, tx, `SELECT user_id FROM space_members WHERE space_id=$1`, spaceID)
	if err != nil {
		return err
	}
	for _, member := range members {
		if err := tellMemoryTx(ctx, tx, member); err != nil {
			return err
		}
	}
	return nil
}

func textArray(values []string) any {
	if values == nil {
		return nil
	}
	return pq.Array(values)
}
