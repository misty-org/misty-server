package db

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/misty-org/misty-server/internal/agentrules"
	"github.com/misty-org/misty-server/internal/platform/security"
)

// AccountTopicPermissions says that one of the owner's own permits changed. Its ID is the page.
const AccountTopicPermissions = "permissions"

// PermissionsEvent tells everyone in a Space that one of its permits changed. Its entity is the page.
const PermissionsEvent = "permissions"

// PagePermit says what agents may do on one page and what they may remember from it. SpaceID is empty for the
// owner's own, which their device signs.
type PagePermit struct {
	Page             string          `json:"page"`
	SpaceID          string          `json:"space_id"`
	Version          string          `json:"version"`
	Revision         int64           `json:"revision"`
	CanEdit          bool            `json:"can_edit"`
	Rules            json.RawMessage `json:"rules"`
	UpdatedBy        string          `json:"updated_by"`
	UpdatedAt        *time.Time      `json:"updated_at,omitempty"`
	Signature        string          `json:"signature"`
	SignedByDeviceID string          `json:"signed_by_device_id"`
	Shared           string          `json:"shared"`
	Own              string          `json:"own"`
	Never            string          `json:"never"`
	Places           []MemoryPlace   `json:"places"`
	// Text is the same permit in plain words, for an agent to read first.
	Text string `json:"text"`
}

// savedRules are the rules someone saved, or Misty's defaults at revision 0.
type savedRules struct {
	agentrules.Rules
	raw       json.RawMessage
	revision  int64
	updatedBy string
	updatedAt *time.Time
	signature string
	signedBy  string
}

func readRules(page agentrules.Page, own bool, row *sql.Row) (savedRules, error) {
	var saved savedRules
	var raw []byte
	err := row.Scan(&raw, &saved.revision, &saved.updatedBy, &saved.updatedAt, &saved.signature, &saved.signedBy)
	if errors.Is(err, sql.ErrNoRows) {
		saved = savedRules{Rules: page.Defaults(own)}
		saved.raw, err = json.Marshal(saved.Rules)
		return saved, err
	}
	if err != nil {
		return saved, err
	}
	if saved.raw, err = security.CanonicalJSON(raw); err != nil {
		return saved, err
	}
	saved.Rules, err = page.Parse(saved.raw, own)
	return saved, err
}

func spaceRulesTx(ctx context.Context, tx *sql.Tx, spaceID string, page agentrules.Page) (savedRules, error) {
	return readRules(page, false, tx.QueryRowContext(ctx, `SELECT d.rules,d.revision,COALESCE(u.username,''),d.updated_at,'',''
		FROM permit_rules d LEFT JOIN users u ON u.id=d.updated_by WHERE d.space_id=$1 AND d.page=$2`, spaceID, page.ID))
}

// ownRulesTx reads the owner's own rules for a page as they last signed them. They hold on after the computer they were
// signed on is removed, because giving agents more than they say takes a new signature. What a removed computer had
// allowed beyond Misty's defaults doesn't count anymore, because that is the one someone may have lost.
func ownRulesTx(ctx context.Context, tx *sql.Tx, userID string, page agentrules.Page) (savedRules, error) {
	saved, err := readRules(page, true, tx.QueryRowContext(ctx, `SELECT d.rules,d.revision,'',d.updated_at,d.signature,d.signed_by_device_id
		FROM permit_rules d WHERE d.owner_user_id=$1 AND d.page=$2 AND d.signature<>''`, userID, page.ID))
	if err != nil || saved.revision == 0 {
		return saved, err
	}
	trusted, err := countedTx(ctx, tx, `SELECT count(*) FROM account_devices
		WHERE user_id=$1 AND device_id=$2 AND confirmed_at IS NOT NULL AND revoked_at IS NULL`, userID, saved.signedBy)
	if err != nil || trusted > 0 {
		return saved, err
	}
	kept := agentrules.Stricter(saved.Rules, page.Defaults(true))
	if !agentrules.Loosens(kept, saved.Rules) {
		return saved, nil
	}
	saved.Rules = kept
	if saved.raw, err = json.Marshal(kept); err == nil {
		saved.raw, err = security.CanonicalJSON(saved.raw)
	}
	return saved, err
}

