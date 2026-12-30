package api

import (
	"bytes"
	"encoding/json"
	"strconv"
	"time"

	"github.com/misty-org/misty-server/internal/platform/db"
)

type operatorInvalid string

func (e operatorInvalid) Error() string { return string(e) }

type operatorLimits struct {
	fields map[string]json.RawMessage
}

func (l *operatorLimits) UnmarshalJSON(data []byte) error {
	if bytes.Equal(bytes.TrimSpace(data), []byte("null")) {
		return nil
	}
	return json.Unmarshal(data, &l.fields)
}

const knownLimitNames = "storage_bytes, devices, shared_spaces, space_members, spaces, upload_bytes, tasks_per_space, " +
	"call_seconds and call_video_height"

func (l operatorLimits) apply(base db.AccountLimits) (db.AccountLimits, error) {
	targets := map[string]**int64{
		"storage_bytes": &base.StorageBytes, "devices": &base.Devices,
		"shared_spaces": &base.SharedSpaces, "space_members": &base.SpaceMembers,
		"spaces": &base.Spaces, "upload_bytes": &base.UploadBytes,
		"tasks_per_space":   &base.TasksPerSpace,
		"call_seconds":      &base.CallSeconds,
		"call_video_height": &base.CallVideoHeight,
	}
	for name, raw := range l.fields {
		null := bytes.Equal(bytes.TrimSpace(raw), []byte("null"))
		target, known := targets[name]
		if !known {
			return base, operatorInvalid("unknown limit " + strconv.Quote(name) + "; limits are " + knownLimitNames)
		}
		if null {
			*target = nil
			continue
		}
		least := int64(0)
		if name == "call_video_height" {
			least = 1
		}
		var value int64
		if err := json.Unmarshal(raw, &value); err != nil || value < least {
			return base, operatorInvalid(name + " must be a whole number of at least " + strconv.FormatInt(least, 10) + ", or null for unlimited")
		}
		*target = &value
	}
	return base, nil
}

func parsePeriodAnchor(raw json.RawMessage) (*time.Time, bool, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return nil, false, nil
	}
	if bytes.Equal(trimmed, []byte("null")) {
		return nil, true, nil
	}
	var text string
	if err := json.Unmarshal(trimmed, &text); err == nil {
		if at, err := time.Parse(time.RFC3339, text); err == nil {
			return &at, true, nil
		}
	}
	return nil, false, operatorInvalid("period_anchor must be an RFC 3339 time, or null for calendar months")
}
