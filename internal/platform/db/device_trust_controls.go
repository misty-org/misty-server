package db

import (
	"context"
	"database/sql"
	"errors"
	"strconv"
	"time"
)

type AccountBotControls struct {
	StopAllBotsEpoch        int64      `json:"stop_all_bots_epoch"`
	StopAllBotsAt           *time.Time `json:"stop_all_bots_at,omitempty"`
	BotsRequireReconfirm    bool       `json:"bots_require_reconfirm"`
	BotToBotEnabled         bool       `json:"bot_to_bot_enabled"`
	GlobalDailyMinutesLimit int        `json:"global_daily_minutes_limit"`
	UpdatedAt               time.Time  `json:"updated_at"`
}

func scanAccountBotControls(scanner interface{ Scan(...any) error }) (AccountBotControls, error) {
	var (
		c      AccountBotControls
		stopAt sql.NullTime
	)
	if err := scanner.Scan(
		&c.StopAllBotsEpoch, &stopAt, &c.BotsRequireReconfirm,
		&c.BotToBotEnabled, &c.GlobalDailyMinutesLimit, &c.UpdatedAt,
	); err != nil {
		return AccountBotControls{}, err
	}
	if stopAt.Valid {
		t := stopAt.Time.UTC()
		c.StopAllBotsAt = &t
	}
	return c, nil
}

func (db *Database) StopAllBots(ctx context.Context, userID string) (AccountBotControls, error) {
	var ctrl AccountBotControls
	err := db.serviceTx(ctx, func(tx *sql.Tx) error {
		err := lockTx(ctx, tx, "runs:"+userID)
		if err != nil {
			return err
		}
		ctrl, err = scanAccountBotControls(tx.QueryRowContext(ctx, `
			INSERT INTO account_controls(user_id,stop_all_bots_epoch,stop_all_bots_at,bots_changed_at)
			VALUES($1,1,now(),now())
			ON CONFLICT(user_id) DO UPDATE SET
				stop_all_bots_epoch=account_controls.stop_all_bots_epoch+1,
				stop_all_bots_at=now(),
				bots_changed_at=now()
			RETURNING stop_all_bots_epoch,stop_all_bots_at,bots_require_reconfirm,bot_to_bot_enabled,global_daily_minutes_limit,bots_changed_at
		`, userID))
		if err != nil {
			return err
		}
		if err := stopBotRunsTx(ctx, tx, userID, "stop_all_bots"); err != nil {
			return err
		}
		// Each Bot stays stopped until its owner signs its card again.
		paused, err := idsTx(ctx, tx, `UPDATE owner_bots SET requires_reconfirm=true,updated_at=now()
			WHERE owner_user_id=$1 AND NOT requires_reconfirm RETURNING id`, userID)
		if err != nil {
			return err
		}
		for _, id := range paused {
			if err := notifyAccountEventTx(ctx, tx, AccountEvent{UserID: userID, Topic: AccountTopicBot, ID: id}); err != nil {
				return err
			}
		}
		canceled, err := idsTx(ctx, tx, `UPDATE owner_bot_questions
			SET state='canceled', answered_at=now()
			WHERE owner_user_id=$1 AND state='pending' AND bot_id<>'' RETURNING id`, userID)
		if err != nil {
			return err
		}
		for _, id := range canceled {
			if err := tellQuestionTx(ctx, tx, userID, id); err != nil {
				return err
			}
		}
		return notifyAccountEventTx(ctx, tx, AccountEvent{
			UserID: userID,
			Topic:  AccountTopicStopAllBots,
			ID:     strconv.FormatInt(ctrl.StopAllBotsEpoch, 10),
		})
	})
	return ctrl, err
}

func (db *Database) GetAccountBotControls(ctx context.Context, userID string) (AccountBotControls, error) {
	ctrl := AccountBotControls{BotToBotEnabled: true}
	err := db.serviceTx(ctx, func(tx *sql.Tx) error {
		loaded, err := scanAccountBotControls(tx.QueryRowContext(ctx, `
			SELECT stop_all_bots_epoch,stop_all_bots_at,bots_require_reconfirm,bot_to_bot_enabled,global_daily_minutes_limit,bots_changed_at
			FROM account_controls WHERE user_id=$1
		`, userID))
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		ctrl = loaded
		return nil
	})
	return ctrl, err
}

func (db *Database) UpdateAccountBotControls(ctx context.Context, userID string, botToBotEnabled *bool, globalDailyMinutesLimit *int) (AccountBotControls, error) {
	if globalDailyMinutesLimit != nil && (*globalDailyMinutesLimit < 0 || *globalDailyMinutesLimit > 1440) {
		return AccountBotControls{}, ErrSpaceInvalid
	}
	var ctrl AccountBotControls
	err := db.serviceTx(ctx, func(tx *sql.Tx) error {
		cur := AccountBotControls{BotToBotEnabled: true}
		loaded, err := scanAccountBotControls(tx.QueryRowContext(ctx, `
			SELECT stop_all_bots_epoch,stop_all_bots_at,bots_require_reconfirm,bot_to_bot_enabled,global_daily_minutes_limit,bots_changed_at
			FROM account_controls WHERE user_id=$1 FOR UPDATE
		`, userID))
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		if err == nil {
			cur = loaded
		}
		nextBotToBot := cur.BotToBotEnabled
		if botToBotEnabled != nil {
			nextBotToBot = *botToBotEnabled
		}
		nextDaily := cur.GlobalDailyMinutesLimit
		if globalDailyMinutesLimit != nil {
			nextDaily = *globalDailyMinutesLimit
		}
		ctrl, err = scanAccountBotControls(tx.QueryRowContext(ctx, `
			INSERT INTO account_controls(user_id,bot_to_bot_enabled,global_daily_minutes_limit,bots_changed_at)
			VALUES($1,$2,$3,now())
			ON CONFLICT(user_id) DO UPDATE SET
				bot_to_bot_enabled=EXCLUDED.bot_to_bot_enabled,
				global_daily_minutes_limit=EXCLUDED.global_daily_minutes_limit,
				bots_changed_at=now()
			RETURNING stop_all_bots_epoch,stop_all_bots_at,bots_require_reconfirm,bot_to_bot_enabled,global_daily_minutes_limit,bots_changed_at
		`, userID, nextBotToBot, nextDaily))
		return err
	})
	return ctrl, err
}
