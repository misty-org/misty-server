package db

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"regexp"
	"strings"
	"time"

	"github.com/lib/pq"
)

type UserNotificationOverride struct {
	Level        string     `json:"level,omitempty"`
	MutedUntil   *time.Time `json:"muted_until,omitempty"`
	MutedForever bool       `json:"muted_forever,omitempty"`
}

type UserNotificationPrefs struct {
	DefaultLevel      string                              `json:"default_level"`
	Overrides         map[string]UserNotificationOverride `json:"overrides"`
	QuietHoursEnabled bool                                `json:"quiet_hours_enabled"`
	QuietHoursStart   string                              `json:"quiet_hours_start"`
	QuietHoursEnd     string                              `json:"quiet_hours_end"`
	QuietHoursTZ      string                              `json:"quiet_hours_tz"`
	UpdatedAt         *time.Time                          `json:"updated_at,omitempty"`
}

var quietHHMMPattern = regexp.MustCompile(`^([01][0-9]|2[0-3]):[0-5][0-9]$`)

func defaultUserNotificationPrefs() UserNotificationPrefs {
	return UserNotificationPrefs{
		DefaultLevel:      "mentions",
		Overrides:         map[string]UserNotificationOverride{},
		QuietHoursEnabled: false,
		QuietHoursStart:   "22:00",
		QuietHoursEnd:     "08:00",
		QuietHoursTZ:      "",
	}
}

func normalizeNotificationLevel(level string, allowEmpty bool) (string, error) {
	level = strings.TrimSpace(level)
	if level == "" && allowEmpty {
		return "", nil
	}
	switch level {
	case "all", "mentions", "off":
		return level, nil
	default:
		return "", ErrSpaceInvalid
	}
}

func normalizeUserNotificationPrefs(in UserNotificationPrefs) (UserNotificationPrefs, error) {
	out := defaultUserNotificationPrefs()
	if in.DefaultLevel != "" {
		lvl, err := normalizeNotificationLevel(in.DefaultLevel, false)
		if err != nil {
			return out, err
		}
		out.DefaultLevel = lvl
	}
	now := time.Now().UTC()
	if len(in.Overrides) > 500 {
		return out, ErrSpaceLimit
	}
	for rawKey, ov := range in.Overrides {
		key := strings.TrimSpace(rawKey)
		if key == "" || len(key) > 160 {
			continue
		}
		lvl, err := normalizeNotificationLevel(ov.Level, true)
		if err != nil {
			return out, err
		}
		var until *time.Time
		if ov.MutedUntil != nil && ov.MutedUntil.After(now) {
			t := ov.MutedUntil.UTC()
			until = &t
		}
		if lvl == "" && !ov.MutedForever && until == nil {
			continue
		}
		out.Overrides[key] = UserNotificationOverride{
			Level:        lvl,
			MutedUntil:   until,
			MutedForever: ov.MutedForever,
		}
	}
	out.QuietHoursEnabled = in.QuietHoursEnabled
	if hhmmPattern.MatchString(strings.TrimSpace(in.QuietHoursStart)) {
		out.QuietHoursStart = strings.TrimSpace(in.QuietHoursStart)
	}
	if hhmmPattern.MatchString(strings.TrimSpace(in.QuietHoursEnd)) {
		out.QuietHoursEnd = strings.TrimSpace(in.QuietHoursEnd)
	}
	tz := strings.TrimSpace(in.QuietHoursTZ)
	if len(tz) <= 64 {
		out.QuietHoursTZ = tz
	}
	return out, nil
}

