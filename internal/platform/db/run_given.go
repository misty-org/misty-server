package db

import (
	"cmp"
	"context"
	"database/sql"
	"encoding/json"
	"maps"
	"slices"

	"github.com/lib/pq"
	"github.com/misty-org/misty-server/internal/agentrules"
	"github.com/misty-org/misty-server/internal/permit"
)

// holdTx puts a run's permit together: what it was given, what every run above it was, and the cards of the Bots among
// them. It is read again for every request, so whatever someone takes back counts from the next one on.
func (r *OwnerRun) holdTx(ctx context.Context, tx *sql.Tx) error {
	r.permit, r.cards = permit.Permit{Person: r.OwnerUserID, Runs: []permit.Given{r.Given}}, nil
	if r.BotID == "" && r.RootRunID == r.ID {
		return nil
	}
	above := slices.Compact(slices.Sorted(slices.Values([]string{r.ID, cmp.Or(r.ParentRunID, r.ID), r.RootRunID})))
	type link struct {
		id, botID   string
		given, card []byte
	}
	links := []link{}
	if err := eachRowTx(ctx, tx, func(rows *sql.Rows) error {
		var found link
		err := rows.Scan(&found.id, &found.botID, &found.given, &found.card)
		links = append(links, found)
		return err
	}, `SELECT r.id,r.bot_id,r.given,b.card_json FROM owner_runs r LEFT JOIN owner_bots b ON b.id=r.bot_id
		WHERE r.id=ANY($1) AND r.owner_user_id=$2 ORDER BY r.id=$3 DESC,r.depth DESC`, pq.Array(above), r.OwnerUserID, r.ID); err != nil {
		return err
	}
	r.permit.Runs = nil
	if len(links) < len(above) {
		r.permit.Runs = []permit.Given{{}} // one of them is gone, and nobody knows what it allowed
	}
	// Where the owner said yes to a Space for a job, with their own key, the runs above it and the cards don't hold it back.
	agreed := []string{}
	for _, link := range links {
		given, _ := permit.ReadGiven(link.given)
		card, rules := permit.Open(), []permit.Rule(nil)
		if link.botID != "" {
			card, rules = cardPermit(link.botID, link.card)
			r.permit.Bot = cmp.Or(r.permit.Bot, link.botID)
			r.cards = append(r.cards, rules...)
		}
		own := given.Reach[permit.Space]
		if !own.Any || !card.Reach[permit.Space].Any {
			added, err := addedSpacesTx(ctx, tx, r.OwnerUserID, link.id)
			if err != nil {
				return err
			}
			for _, spaceID := range added {
				if own.Any || slices.Contains(own.These, spaceID) {
					agreed = append(agreed, spaceID)
				}
			}
		}
		r.permit.Runs = append(r.permit.Runs, withSpaces(given, agreed), withSpaces(card, agreed))
	}
	r.reaches(r.permit.Given().Reach[permit.Space])
	return nil
}

// withSpaces is the same, with more Spaces where it names some.
func withSpaces(given permit.Given, more []string) permit.Given {
	if spaces := given.Reach[permit.Space]; !spaces.Any && len(more) > 0 {
		given.Reach = maps.Clone(given.Reach)
		given.Reach[permit.Space] = permit.Only{These: slices.Concat(spaces.These, more)}
	}
	return given
}

// openSpaces is for a question: a Bot may also ask for a Space that it, or a run above it, doesn't have.
func (r *OwnerRun) openSpaces() {
	for i, given := range r.permit.Runs {
		given.Reach = maps.Clone(given.Reach)
		given.Reach[permit.Space] = permit.Only{Any: true}
		r.permit.Runs[i] = given
	}
	r.SpaceIDs = nil
}

// cardPermit is what a Bot's signed card means here. A card lists what is allowed, so one that can't be read allows
// nothing. Folders, websites, hosts and the card's mode are asked for on its computer, which knows whether a step stays
// in the Bot's own copy. The server never hears of most of them.
func cardPermit(botID string, raw []byte) (permit.Given, []permit.Rule) {
	var card botPowers
	if len(raw) == 0 || json.Unmarshal(raw, &card) != nil {
		return permit.Given{}, nil
	}
	given := permit.Open()
	given.Reach[permit.Space] = card.spaces()
	return given, []permit.Rule{{Layer: permit.Card, For: "bot:" + botID, Rules: permit.Rules{
		Groups: map[permit.Group]permit.Answer{permit.See: permit.Yes, permit.Make: permit.Yes, permit.Change: permit.Yes,
			permit.Share: permit.Yes, permit.Run: permit.Yes, permit.Manage: permit.Ask, permit.Delete: permit.Ask},
		// A Bot pushes only when told. The files it deletes are in its own copy.
		Rights: map[string]permit.Answer{"channels.manage": permit.Yes, "tasks.manage": permit.Yes, "hub.change": permit.Yes,
			"files.delete": permit.Yes, "memory.forget": permit.Yes, "git.push": permit.Ask},
	}}}
}

