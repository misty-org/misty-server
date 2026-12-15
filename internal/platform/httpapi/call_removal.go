package api

import (
	"context"
	"fmt"
	"log"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/misty-org/misty-server/internal/platform/db"
)

const (
	callRemovalTimeout        = 10 * time.Second
	callRemovalAccountTimeout = 2 * time.Minute
	callRemovalRetryAfter     = 30 * time.Second
)

type CallAccess interface {
	CallGrant(ctx context.Context, userID, room string) (db.CallGrant, error)
}

type callEnders struct {
	rooms    *LiveKitRoomWatcher
	realtime *RealtimeService
	access   CallAccess
}

var registeredCallEnders atomic.Pointer[callEnders]

var fallbackCallAdmin = sync.OnceValue(NewLiveKitRoomWatcher)

func SetCallRemoval(rooms *LiveKitRoomWatcher, realtime *RealtimeService, access CallAccess) {
	registeredCallEnders.Store(&callEnders{rooms: rooms, realtime: realtime, access: access})
}

func callAdmin() *LiveKitRoomWatcher {
	if enders := registeredCallEnders.Load(); enders != nil && enders.rooms != nil {
		return enders.rooms
	}
	return fallbackCallAdmin()
}

func callAccess() CallAccess {
	if enders := registeredCallEnders.Load(); enders != nil {
		return enders.access
	}
	return nil
}

func clearVoice(spaceID string, userIDs []string) {
	if enders := registeredCallEnders.Load(); enders != nil && enders.realtime != nil {
		enders.realtime.clearVoiceFor(spaceID, userIDs)
	}
}

func clearVoiceMember(spaceID, channelID, userID string) {
	if enders := registeredCallEnders.Load(); enders != nil && enders.realtime != nil {
		enders.realtime.clearVoiceInChannel(spaceID, channelID, userID)
	}
}

func clearVoiceRoom(spaceID, channelID string) {
	if enders := registeredCallEnders.Load(); enders != nil && enders.realtime != nil {
		enders.realtime.clearVoiceChannel(spaceID, channelID)
	}
}

func tryCallWork(ctx context.Context, what string, work func(context.Context) error) {
	tryCallWorkWithin(ctx, what, callRemovalTimeout, work)
}

func tryCallWorkWithin(ctx context.Context, what string, within time.Duration, work func(context.Context) error) {
	base := context.WithoutCancel(ctx)
	go func() {
		for attempt := 0; ; attempt++ {
			try, cancel := context.WithTimeout(base, within)
			err := work(try)
			cancel()
			if err == nil {
				return
			}
			log.Printf("calls: %s: %v", what, err)
			if attempt > 0 {
				return
			}
			time.Sleep(callRemovalRetryAfter)
		}
	}()
}

func endSpaceCallsFor(ctx context.Context, spaceID string, userIDs []string) {
	if spaceID == "" || len(userIDs) == 0 {
		return
	}
	ids := append([]string(nil), userIDs...)
	clearVoice(spaceID, ids)
	rooms := callAdmin()
	if rooms == nil {
		return
	}
	tryCallWork(ctx, "end Space calls for removed members", func(work context.Context) error {
		return rooms.removeFromRooms(work, "space:"+spaceID+":voice:", ids)
	})
}

func (s *SpacesService) endSpaceCallsFor(ctx context.Context, spaceID string, userIDs []string) {
	endSpaceCallsFor(ctx, spaceID, userIDs)
}

func endAllCallsFor(ctx context.Context, userID string) {
	rooms := callAdmin()
	if rooms == nil || userID == "" {
		return
	}
	tryCallWorkWithin(ctx, "end the calls of a closed account", callRemovalAccountTimeout, func(work context.Context) error {
		return rooms.removeFromRooms(work, "space:", []string{userID})
	})
}

func recheckSpaceCalls(ctx context.Context, spaceID string) {
	rooms, access := callAdmin(), callAccess()
	if rooms == nil || access == nil || spaceID == "" {
		return
	}
	tryCallWork(ctx, "recheck who may stay in a Space's calls", func(work context.Context) error {
		removed, err := rooms.removeUnallowed(work, "space:"+spaceID+":voice:", access)
		if len(removed) > 0 {
			clearVoice(spaceID, removed)
		}
		return err
	})
}

