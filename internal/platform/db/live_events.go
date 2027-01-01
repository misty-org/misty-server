package db

import (
	"context"
	"database/sql"
	"errors"

	"github.com/lib/pq"
)

// LiveEvent is something new in a Space, and those of the people asked about who may hear of it.
type LiveEvent struct {
	Event   SpaceEvent
	UserIDs []string
}

// LiveEvents reads what is new and who may hear of it, for everything that came in together. Who may see what mostly comes from
// memory; what only the database knows is asked once for everyone, however many people are connected.
func (db *Database) LiveEvents(ctx context.Context, ids []int64, connected func(userID string) bool) ([]LiveEvent, error) {
	out := []LiveEvent{}
	err := db.SpaceTx(ctx, func(tx *sql.Tx) error {
		rows, err := tx.QueryContext(ctx, `SELECT id,space_id,event_type,COALESCE(actor_user_id,''),COALESCE(entity_id,''),payload,created_at
			FROM space_events WHERE id=ANY($1) ORDER BY id`, pq.Array(ids))
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var event SpaceEvent
			if err := rows.Scan(&event.ID, &event.SpaceID, &event.EventType, &event.ActorUserID, &event.EntityID, &event.Payload, &event.CreatedAt); err != nil {
				return err
			}
			out = append(out, LiveEvent{Event: event})
		}
		if err := errors.Join(rows.Err(), rows.Close()); err != nil {
			return err
		}
		people := map[string][]string{}
		answers := map[string]*sharedAnswers{}
		for index := range out {
			event := &out[index]
			spaceID := event.Event.SpaceID
			if _, ok := people[spaceID]; !ok {
				access, err := spaceAccessTx(ctx, tx, spaceID)
				if errors.Is(err, ErrSpaceNotFound) {
					people[spaceID] = nil
					continue
				}
				if err != nil {
					return err
				}
				for userID := range access.members {
					if connected(userID) {
						people[spaceID] = append(people[spaceID], userID)
					}
				}
				answers[spaceID] = &sharedAnswers{userIDs: people[spaceID], yes: map[string]map[string]bool{}}
			}
			for _, userID := range people[spaceID] {
				visible, err := spaceEventVisibleToUserTx(withSharedAnswers(ctx, answers[spaceID]), tx, userID, event.Event, map[string]bool{})
				if err != nil {
					return err
				}
				if visible {
					event.UserIDs = append(event.UserIDs, userID)
				}
			}
		}
		return nil
	})
	return out, err
}

// sharedAnswers holds what the database said about everyone at once, while one batch of events is looked at.
type sharedAnswers struct {
	userIDs []string
	yes     map[string]map[string]bool
	access  *spaceAccess
	allowed map[string]bool
	teams   map[string]string
}

type sharedAnswersKey struct{}

func withSharedAnswers(ctx context.Context, answers *sharedAnswers) context.Context {
	return context.WithValue(ctx, sharedAnswersKey{}, answers)
}

func sharedAnswersIn(ctx context.Context) *sharedAnswers {
	answers, _ := ctx.Value(sharedAnswersKey{}).(*sharedAnswers)
	return answers
}

// seesTx asks permit_sees whether someone may see a team, project, page, workspace or thread.
func seesTx(ctx context.Context, tx *sql.Tx, kind, id, userID string) (bool, error) {
	answers := sharedAnswersIn(ctx)
	if answers == nil {
		var sees bool
		err := tx.QueryRowContext(ctx, `SELECT permit_sees($1,$2,$3)`, userID, kind, id).Scan(&sees)
		return sees, err
	}
	key := kind + "\x00" + id
	if _, asked := answers.yes[key]; !asked {
		yes, err := usersTx(ctx, tx, `SELECT person FROM unnest($1::text[]) person WHERE permit_sees(person,$2,$3)`, pq.Array(answers.userIDs), kind, id)
		if err != nil {
			return false, err
		}
		answers.yes[key] = yes
	}
	return answers.yes[key][userID], nil
}

func usersTx(ctx context.Context, tx *sql.Tx, query string, args ...any) (map[string]bool, error) {
	rows, err := tx.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	users := map[string]bool{}
	for rows.Next() {
		var userID string
		if err := rows.Scan(&userID); err != nil {
			return nil, err
		}
		users[userID] = true
	}
	return users, rows.Err()
}

// memberAccess is memberAccessTx for one of the batch's people.
func (a *sharedAnswers) memberAccess(ctx context.Context, tx *sql.Tx, spaceID, userID string) (*memberAccess, error) {
	if a.allowed == nil {
		allowed, err := usersTx(ctx, tx, `SELECT person FROM spaces s, unnest($2::text[]) person WHERE s.id=$1 AND s.lifecycle_state='active'
			AND (NOT s.require_second_factor OR EXISTS(SELECT 1 FROM account_second_factors f WHERE f.user_id=person AND f.confirmed_at IS NOT NULL))`,
			spaceID, pq.Array(a.userIDs))
		if err != nil {
			return nil, err
		}
		if a.access, err = spaceAccessTx(ctx, tx, spaceID); err != nil {
			return nil, err
		}
		a.allowed = allowed
	}
	member, ok := a.access.member(userID)
	if !ok || !a.allowed[userID] {
		return nil, ErrSpaceForbidden
	}
	return member, nil
}