// permitSpace is what the permits of one Space have in common. It is empty for the owner's own.
type permitSpace struct {
	id, name string
	places   []MemoryPlace
}

func permitSpaceTx(ctx context.Context, tx *sql.Tx, spaceID string) (permitSpace, error) {
	space := permitSpace{id: spaceID}
	if spaceID == "" {
		return space, nil
	}
	err := tx.QueryRowContext(ctx, `SELECT name FROM spaces WHERE id=$1`, spaceID).Scan(&space.name)
	if err == nil {
		space.places, err = memoryPlacesTx(ctx, tx, spaceID)
	}
	return space, err
}

func (s permitSpace) nameOf(key string) string {
	for _, place := range s.places {
		if agentrules.PlaceKey(place.Kind, place.ID) == key {
			return place.Name
		}
	}
	return ""
}

// readPermit is a permit with the rules behind it: the Space's when it has one, then the owner's own.
type readPermit struct {
	PagePermit
	rules []agentrules.Rules
}

func pagePermitTx(ctx context.Context, tx *sql.Tx, userID string, space permitSpace, page agentrules.Page) (readPermit, error) {
	own, err := ownRulesTx(ctx, tx, userID, page)
	if err != nil {
		return readPermit{}, err
	}
	shown, spaceRevision := own, int64(0)
	var spaceRules *agentrules.Rules
	rules := []agentrules.Rules{own.Rules}
	if space.id != "" {
		if shown, err = spaceRulesTx(ctx, tx, space.id, page); err != nil {
			return readPermit{}, err
		}
		spaceRules, spaceRevision = &shown.Rules, shown.revision
		rules = []agentrules.Rules{shown.Rules, own.Rules}
	}
	learn := learningFrom(page.ID)
	doc := PagePermit{
		Page: page.ID, SpaceID: space.id, Revision: shown.revision, Rules: shown.raw, UpdatedBy: shown.updatedBy, UpdatedAt: shown.updatedAt,
		Signature: shown.signature, SignedByDeviceID: shown.signedBy, Shared: learn.shared, Own: learn.own, Never: learn.never,
		Places: learn.switches(space.places),
	}
	lines := append(page.Words(space.name, spaceRules, own.Rules, space.nameOf), "")
	doc.Text = strings.TrimSpace(strings.Join(append(lines, learn.words(space.places)...), "\n"))
	sum := sha256.Sum256([]byte(doc.Text))
	doc.Version = fmt.Sprintf("%d.%d.%s", spaceRevision, own.revision, hex.EncodeToString(sum[:4]))
	return readPermit{PagePermit: doc, rules: rules}, nil
}

// PagePermits are a Space's permits, one for each page it has.
func (db *Database) PagePermits(ctx context.Context, userID, spaceID string) ([]PagePermit, error) {
	docs := []PagePermit{}
	err := db.SpaceTx(ctx, func(tx *sql.Tx) error {
		access, err := memberAccessTx(ctx, tx, spaceID, userID)
		if err != nil {
			return err
		}
		space, err := permitSpaceTx(ctx, tx, spaceID)
		if err != nil {
			return err
		}
		for _, page := range agentrules.Pages() {
			if !page.Space {
				continue
			}
			doc, err := shownPermitTx(ctx, tx, access, space, page)
			if err != nil {
				return err
			}
			docs = append(docs, *doc)
		}
		return nil
	})
	return docs, err
}