func (s *SpacesService) recheckSpaceCalls(ctx context.Context, spaceID string) {
	recheckSpaceCalls(ctx, spaceID)
}

// A participant can retain room access while losing a publishing source.
// Reapply the current grant both on role changes and on stale-token joins.
func (w *LiveKitRoomWatcher) applyCallGrant(ctx context.Context, access CallAccess, room, identity string) (bool, error) {
	grant, err := access.CallGrant(ctx, identity, room)
	if err != nil || !grant.Join {
		return false, err
	}
	if grant.Speak && grant.Video && grant.Screen {
		return true, nil
	}
	sources := callPublishSources(grant)
	for i, source := range sources {
		sources[i] = strings.ToUpper(source)
	}
	err = w.call(ctx, "UpdateParticipant", room, map[string]any{
		"room": room, "identity": identity,
		"permission": map[string]any{
			"can_subscribe": true, "can_publish_data": true, "can_update_metadata": true,
			"can_publish": len(sources) > 0, "can_publish_sources": sources,
		},
	}, nil)
	if err != nil {
		return false, err
	}
	latest, err := access.CallGrant(ctx, identity, room)
	return latest == grant, err
}

func (w *LiveKitRoomWatcher) removeUnallowed(ctx context.Context, prefix string, access CallAccess) ([]string, error) {
	if w == nil || access == nil {
		return nil, nil
	}
	rooms, err := w.roomsWithPrefix(ctx, prefix)
	if err != nil {
		return nil, err
	}
	var mu sync.Mutex
	var removed []string
	failed := eachCallRoom(ctx, rooms, func(ctx context.Context, room string) error {
		present, err := w.identitiesIn(ctx, room)
		if err != nil {
			return fmt.Errorf("list participants of %q: %w", room, err)
		}
		var failed error
		for identity := range present {
			allowed, err := w.applyCallGrant(ctx, access, room, identity)
			if err != nil {
				failed = fmt.Errorf("check %q in %q: %w", identity, room, err)
			}
			if allowed {
				continue
			}
			if err := w.dropFromRoom(ctx, room, identity); err != nil {
				failed = err
				continue
			}
			mu.Lock()
			removed = append(removed, identity)
			mu.Unlock()
		}
		return failed
	})
	return removed, failed
}

func (w *LiveKitRoomWatcher) checkJoined(event liveKitEvent) {
	access := callAccess()
	if w == nil || access == nil || event.Room == nil || event.Participant == nil {
		return
	}
	room, identity := event.Room.Name, event.Participant.Identity
	if room == "" || identity == "" {
		return
	}
	go func() {
		w.mu.Lock()
		base := w.ctx
		w.mu.Unlock()
		if base == nil {
			base = context.Background()
		}
		work, cancel := context.WithTimeout(base, callRemovalTimeout)
		allowed, err := w.applyCallGrant(work, access, room, identity)
		cancel()
		if err != nil {
			log.Printf("calls: check %q joining %q: %v", identity, room, err)
		}
		if allowed {
			return
		}
		// An expired grant check must not also cancel the eviction.
		evict, stop := context.WithTimeout(base, callRemovalTimeout)
		defer stop()
		if err := w.dropFromRoom(evict, room, identity); err != nil {
			log.Printf("calls: remove %q, who may not be in %q: %v", identity, room, err)
			return
		}
		if spaceID, ok := strings.CutPrefix(room, "space:"); ok {
			if at := strings.Index(spaceID, ":voice:"); at > 0 {
				clearVoice(spaceID[:at], []string{identity})
			}
		}
	}()
}

func endVoiceChannelCall(ctx context.Context, spaceID, channelID string) {
	rooms := callAdmin()
	if rooms == nil || spaceID == "" || channelID == "" {
		return
	}
	clearVoiceRoom(spaceID, channelID)
	tryCallWork(ctx, "end a deleted voice channel's call", func(work context.Context) error {
		return rooms.deleteRoomIfOpen(work, voiceRoom(spaceID, channelID))
	})
}
