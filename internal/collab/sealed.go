package collab

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/misty-org/misty-server/internal/collab/admit"
	"github.com/misty-org/misty-server/internal/collab/wire"
	"github.com/misty-org/misty-server/internal/projectrepo"
)

const (
	MaxSealedUpdateBytes    = 1 << 20
	MaxSealedSnapshotBytes  = MaxDocumentBytes + 64*1024
	MaxSealedAwarenessBytes = 64 * 1024
	sealedBatchBytes        = 2 << 20
	sealedStoreBound        = 15 * time.Second
)

var ErrSealedEpoch = errors.New("collab: sealed under a key the Project no longer takes")

type SealedUpdate struct {
	ID     int64  `json:"id"`
	Sealed []byte `json:"sealed"`
}

type SealedSnapshot struct {
	Covers int64  `json:"covers"`
	Sealed []byte `json:"sealed"`
}

type SealedState struct {
	Snapshot *SealedSnapshot
	Updates  []SealedUpdate
}

type SealedEpochs struct {
	Min     uint64
	Current uint64
}

func (e SealedEpochs) Takes(epoch uint64) bool { return epoch >= e.Min && epoch <= e.Current }

type SealedStore interface {
	SealedState(ctx context.Context, roomID string) (SealedState, error)
	AppendSealed(ctx context.Context, roomID, projectID string, epoch uint64, sealed []byte) (int64, error)
	PutSealedSnapshot(ctx context.Context, roomID, projectID string, covers int64, epoch uint64, sealed []byte) error
	SealedEpochs(ctx context.Context, projectID string) (SealedEpochs, error)
}

type sealedRoom struct {
	epochs    SealedEpochs
	awareness map[string][]byte
	writer    *Session
}

type sealedMessage struct {
	Type   string `json:"type"`
	Sealed []byte `json:"sealed"`
	Covers int64  `json:"covers"`
}

func sealedError(code, of, message string) wire.Frame {
	return wire.TextFrame(map[string]string{"type": "error", "code": code, "of": of, "message": message})
}

func (r *Room) isSealed() bool { return r.rec.Options.Sealed }

func (r *Room) loadSealed(ctx context.Context) error {
	if r.rooms.sealed == nil {
		return admit.Refuse(wire.CloseForbidden, "sealed rooms aren't open here")
	}
	epochs, err := r.rooms.sealed.SealedEpochs(ctx, r.rec.Options.Project)
	if err != nil {
		return err
	}
	r.sealed = &sealedRoom{epochs: epochs, awareness: map[string][]byte{}}
	return nil
}

func (r *Room) refreshEpochs() {
	ctx, cancel := context.WithTimeout(context.Background(), sealedStoreBound)
	defer cancel()
	epochs, err := r.rooms.sealed.SealedEpochs(ctx, r.rec.Options.Project)
	if err != nil {
		r.log("sealed_epochs_failed", map[string]any{"error": err.Error()})
		return
	}
	r.Do(func() {
		if r.sealed != nil {
			r.sealed.epochs = epochs
		}
	})
}

func sealedEpoch(sealed []byte) (uint64, bool) {
	return projectrepo.RoomEpoch(sealed)
}

func (r *Room) joinSealed(s *Session) bool {
	ctx, cancel := context.WithTimeout(context.Background(), sealedStoreBound)
	defer cancel()
	state, err := r.rooms.sealed.SealedState(ctx, r.rec.ID)
	if err != nil {
		r.log("sealed_state_failed", map[string]any{"error": err.Error()})
		return false
	}
	newest := int64(0)
	if state.Snapshot != nil {
		newest = state.Snapshot.Covers
		r.Send(s, wire.TextFrame(map[string]any{"type": "sealed_snapshot", "covers": state.Snapshot.Covers, "sealed": state.Snapshot.Sealed}))
	}
	batch := []SealedUpdate{}
	size := 0
	flush := func() {
		if len(batch) == 0 {
			return
		}
		r.Send(s, wire.TextFrame(map[string]any{"type": "sealed_updates", "updates": batch}))
		batch, size = []SealedUpdate{}, 0
	}
	for _, update := range state.Updates {
		if size+len(update.Sealed) > sealedBatchBytes {
			flush()
		}
		batch = append(batch, update)
		size += len(update.Sealed)
		newest = max(newest, update.ID)
	}
	flush()
	r.Send(s, wire.TextFrame(map[string]any{"type": "sealed_synced", "newest": newest}))
	for conn, sealed := range r.sealed.awareness {
		r.Send(s, wire.TextFrame(map[string]any{"type": "sealed_awareness", "conn": conn, "sealed": sealed}))
	}
	if r.sealed.writer == nil && !s.ReadOnly() {
		r.sealed.writer = s
		r.tellWriter(s)
		for _, other := range r.sessions {
			if other != s {
				r.tellWriter(other)
			}
		}
		return true
	}
	r.tellWriter(s)
	return true
}