// shownPermitTx is a Space's permit the way one of its people sees it, with what they may change.
func shownPermitTx(ctx context.Context, tx *sql.Tx, access *memberAccess, space permitSpace, page agentrules.Page) (*PagePermit, error) {
	doc, err := pagePermitTx(ctx, tx, access.userID, space, page)
	if err != nil {
		return nil, err
	}
	doc.CanEdit = access.base.Has(PermissionAgentRulesManage)
	for at := range doc.Places {
		place := &doc.Places[at]
		if place.CanChange, err = controlsMemoryPlaceTx(ctx, tx, access, space.id, place.Kind, place.ID); err != nil {
			return nil, err
		}
	}
	return &doc.PagePermit, nil
}

// ChangePagePermit saves what a Space's agents may do on a page. The permit as it is now comes back with a
// conflict.
func (db *Database) ChangePagePermit(ctx context.Context, userID, spaceID, pageID string, revision int64, raw json.RawMessage) (*PagePermit, error) {
	page, known := agentrules.FindPage(pageID)
	if !known || !page.Space || revision < 0 {
		return nil, ErrOwnerSyncInvalid
	}
	rules, err := page.Parse(raw, false)
	if err != nil {
		return nil, ErrOwnerSyncInvalid
	}
	if raw, err = json.Marshal(rules); err != nil {
		return nil, err
	}
	var doc *PagePermit
	err = db.SpaceTx(ctx, func(tx *sql.Tx) error {
		access, err := memberAccessTx(ctx, tx, spaceID, userID)
		if err != nil {
			return err
		}
		if !access.base.Has(PermissionAgentRulesManage) {
			return ErrSpaceForbidden
		}
		before, err := spaceRulesTx(ctx, tx, spaceID, page)
		if err != nil {
			return err
		}
		query := `UPDATE permit_rules SET revision=revision+1,rules=$4,updated_by=$5,updated_at=now() WHERE space_id=$1 AND page=$2 AND revision=$3`
		if revision == 0 {
			query = `INSERT INTO permit_rules(space_id,page,revision,rules,updated_by) VALUES($1,$2,$3::bigint+1,$4,$5) ON CONFLICT DO NOTHING`
		}
		saved, err := tx.ExecContext(ctx, query, spaceID, page.ID, revision, string(raw), userID)
		if err != nil {
			return err
		}
		space, err := permitSpaceTx(ctx, tx, spaceID)
		if err != nil {
			return err
		}
		if doc, err = shownPermitTx(ctx, tx, access, space, page); err != nil {
			return err
		}
		changed, err := saved.RowsAffected()
		if err != nil {
			return err
		}
		if changed == 0 {
			return ErrOwnerSyncConflict
		}
		if _, err := recordPermitHistoryTx(ctx, tx, spaceID, page.ID, doc.Revision, raw, nil, summarizeRulesChange(before.Rules, rules), userID); err != nil {
			return err
		}
		_, err = recordSpaceEventTx(ctx, tx, spaceID, userID, PermissionsEvent, page.ID, map[string]any{"page": page.ID, "revision": doc.Revision})
		return err
	})
	return doc, err
}

// OwnPermits are the owner's own, one for every page.
func (db *Database) OwnPermits(ctx context.Context, userID string) ([]PagePermit, error) {
	return db.OwnPermitsForSpace(ctx, userID, "")
}

// OwnPermitsForSpace returns the owner's own permits, populating Space places when spaceID is given.
func (db *Database) OwnPermitsForSpace(ctx context.Context, userID, spaceID string) ([]PagePermit, error) {
	spaceID = strings.TrimSpace(spaceID)
	docs := []PagePermit{}
	err := db.serviceTx(ctx, func(tx *sql.Tx) error {
		var places []MemoryPlace
		if spaceID != "" {
			if _, err := memberAccessTx(ctx, tx, spaceID, userID); err != nil {
				return err
			}
			var err error
			if places, err = memoryPlacesTx(ctx, tx, spaceID); err != nil {
				return err
			}
		}
		for _, page := range agentrules.Pages() {
			doc, err := ownPermitTx(ctx, tx, userID, page)
			if err != nil {
				return err
			}
			if page.Space && len(places) > 0 {
				doc.Places = learningFrom(page.ID).switches(places)
			}
			docs = append(docs, *doc)
		}
		return nil
	})
	return docs, err
}

