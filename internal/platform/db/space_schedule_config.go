package db

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"strconv"
)

// A schedule's editable configuration changes independently of its execution
// history. Advancing next_run_at or recording an attempt must not invalidate a
// user's review. Encoding a tuple preserves boundaries in user-supplied text.
func (s SpaceSchedule) configVersion() string {
	b, _ := json.Marshal([]string{s.ID, s.SpaceID, s.CreatedBy, s.ConversationID, s.Target,
		s.Name, s.Prompt, s.Schedule, strconv.FormatBool(s.Enabled)})
	hash := sha256.Sum256(b)
	return hex.EncodeToString(hash[:])
}

const scheduleConfigSelect = "SELECT id,space_id,created_by,conversation_id,name,prompt,target_device_id,schedule_expr,enabled FROM space_schedules "

func readScheduleConfig(row *sql.Row) (SpaceSchedule, error) {
	var s SpaceSchedule
	err := row.Scan(&s.ID, &s.SpaceID, &s.CreatedBy, &s.ConversationID, &s.Name, &s.Prompt, &s.Target, &s.Schedule, &s.Enabled)
	return s, err
}

// Only compare after acquiring the owner's row lock, held until the mutation
// or queue insertion commits. An absent precondition supports older clients.
func lockUserScheduleTx(ctx context.Context, tx *sql.Tx, actor, space, id, ifVersion string) (SpaceSchedule, error) {
	s, err := readScheduleConfig(tx.QueryRowContext(ctx, scheduleConfigSelect+
		"WHERE id=$1 AND space_id=$2 AND created_by=$3 FOR UPDATE", id, space, actor))
	if errors.Is(err, sql.ErrNoRows) {
		return SpaceSchedule{}, ErrSpaceNotFound
	}
	if err != nil {
		return SpaceSchedule{}, err
	}
	if ifVersion != "" && ifVersion != s.configVersion() {
		return SpaceSchedule{}, ErrScheduleChanged
	}
	return s, nil
}