func (db *Database) GetUserNotificationPrefs(ctx context.Context, userID string) (UserNotificationPrefs, error) {
	out := defaultUserNotificationPrefs()
	err := db.SpaceTx(ctx, func(tx *sql.Tx) error {
		var raw []byte
		var updated time.Time
		err := tx.QueryRowContext(ctx, `SELECT default_level,overrides_json,quiet_hours_enabled,quiet_hours_start,quiet_hours_end,quiet_hours_tz,updated_at
			FROM user_notification_prefs WHERE user_id=$1`, userID).
			Scan(&out.DefaultLevel, &raw, &out.QuietHoursEnabled, &out.QuietHoursStart, &out.QuietHoursEnd, &out.QuietHoursTZ, &updated)
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		out.UpdatedAt = &updated
		overrides := map[string]UserNotificationOverride{}
		if json.Unmarshal(raw, &overrides) == nil {
			now := time.Now().UTC()
			for k, v := range overrides {
				if v.MutedUntil != nil && !v.MutedUntil.After(now) {
					v.MutedUntil = nil
				}
				if v.Level == "" && !v.MutedForever && v.MutedUntil == nil {
					continue
				}
				out.Overrides[k] = v
			}
		}
		return nil
	})
	return out, err
}

// SaveUserNotificationFields changes only the named fields and leaves the rest as it is. Of the overrides it changes the
// ones that are given, and one that says nothing goes away.
func (db *Database) SaveUserNotificationFields(ctx context.Context, userID string, in UserNotificationPrefs, fields []string) (UserNotificationPrefs, error) {
	current, err := db.GetUserNotificationPrefs(ctx, userID)
	if err != nil {
		return current, err
	}
	for _, field := range fields {
		switch field {
		case "default_level":
			current.DefaultLevel = in.DefaultLevel
		case "overrides":
			for key, override := range in.Overrides {
				current.Overrides[key] = override
			}
		case "quiet_hours_enabled":
			current.QuietHoursEnabled = in.QuietHoursEnabled
		case "quiet_hours_start":
			current.QuietHoursStart = in.QuietHoursStart
		case "quiet_hours_end":
			current.QuietHoursEnd = in.QuietHoursEnd
		case "quiet_hours_tz":
			current.QuietHoursTZ = in.QuietHoursTZ
		}
	}
	return db.SaveUserNotificationPrefs(ctx, userID, current)
}

func (db *Database) SaveUserNotificationPrefs(ctx context.Context, userID string, in UserNotificationPrefs) (UserNotificationPrefs, error) {
	clean, err := normalizeUserNotificationPrefs(in)
	if err != nil {
		return clean, err
	}
	raw, err := json.Marshal(clean.Overrides)
	if err != nil {
		return clean, err
	}
	// Derive flat legacy muted list for phone sessions (spaceIDs and spaceID/convID).
	now := time.Now().UTC()
	flatMuted := []string{}
	for key, ov := range clean.Overrides {
		isMuted := ov.MutedForever || ov.Level == "off" || (ov.MutedUntil != nil && ov.MutedUntil.After(now))
		if !isMuted {
			continue
		}
		if strings.HasPrefix(key, "space:") {
			flatMuted = append(flatMuted, strings.TrimPrefix(key, "space:"))
		} else if strings.HasPrefix(key, "channel:") {
			flatMuted = append(flatMuted, strings.TrimPrefix(key, "channel:"))
		} else if !strings.Contains(key, ":") {
			flatMuted = append(flatMuted, key)
		}
	}
	err = db.SpaceTx(ctx, func(tx *sql.Tx) error {
		var updated time.Time
		if err := tx.QueryRowContext(ctx, `INSERT INTO user_notification_prefs(user_id,default_level,overrides_json,quiet_hours_enabled,quiet_hours_start,quiet_hours_end,quiet_hours_tz,updated_at)
			VALUES($1,$2,$3::jsonb,$4,$5,$6,$7,NOW())
			ON CONFLICT(user_id) DO UPDATE SET
				default_level=excluded.default_level,
				overrides_json=excluded.overrides_json,
				quiet_hours_enabled=excluded.quiet_hours_enabled,
				quiet_hours_start=excluded.quiet_hours_start,
				quiet_hours_end=excluded.quiet_hours_end,
				quiet_hours_tz=excluded.quiet_hours_tz,
				updated_at=NOW()
			RETURNING updated_at`,
			userID, clean.DefaultLevel, string(raw), clean.QuietHoursEnabled, clean.QuietHoursStart, clean.QuietHoursEnd, clean.QuietHoursTZ).
			Scan(&updated); err != nil {
			return err
		}
		clean.UpdatedAt = &updated
		// Keep legacy session notification_settings aligned for phones.
		_, _ = tx.ExecContext(ctx, `UPDATE notification_settings SET spaces=$2,muted=$3,updated_at=NOW()
			WHERE user_id=$1 AND session_hash IS NOT NULL`, userID, clean.DefaultLevel, pq.Array(flatMuted))
		// Sync across user's open desktop windows via a user-scoped read.* event in one of their Spaces.
		var anySpace string
		if err := tx.QueryRowContext(ctx, `SELECT space_id FROM space_members WHERE user_id=$1 LIMIT 1`, userID).Scan(&anySpace); err == nil && anySpace != "" {
			_, _ = recordSpaceEventTx(ctx, tx, anySpace, userID, "read.notification_prefs", userID, map[string]any{
				"updated_at": updated,
			})
		}
		return nil
	})
	return clean, err
}