func ownPermitTx(ctx context.Context, tx *sql.Tx, userID string, page agentrules.Page) (*PagePermit, error) {
	doc, err := pagePermitTx(ctx, tx, userID, permitSpace{}, page)
	doc.CanEdit = true
	return &doc.PagePermit, err
}

type OwnPermitChange struct {
	// Revision is the one the change was made from. The signature covers the next one.
	Revision         int64
	Rules            json.RawMessage
	Signature        string
	SignedByDeviceID string
}

// OwnPermitPayload is the exact text the owner's device signs.
func OwnPermitPayload(page string, revision int64, rules json.RawMessage) ([]byte, error) {
	canonical, err := security.CanonicalJSON(rules)
	if err != nil {
		return nil, err
	}
	return security.CanonicalJSONValue(map[string]any{"page": page, "revision": revision, "rules": json.RawMessage(canonical)})
}

// ChangeOwnPermit saves one of the owner's own permits. Their device signs it, so whoever breaks into the server
// can't let agents do more on the owner's computers. A stricter one doesn't need their fingerprint.
func (db *Database) ChangeOwnPermit(ctx context.Context, userID, pageID string, change OwnPermitChange) (*PagePermit, error) {
	page, known := agentrules.FindPage(pageID)
	if !known || change.Revision < 0 {
		return nil, ErrOwnerSyncInvalid
	}
	rules, err := page.Parse(change.Rules, true)
	if err != nil {
		return nil, ErrOwnerSyncInvalid
	}
	// What was signed has to say everything, so nothing in force depends on a default.
	whole, err := json.Marshal(rules)
	if err != nil {
		return nil, err
	}
	signed, err := security.CanonicalJSON(change.Rules)
	if err != nil {
		return nil, ErrOwnerSyncInvalid
	}
	if whole, err = security.CanonicalJSON(whole); err != nil || !bytes.Equal(signed, whole) {
		return nil, ErrOwnerSyncInvalid
	}
	next := change.Revision + 1
	payload, err := OwnPermitPayload(page.ID, next, signed)
	if err != nil {
		return nil, err
	}
	deviceID, signature := strings.TrimSpace(change.SignedByDeviceID), strings.TrimSpace(change.Signature)
	var doc *PagePermit
	err = db.serviceTx(ctx, func(tx *sql.Tx) error {
		if err := lockTx(ctx, tx, "own-permissions:"+userID); err != nil {
			return err
		}
		before, err := ownRulesTx(ctx, tx, userID, page)
		if err != nil {
			return err
		}
		if before.revision != change.Revision {
			if doc, err = ownPermitTx(ctx, tx, userID, page); err != nil {
				return err
			}
			return ErrOwnerSyncConflict
		}
		if err := verifyOwnerRecordTx(ctx, tx, userID, deviceID, signature, security.DomainPermissions, payload, next,
			!agentrules.Loosens(before.Rules, rules)); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO permit_rules(owner_user_id,page,revision,rules,signature,signed_by_device_id)
			VALUES($1,$2,$3,$4,$5,$6) ON CONFLICT(owner_user_id,page) DO UPDATE SET revision=EXCLUDED.revision,rules=EXCLUDED.rules,
				signature=EXCLUDED.signature,signed_by_device_id=EXCLUDED.signed_by_device_id,updated_at=now()`,
			userID, page.ID, next, string(signed), signature, deviceID); err != nil {
			return err
		}
		if doc, err = ownPermitTx(ctx, tx, userID, page); err != nil {
			return err
		}
		return notifyAccountEventTx(ctx, tx, AccountEvent{UserID: userID, Topic: AccountTopicPermissions, ID: page.ID})
	})
	return doc, err
}

func lockTx(ctx context.Context, tx *sql.Tx, name string) error {
	_, err := tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock(hashtext($1))`, name)
	return err
}
