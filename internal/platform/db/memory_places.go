package db

import (
	"cmp"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/lib/pq"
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

// PermissionDocument says what agents may remember from one page of a Space. It is written from the real switches each
// time it is read, and names nothing that is private.
type PermissionDocument struct {
	Page    string        `json:"page"`
	Version string        `json:"version"`
	Shared  string        `json:"shared"`
	Own     string        `json:"own"`
	Never   string        `json:"never"`
	Places  []MemoryPlace `json:"places"`
	// Text is the same document in plain words, for an agent to read first.
	Text string `json:"text"`
}

var memoryPages = []struct{ page, title, kind, shared, own, never string }{
	{"chats", "Chats", "channel", "Channels that everyone in the Space can open", "", "Private channels, direct messages and groups"},
	{"tasks", "Tasks", "team", "Tasks and comments in open teams", "", "Private teams"},
	{"library", "Library", "page", "Shared notebooks and pages", "", "Anything marked Private"},
	{"work", "Work", "", "", "What you and your agents say in chats", "Code and files"},
	{"bots", "Bots", "", "", "What each job reported", "Pages a Bot is signed in to"},
	{"calendar", "Calendar", "", "", "", "All of it"},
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

func permissionDocument(spaceName string, at int, places []MemoryPlace) PermissionDocument {
	page := memoryPages[at]
	doc := PermissionDocument{Page: page.page, Shared: page.shared, Own: page.own, Never: page.never, Places: []MemoryPlace{}}
	off := []string{}
	for _, place := range places {
		// A page follows its notebook, so only the notebook has a switch.
		if page.kind == "" || place.Kind != page.kind || place.parentID != "" {
			continue
		}
		doc.Places = append(doc.Places, place)
		if !place.Remember {
			off = append(off, place.Name)
		}
	}
	lines := []string{fmt.Sprintf("%s in %s", page.title, spaceName)}
	for _, line := range []struct{ name, text string }{
		{"Shared memory may use", page.shared}, {"Your own memory may use", page.own},
		{"Never", page.never}, {"Turned off by people", strings.Join(off, ", ")},
	} {
		if line.text != "" {
			lines = append(lines, line.name+": "+line.text)
		}
	}
	doc.Text = strings.Join(lines, "\n")
	sum := sha256.Sum256([]byte(doc.Text))
	doc.Version = hex.EncodeToString(sum[:4])
	return doc
}

func permissionDocumentsTx(ctx context.Context, tx *sql.Tx, spaceID string) ([]PermissionDocument, error) {
	var name string
	if err := tx.QueryRowContext(ctx, `SELECT name FROM spaces WHERE id=$1`, spaceID).Scan(&name); err != nil {
		return nil, err
	}
	places, err := memoryPlacesTx(ctx, tx, spaceID)
	if err != nil {
		return nil, err
	}
	docs := make([]PermissionDocument, len(memoryPages))
	for at := range memoryPages {
		docs[at] = permissionDocument(name, at, places)
	}
	return docs, nil
}

func (db *Database) PermissionDocuments(ctx context.Context, userID, spaceID string) ([]PermissionDocument, error) {
	var docs []PermissionDocument
	err := db.SpaceTx(ctx, func(tx *sql.Tx) error {
		access, err := memberAccessTx(ctx, tx, spaceID, userID)
		if err != nil {
			return err
		}
		if docs, err = permissionDocumentsTx(ctx, tx, spaceID); err != nil {
			return err
		}
		for _, doc := range docs {
			for at := range doc.Places {
				place := &doc.Places[at]
				if place.CanChange, err = controlsMemoryPlaceTx(ctx, tx, access, spaceID, place.Kind, place.ID); err != nil {
					return err
				}
			}
		}
		return nil
	})
	return docs, err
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
		if !slices.ContainsFunc(places, func(place MemoryPlace) bool { return place.Kind == kind && place.ID == placeID && place.parentID == "" }) {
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