// ExpireTimedMutes removes expired muted_until entries from user_notification_prefs and aligns phone session filters.
func (db *Database) ExpireTimedMutes(ctx context.Context) (int, error) {
	updatedCount := 0
	err := db.serviceTx(ctx, func(tx *sql.Tx) error {
		rows, err := tx.QueryContext(ctx, `SELECT user_id,overrides_json FROM user_notification_prefs
			WHERE overrides_json::text LIKE '%muted_until%'`)
		if err != nil {
			return err
		}
		type rowItem struct {
			userID string
			raw    []byte
		}
		items := []rowItem{}
		for rows.Next() {
			var it rowItem
			if err := rows.Scan(&it.userID, &it.raw); err != nil {
				rows.Close()
				return err
			}
			items = append(items, it)
		}
		rows.Close()
		now := time.Now().UTC()
		for _, it := range items {
			overrides := map[string]UserNotificationOverride{}
			if json.Unmarshal(it.raw, &overrides) != nil {
				continue
			}
			changed := false
			for key, ov := range overrides {
				if ov.MutedUntil != nil && !ov.MutedUntil.After(now) {
					ov.MutedUntil = nil
					changed = true
					if ov.Level == "" && !ov.MutedForever {
						delete(overrides, key)
					} else {
						overrides[key] = ov
					}
				}
			}
			if !changed {
				continue
			}
			nextRaw, err := json.Marshal(overrides)
			if err != nil {
				continue
			}
			if _, err := tx.ExecContext(ctx, `UPDATE user_notification_prefs SET overrides_json=$2::jsonb,updated_at=NOW() WHERE user_id=$1`, it.userID, string(nextRaw)); err != nil {
				return err
			}
			updatedCount++
			var anySpace string
			if err := tx.QueryRowContext(ctx, `SELECT space_id FROM space_members WHERE user_id=$1 LIMIT 1`, it.userID).Scan(&anySpace); err == nil && anySpace != "" {
				_, _ = recordSpaceEventTx(ctx, tx, anySpace, it.userID, "read.notification_prefs", it.userID, map[string]any{})
			}
		}
		return nil
	})
	return updatedCount, err
}

func isQuietHoursNow(enabled bool, startHHMM, endHHMM, tzName string, now time.Time) bool {
	if !enabled {
		return false
	}
	loc := time.UTC
	if tzName != "" {
		if loaded, err := time.LoadLocation(tzName); err == nil {
			loc = loaded
		}
	}
	local := now.In(loc)
	curMin := local.Hour()*60 + local.Minute()
	startMin := parseQuietHHMM(startHHMM, 22*60)
	endMin := parseQuietHHMM(endHHMM, 8*60)
	if startMin == endMin {
		return false
	}
	if startMin < endMin {
		return curMin >= startMin && curMin < endMin
	}
	return curMin >= startMin || curMin < endMin
}

func parseQuietHHMM(value string, fallback int) int {
	if !quietHHMMPattern.MatchString(value) {
		return fallback
	}
	h := int(value[0]-'0')*10 + int(value[1]-'0')
	m := int(value[3]-'0')*10 + int(value[4]-'0')
	return h*60 + m
}