// isOwnChat holds when nobody but the owner writes in the chat or asked for the run, or for one above it. What was read
// there is no reason to ask them about its next step.
func (r *OwnerRun) isOwnChat() bool {
	return r.permit.Bot == "" && !slices.ContainsFunc(r.permit.Runs, func(given permit.Given) bool { return given.AskedBy != "" })
}

// says is the permit's word on a right, in a Space or on the owner's own things. A Bot works in its own copy of a
// project, so its steps there aren't the ones on a person's computer that a mode asks about.
func (r *OwnerRun) says(right, page, spaceID string, tells bool) permit.Verdict {
	place := "account:" + r.OwnerUserID
	switch {
	case spaceID != "":
		place = "space:" + spaceID
	case r.permit.Bot != "":
		place = "bot:" + r.permit.Bot
	case slices.Contains(onComputer, page):
		place = "computer:" + r.DeviceID
	}
	return permit.Agent(r.permit, r.cards, permit.Call{Right: right, Chain: []string{place}, Tells: tells})
}

// onComputer are the pages for what is on one computer. The app does these by itself, so the server only hears of them.
var onComputer = []string{agentrules.MyWork, agentrules.Hub, agentrules.Settings}

// permitWords say why the permit holds a call back.
var permitWords = map[permit.Cause]string{
	permit.ByUnknown: "Misty doesn't know what this needs, so it isn't allowed.",
	permit.ByMode:    "This run was started in a mode that doesn't do this without asking.",
	permit.ByReach:   "This run wasn't given this Space.",
	permit.ByRun:     "This run wasn't given the right to do this.",

	permit.Cause(permit.Card): "This Bot's card doesn't allow this.",
}

// stricter holds an answer of the pages' rules to the permit, where that says less.
func stricter(answer agentrules.Answer, verdict permit.Verdict) agentrules.Answer {
	switch {
	case verdict.Answer == permit.No && answer.Decision != agentrules.DecidedNo && answer.Decision != agentrules.DecidedLimit:
		answer.Decision, answer.Reason = agentrules.DecidedNo, permitWords[verdict.By]
	case verdict.Answer == permit.Ask && answer.Decision == agentrules.DecidedYes:
		answer.Decision, answer.Reason = agentrules.DecidedAsk, permitWords[verdict.By]
	}
	return answer
}

// NarrowRun takes something back from a run and everything it started, from any of its owner's devices. It counts from
// their next request on. Nothing here gives a run more: that takes its owner's signed yes to a question, or a new run.
func (db *Database) NarrowRun(ctx context.Context, userID, runID string, to permit.Given) (*OwnerRun, error) {
	if !to.Valid() {
		return nil, ErrOwnerSyncInvalid
	}
	var out *OwnerRun
	err := db.serviceTx(ctx, func(tx *sql.Tx) error {
		if err := lockTx(ctx, tx, "runs:"+userID); err != nil {
			return err
		}
		if _, err := ownerRunTx(ctx, tx, userID, runID); err != nil {
			return err
		}
		if err := changeJobGivenTx(ctx, tx, userID, runID, func(given permit.Given) permit.Given { return permit.Narrow(to, given) }); err != nil {
			return err
		}
		var err error
		if out, err = ownerRunTx(ctx, tx, userID, runID); err != nil {
			return err
		}
		// Its computer reads the run's permit again after this, as after any change of the owner's rules.
		if err := notifyAccountEventTx(ctx, tx, AccountEvent{UserID: userID, Topic: AccountTopicPermissions}); err != nil {
			return err
		}
		return tellRunTx(ctx, tx, userID, runID)
	})
	return out, err
}

// changeJobGivenTx changes what every run of one job was given. A job that wakes up again goes on with what its last run
// had. Its caller holds the owner's runs lock.
func changeJobGivenTx(ctx context.Context, tx *sql.Tx, userID, runID string, change func(permit.Given) permit.Given) error {
	job := map[string][]byte{}
	if err := eachRowTx(ctx, tx, func(rows *sql.Rows) error {
		var id string
		var given []byte
		err := rows.Scan(&id, &given)
		job[id] = given
		return err
	}, `SELECT id,given FROM owner_runs WHERE `+sameJobSQL+` AND stopped_at IS NULL`, runID, userID); err != nil {
		return err
	}
	for id, raw := range job {
		given, err := permit.ReadGiven(raw)
		if err != nil {
			continue // it allows nothing already
		}
		said, err := json.Marshal(change(given))
		if err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE owner_runs SET given=$2 WHERE id=$1`, id, said); err != nil {
			return err
		}
	}
	return nil
}
