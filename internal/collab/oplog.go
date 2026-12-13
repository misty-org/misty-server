package collab

import (
	"encoding/json"

	"github.com/misty-org/misty-server/internal/collab/presence"
	"github.com/misty-org/misty-server/internal/collab/wire"
)

const (
	maxOpLogEntries  = 5000
	maxOpPayloadSize = 2 * 1024 * 1024
)

type opLogEntry struct {
	Seq     int64           `json:"seq"`
	Conn    string          `json:"conn"`
	Payload json.RawMessage `json:"payload"`
}

type opLogRoom struct {
	seq          int64
	snapshotSeq  int64
	snapshotData string
	ops          []opLogEntry
	writer       *Session
}

func (r *Room) isOpLog() bool { return r.rec.Options.Mode == "oplog" }

func (r *Room) loadOpLog() {
	r.oplog = &opLogRoom{}
}

func (r *Room) joinOpLog(s *Session) {
	if r.oplog.snapshotData != "" {
		r.Send(s, wire.TextFrame(map[string]any{
			"type": "oplog_snapshot",
			"seq":  r.oplog.snapshotSeq,
			"data": r.oplog.snapshotData,
		}))
	}
	if len(r.oplog.ops) > 0 {
		r.Send(s, wire.TextFrame(map[string]any{
			"type": "oplog_ops",
			"ops":  r.oplog.ops,
		}))
	}
	r.Send(s, wire.TextFrame(map[string]any{
		"type": "oplog_synced",
		"seq":  r.oplog.seq,
	}))
	if states := r.presence.All(); states != nil {
		r.Send(s, wire.AwarenessFrame(states))
	}
	if r.oplog.writer == nil && !s.ReadOnly() {
		r.oplog.writer = s
		r.tellOpLogWriter()
	} else {
		r.Send(s, r.opLogWriterFrame(s))
	}
}

func (r *Room) leaveOpLog(s *Session) {
	if removal := r.presence.Leave(s.ID()); removal != nil {
		r.Broadcast(wire.AwarenessFrame(removal), nil)
	}
	if r.oplog.writer == s {
		r.oplog.writer = nil
		for _, peer := range r.sessions {
			if !peer.ReadOnly() {
				r.oplog.writer = peer
				break
			}
		}
		r.tellOpLogWriter()
	}
}

func (r *Room) opLogWriterFrame(s *Session) wire.Frame {
	return wire.TextFrame(map[string]any{
		"type":       "oplog_writer",
		"writer":     r.oplog.writer == s,
		"has_writer": r.oplog.writer != nil,
	})
}

func (r *Room) tellOpLogWriter() {
	for _, s := range r.sessions {
		r.Send(s, r.opLogWriterFrame(s))
	}
}

func (r *Room) receiveOpLog(s *Session, frame wire.Frame) {
	if !frame.Text {
		kind, payload, err := wire.Kind(frame.Data)
		if err != nil {
			r.drop(s, wire.CloseBadFrame, "the frame could not be read")
			return
		}
		switch kind {
		case wire.MessageAwareness:
			update, err := wire.AwarenessPayload(payload)
			if err != nil {
				r.drop(s, wire.CloseBadFrame, "the awareness update could not be read")
				return
			}
			relay, err := r.presence.Apply(presence.Owner{Conn: s.ID(), Person: s.Actor()}, s.grant.Who.Identity, update)
			if err != nil {
				r.drop(s, wire.CloseBadFrame, "the awareness update could not be read")
				return
			}
			if relay != nil {
				r.Broadcast(wire.AwarenessFrame(relay), s)
			}
		case wire.MessageAwarenessQuery:
			if states := r.presence.All(); states != nil {
				r.Send(s, wire.AwarenessFrame(states))
			}
		default:
			r.drop(s, wire.CloseBadFrame, "unknown message type for oplog room")
		}
		return
	}

	var envelope struct {
		Type    string          `json:"type"`
		Ref     string          `json:"ref"`
		Payload json.RawMessage `json:"payload"`
		Covers  int64           `json:"covers"`
		Data    string          `json:"data"`
	}
	if json.Unmarshal(frame.Data, &envelope) != nil {
		r.drop(s, wire.CloseBadFrame, "the oplog message could not be read")
		return
	}

	switch envelope.Type {
	case "oplog_append":
		if s.ReadOnly() {
			if !s.toldReadOnly {
				s.toldReadOnly = true
				r.Send(s, wire.Error("read_only", "this connection can only view the room"))
			}
			return
		}
		if len(envelope.Payload) == 0 || len(envelope.Payload) > maxOpPayloadSize {
			r.drop(s, wire.CloseBadFrame, "the operation payload is invalid")
			return
		}
		r.oplog.seq++
		entry := opLogEntry{
			Seq:     r.oplog.seq,
			Conn:    s.ID(),
			Payload: append(json.RawMessage(nil), envelope.Payload...),
		}
		r.oplog.ops = append(r.oplog.ops, entry)
		if len(r.oplog.ops) > maxOpLogEntries {
			r.oplog.ops = r.oplog.ops[len(r.oplog.ops)-maxOpLogEntries:]
		}
		r.lastEditor = s.Actor()
		ack := map[string]any{"type": "oplog_ack", "seq": entry.Seq}
		if envelope.Ref != "" {
			ack["ref"] = envelope.Ref
		}
		r.Send(s, wire.TextFrame(ack))
		r.Broadcast(wire.TextFrame(map[string]any{
			"type":    "oplog_op",
			"seq":     entry.Seq,
			"conn":    entry.Conn,
			"payload": entry.Payload,
		}), s)

	case "oplog_snapshot":
		if s.ReadOnly() {
			r.Send(s, wire.Error("read_only", "this connection can only view the room"))
			return
		}
		if envelope.Covers < r.oplog.snapshotSeq || envelope.Covers > r.oplog.seq || envelope.Data == "" {
			r.Send(s, wire.Error("invalid_snapshot", "the snapshot sequence is out of range"))
			return
		}
		r.oplog.snapshotSeq = envelope.Covers
		r.oplog.snapshotData = envelope.Data
		kept := r.oplog.ops[:0]
		for _, op := range r.oplog.ops {
			if op.Seq > envelope.Covers {
				kept = append(kept, op)
			}
		}
		r.oplog.ops = kept
		r.Send(s, wire.TextFrame(map[string]any{
			"type":   "oplog_snapshot_saved",
			"covers": envelope.Covers,
		}))

	default:
		r.drop(s, wire.CloseBadFrame, "unknown oplog message type")
	}
}