func (r *Room) tellWriter(s *Session) {
	r.Send(s, wire.TextFrame(map[string]any{"type": "sealed_writer", "writer": r.sealed.writer == s, "has_writer": r.sealed.writer != nil}))
}

func (r *Room) leaveSealed(s *Session) {
	delete(r.sealed.awareness, s.ID())
	r.Broadcast(wire.TextFrame(map[string]any{"type": "sealed_left", "conn": s.ID()}), nil)
	if r.sealed.writer != s {
		return
	}
	r.sealed.writer = nil
	for _, other := range r.sessions {
		if !other.ReadOnly() {
			r.sealed.writer = other
			break
		}
	}
	for _, other := range r.sessions {
		r.tellWriter(other)
	}
}

func (r *Room) receiveSealed(s *Session, frame wire.Frame) {
	if !frame.Text || !json.Valid(frame.Data) {
		r.drop(s, wire.CloseBadFrame, "a sealed room takes only sealed messages")
		return
	}
	var message sealedMessage
	if json.Unmarshal(frame.Data, &message) != nil {
		r.drop(s, wire.CloseBadFrame, "the sealed message could not be read")
		return
	}
	epoch, ok := sealedEpoch(message.Sealed)
	if !ok {
		r.drop(s, wire.CloseBadFrame, "the message isn't sealed")
		return
	}
	switch message.Type {
	case "sealed_update":
		r.sealedUpdate(s, epoch, message.Sealed)
	case "sealed_snapshot":
		r.sealedSnapshot(s, epoch, message.Covers, message.Sealed)
	case "sealed_awareness":
		if len(message.Sealed) > MaxSealedAwarenessBytes {
			r.drop(s, wire.CloseTooLarge, "the awareness update is too large")
			return
		}
		if !r.sealed.epochs.Takes(epoch) {
			r.Send(s, sealedError("epoch_refused", "awareness", "the awareness update was sealed under a key the Project no longer takes"))
			return
		}
		r.sealed.awareness[s.ID()] = message.Sealed
		r.Broadcast(wire.TextFrame(map[string]any{"type": "sealed_awareness", "conn": s.ID(), "sealed": message.Sealed}), s)
	default:
		r.Send(s, wire.Error("unknown_message", "a sealed room doesn't know that message"))
	}
}

func (r *Room) readOnlySaid(s *Session, of string) bool {
	if !s.ReadOnly() {
		return false
	}
	r.Send(s, sealedError("read_only", of, "this connection can only view the room"))
	return true
}

func (r *Room) sealedUpdate(s *Session, epoch uint64, sealed []byte) {
	if r.readOnlySaid(s, "update") {
		return
	}
	if len(sealed) > MaxSealedUpdateBytes {
		r.drop(s, wire.CloseTooLarge, "the update is too large")
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), sealedStoreBound)
	defer cancel()
	id, err := r.rooms.sealed.AppendSealed(ctx, r.rec.ID, r.rec.Options.Project, epoch, sealed)
	if errors.Is(err, ErrSealedEpoch) {
		r.Send(s, sealedError("epoch_refused", "update", "the update was sealed under a key the Project no longer takes"))
		go r.refreshEpochs()
		return
	}
	if err != nil {
		r.log("sealed_append_failed", map[string]any{"error": err.Error()})
		r.Send(s, sealedError("save_failed", "update", "the update couldn't be kept"))
		return
	}
	r.lastEditor = s.Actor()
	r.Send(s, wire.TextFrame(map[string]any{"type": "sealed_ack", "id": id}))
	r.Broadcast(wire.TextFrame(map[string]any{"type": "sealed_update", "id": id, "sealed": sealed}), s)
}

func (r *Room) sealedSnapshot(s *Session, epoch uint64, covers int64, sealed []byte) {
	if r.readOnlySaid(s, "snapshot") {
		return
	}
	if len(sealed) > MaxSealedSnapshotBytes {
		r.Send(s, sealedError("too_large", "snapshot", "the snapshot is larger than a room keeps"))
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), sealedStoreBound)
	defer cancel()
	err := r.rooms.sealed.PutSealedSnapshot(ctx, r.rec.ID, r.rec.Options.Project, covers, epoch, sealed)
	switch {
	case errors.Is(err, ErrSealedEpoch):
		r.Send(s, sealedError("epoch_refused", "snapshot", "the snapshot was sealed under a key the Project no longer takes"))
		go r.refreshEpochs()
	case err != nil:
		r.Send(s, sealedError("snapshot_refused", "snapshot", "the snapshot wasn't kept"))
	default:
		r.Send(s, wire.TextFrame(map[string]any{"type": "sealed_snapshot_saved", "covers": covers}))
	}
}
