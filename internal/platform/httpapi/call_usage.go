package api

import (
	"bytes"
	"context"
	"encoding/json"
	"log"
	"strconv"
	"sync/atomic"
	"time"
)

const (
	callUsageTimeout = 10 * time.Second
	callClockDrift   = time.Hour
)

type CallUsage interface {
	CallJoined(ctx context.Context, room, participant, userID string, joinedAt time.Time) error
	CallLeft(ctx context.Context, room, participant, userID string, joinedAt, leftAt time.Time) error
	CallRoomEnded(ctx context.Context, room string, at time.Time) error
	CallRoomsOpen(ctx context.Context, rooms []string, listedAt time.Time) error
	CallRoomParticipants(ctx context.Context, room string, participants []string, listedAt time.Time) error
}

type callUsageHolder struct{ usage CallUsage }

var registeredCallUsage atomic.Pointer[callUsageHolder]

func SetCallUsage(usage CallUsage) {
	registeredCallUsage.Store(&callUsageHolder{usage: usage})
}

func callUsage() CallUsage {
	if holder := registeredCallUsage.Load(); holder != nil {
		return holder.usage
	}
	return nil
}

type liveKitSeconds int64

func (s *liveKitSeconds) UnmarshalJSON(data []byte) error {
	data = bytes.Trim(bytes.TrimSpace(data), `"`)
	if len(data) == 0 || bytes.Equal(data, []byte("null")) {
		*s = 0
		return nil
	}
	value, err := strconv.ParseInt(string(data), 10, 64)
	if err != nil {
		var number json.Number
		if json.Unmarshal(data, &number) != nil {
			*s = 0
			return nil
		}
		parsed, floatErr := number.Float64()
		if floatErr != nil {
			*s = 0
			return nil
		}
		value = int64(parsed)
	}
	*s = liveKitSeconds(value)
	return nil
}

func (s liveKitSeconds) near(now time.Time) (time.Time, bool) {
	if s <= 0 {
		return now, false
	}
	at := time.Unix(int64(s), 0)
	if at.After(now.Add(time.Minute)) || at.Before(now.Add(-callClockDrift)) {
		return now, false
	}
	return at, true
}

func (w *LiveKitRoomWatcher) recordCallUsage(event liveKitEvent) {
	usage := callUsage()
	if usage == nil || event.Room == nil || event.Room.Name == "" {
		return
	}
	now := w.now()
	at, _ := event.CreatedAt.near(now)
	ctx, cancel := context.WithTimeout(context.Background(), callUsageTimeout)
	defer cancel()
	room := event.Room.Name
	var err error
	switch event.Event {
	case "participant_joined":
		if event.Participant == nil {
			return
		}
		joined, known := event.Participant.JoinedAt.near(now)
		if !known {
			joined = at
		}
		err = usage.CallJoined(ctx, room, event.Participant.SID, event.Participant.Identity, joined)
	case "participant_left", "participant_connection_aborted":
		if event.Participant == nil {
			return
		}
		joined, known := event.Participant.JoinedAt.near(now)
		if !known {
			joined = time.Time{}
		}
		err = usage.CallLeft(ctx, room, event.Participant.SID, event.Participant.Identity, joined, at)
	case "room_finished":
		err = usage.CallRoomEnded(ctx, room, at)
	default:
		return
	}
	if err != nil {
		log.Printf("calls: record %s in %q: %v", event.Event, room, err)
	}
}

func settleCallRooms(ctx context.Context, rooms []liveKitRoom, listedAt time.Time) {
	usage := callUsage()
	if usage == nil {
		return
	}
	names := make([]string, 0, len(rooms))
	for _, room := range rooms {
		names = append(names, room.Name)
	}
	if err := usage.CallRoomsOpen(ctx, names, listedAt); err != nil && ctx.Err() == nil {
		log.Printf("calls: settle ended rooms: %v", err)
	}
}

func settleCallParticipants(ctx context.Context, room string, participants []liveKitParticipant, listedAt time.Time) {
	usage := callUsage()
	if usage == nil {
		return
	}
	sids := make([]string, 0, len(participants))
	for _, person := range participants {
		if person.SID != "" {
			sids = append(sids, person.SID)
		}
	}
	if err := usage.CallRoomParticipants(ctx, room, sids, listedAt); err != nil && ctx.Err() == nil {
		log.Printf("calls: settle who is in %q: %v", room, err)
	}
}
