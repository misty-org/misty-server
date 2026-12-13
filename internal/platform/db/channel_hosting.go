package db

import (
	"context"
	"database/sql"
	"errors"
	"sort"
	"strings"

	"github.com/lib/pq"
)

const (
	HostingModeAcceptEdits = "accept_edits"
	HostingModeSupervised  = "supervised"
	QueueRefusedHostingOff = "hosting_off"
)

var ErrChannelHostingOff = errors.New("that computer is not taking runs for this channel")

type ChannelDevice struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	OwnerUserID string `json:"owner_user_id"`
	OwnerName   string `json:"owner_name"`
	Platform    string `json:"platform"`
	Online      bool   `json:"online"`
	TakeRuns    bool   `json:"take_runs"`
	HostingMode string `json:"hosting_mode"`
	Ready       bool   `json:"ready"`
	Reason      string `json:"reason,omitempty"`
	IsDefault   bool   `json:"is_default"`
	IsOwn       bool   `json:"is_own"`
}

type ChannelDevicesResult struct {
	DefaultDeviceID string          `json:"default_device_id,omitempty"`
	EngineID        string          `json:"engine_id,omitempty"`
	Devices         []ChannelDevice `json:"devices"`
}

func cleanReadyEngines(engines []string) []string {
	seen := map[string]bool{}
	out := make([]string, 0, len(engines))
	for _, raw := range engines {
		id := strings.ToLower(strings.TrimSpace(raw))
		if id == "" || len(id) > 64 || seen[id] {
			continue
		}
		seen[id] = true
		out = append(out, id)
	}
	sort.Strings(out)
	return out
}

func engineInList(engineID string, list []string) bool {
	if engineID == "" {
		return true
	}
	want := strings.ToLower(strings.TrimSpace(engineID))
	for _, item := range list {
		if strings.ToLower(strings.TrimSpace(item)) == want {
			return true
		}
	}
	return false
}

func (db *Database) SetDeviceReadiness(ctx context.Context, connectionID, userID string, engines []string) (string, bool, error) {
	if connectionID == "" || userID == "" {
		return "", false, ErrSpaceInvalid
	}
	cleaned := cleanReadyEngines(engines)
	var deviceID string
	changed := false
	err := db.serviceTx(ctx, func(tx *sql.Tx) error {
		var prev pq.StringArray
		err := tx.QueryRowContext(ctx, `SELECT device_id,ready_engines FROM device_presence WHERE connection_id=$1 AND user_id=$2 FOR UPDATE`,
			connectionID, userID).Scan(&deviceID, &prev)
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		if len(prev) != len(cleaned) {
			changed = true
		} else {
			for i := range cleaned {
				if prev[i] != cleaned[i] {
					changed = true
					break
				}
			}
		}
		if !changed {
			return nil
		}
		_, err = tx.ExecContext(ctx, `UPDATE device_presence SET ready_engines=$2 WHERE connection_id=$1`,
			connectionID, pq.Array(cleaned))
		return err
	})
	return deviceID, changed, err
}

func (db *Database) ChannelDevices(ctx context.Context, userID, spaceID, conversationID string) (ChannelDevicesResult, error) {
	out := ChannelDevicesResult{Devices: []ChannelDevice{}}
	err := db.serviceTx(ctx, func(tx *sql.Tx) error {
		channel, err := agentChannelTx(ctx, tx, userID, spaceID, conversationID)
		if err != nil {
			return err
		}
		var defaultDevice sql.NullString
		var engineID string
		if err := tx.QueryRowContext(ctx, `SELECT c.default_device_id,COALESCE(a.engine_id,'')
			FROM space_conversations c
			LEFT JOIN space_agents a ON a.space_id=c.space_id AND a.agent_id=c.agent_id
			WHERE c.id=$1 AND c.space_id=$2`, conversationID, spaceID).Scan(&defaultDevice, &engineID); err != nil {
			return err
		}
		if defaultDevice.Valid {
			out.DefaultDeviceID = defaultDevice.String
		}
		out.EngineID = engineID

		rows, err := tx.QueryContext(ctx, `SELECT
			d.device_id, d.name, d.user_id, COALESCE(NULLIF(u.username,''), u.email, 'Member'), d.platform,
			COALESCE(h.take_runs, false), COALESCE(h.hosting_mode, 'supervised'),
			EXISTS(SELECT 1 FROM device_presence p WHERE p.user_id=d.user_id AND p.device_id=d.device_id),
			COALESCE((SELECT ARRAY_AGG(DISTINCT e) FROM device_presence p, UNNEST(p.ready_engines) e
				WHERE p.user_id=d.user_id AND p.device_id=d.device_id), '{}'::text[])
			FROM account_devices d
			JOIN users u ON u.id=d.user_id
			JOIN space_members sm ON sm.space_id=$1 AND sm.user_id=d.user_id
			LEFT JOIN space_channel_hosts h ON h.conversation_id=$2 AND h.user_id=d.user_id AND h.device_id=d.device_id
			WHERE d.platform IN ('macos', 'windows', 'linux')
			  AND (d.user_id=$3 OR COALESCE(h.take_runs, false) = true)
			ORDER BY (d.device_id = $4) DESC, (d.user_id = $3) DESC, d.name ASC`,
			spaceID, conversationID, userID, out.DefaultDeviceID)
		if err != nil {
			return err
		}
		defer rows.Close()

		type rawDevice struct {
			dev     ChannelDevice
			engines []string
		}
		raws := []rawDevice{}
		for rows.Next() {
			var r rawDevice
			var engines pq.StringArray
			if err := rows.Scan(&r.dev.ID, &r.dev.Name, &r.dev.OwnerUserID, &r.dev.OwnerName, &r.dev.Platform,
				&r.dev.TakeRuns, &r.dev.HostingMode, &r.dev.Online, &engines); err != nil {
				return err
			}
			r.engines = engines
			r.dev.IsOwn = r.dev.OwnerUserID == userID
			r.dev.IsDefault = out.DefaultDeviceID != "" && r.dev.ID == out.DefaultDeviceID
			raws = append(raws, r)
		}
		if err := rows.Err(); err != nil {
			return err
		}

		for _, r := range raws {
			dev := r.dev
			projectOK := true
			if channel.projectID != "" {
				var err error
				projectOK, err = agentProjectMemberTx(ctx, tx, dev.OwnerUserID, channel.projectID)
				if err != nil {
					return err
				}
			}
			allowed := dev.IsOwn || dev.TakeRuns
			engineOK := engineInList(engineID, r.engines)
			switch {
			case !dev.Online:
				dev.Ready = false
				dev.Reason = "offline"
			case !projectOK:
				dev.Ready = false
				dev.Reason = "not_project_member"
			case !allowed:
				dev.Ready = false
				dev.Reason = "hosting_off"
			case !engineOK:
				dev.Ready = false
				dev.Reason = "engine_not_ready"
			default:
				dev.Ready = true
			}
			out.Devices = append(out.Devices, dev)
		}
		return nil
	})
	return out, err
}

func (db *Database) SetChannelHosting(ctx context.Context, userID, spaceID, conversationID, deviceID string, takeRuns bool, hostingMode string) (ChannelDevicesResult, error) {
	if !ValidDeviceID(deviceID) {
		return ChannelDevicesResult{}, ErrSpaceInvalid
	}
	if hostingMode == "" {
		hostingMode = HostingModeSupervised
	}
	if hostingMode != HostingModeAcceptEdits && hostingMode != HostingModeSupervised {
		return ChannelDevicesResult{}, ErrSpaceInvalid
	}
	err := db.serviceTx(ctx, func(tx *sql.Tx) error {
		channel, err := agentChannelTx(ctx, tx, userID, spaceID, conversationID)
		if err != nil {
			return err
		}
		if channel.outsider {
			return ErrAgentProjectMember
		}
		var platform string
		err = tx.QueryRowContext(ctx, `SELECT platform FROM account_devices WHERE user_id=$1 AND device_id=$2`,
			userID, deviceID).Scan(&platform)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrDeviceNotFound
		}
		if err != nil {
			return err
		}
		if !computerPlatforms[platform] {
			return ErrSpaceInvalid
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO space_channel_hosts(conversation_id,space_id,user_id,device_id,take_runs,hosting_mode,updated_at)
			VALUES($1,$2,$3,$4,$5,$6,now())
			ON CONFLICT(conversation_id,user_id,device_id) DO UPDATE SET take_runs=EXCLUDED.take_runs,hosting_mode=EXCLUDED.hosting_mode,updated_at=now()`,
			conversationID, spaceID, userID, deviceID, takeRuns, hostingMode); err != nil {
			return err
		}
		if !takeRuns {
			if _, err := tx.ExecContext(ctx, `UPDATE space_conversations SET default_device_id=NULL,default_device_user_id=NULL
				WHERE id=$1 AND default_device_id=$2 AND default_device_user_id=$3`,
				conversationID, deviceID, userID); err != nil {
				return err
			}
			threads, err := queueThreadsTx(ctx, tx, `UPDATE space_agent_queue q SET target_refused='hosting_off'
				FROM space_agent_threads t
				WHERE q.thread_id=t.id AND t.conversation_id=$1 AND q.target_user_id=$2 AND q.target_device_id=$3
				  AND q.sender_user_id<>$2 AND q.target_refused IS NULL
				RETURNING q.thread_id`, conversationID, userID, deviceID)
			if err != nil {
				return err
			}
			for _, threadID := range threads {
				if err := recordAgentThreadEventTx(ctx, tx, channel, userID, "agent_thread.queue_changed", threadID, nil); err != nil {
					return err
				}
			}
		} else {
			threads, err := queueThreadsTx(ctx, tx, `UPDATE space_agent_queue q SET target_refused=NULL
				FROM space_agent_threads t
				WHERE q.thread_id=t.id AND t.conversation_id=$1 AND q.target_user_id=$2 AND q.target_device_id=$3
				  AND q.target_refused='hosting_off'
				RETURNING q.thread_id`, conversationID, userID, deviceID)
			if err != nil {
				return err
			}
			for _, threadID := range threads {
				if err := recordAgentThreadEventTx(ctx, tx, channel, userID, "agent_thread.queue_changed", threadID, nil); err != nil {
					return err
				}
			}
		}
		_, err = recordSpaceEventTx(ctx, tx, spaceID, userID, "channel.devices_changed", conversationID, map[string]any{
			"conversation_id": conversationID,
			"device_id":       deviceID,
			"take_runs":       takeRuns,
		})
		return err
	})
	if err != nil {
		return ChannelDevicesResult{}, err
	}
	return db.ChannelDevices(ctx, userID, spaceID, conversationID)
}

func (db *Database) SetChannelDefaultDevice(ctx context.Context, userID, spaceID, conversationID, deviceID string) (ChannelDevicesResult, error) {
	deviceID = strings.ToLower(strings.TrimSpace(deviceID))
	if deviceID != "" && !ValidDeviceID(deviceID) {
		return ChannelDevicesResult{}, ErrSpaceInvalid
	}
	err := db.serviceTx(ctx, func(tx *sql.Tx) error {
		channel, err := agentChannelTx(ctx, tx, userID, spaceID, conversationID)
		if err != nil {
			return err
		}
		if !channel.manage {
			return ErrSpaceForbidden
		}
		if deviceID == "" {
			if _, err := tx.ExecContext(ctx, `UPDATE space_conversations SET default_device_id=NULL,default_device_user_id=NULL WHERE id=$1`,
				conversationID); err != nil {
				return err
			}
		} else {
			var hostUserID string
			err := tx.QueryRowContext(ctx, `SELECT user_id FROM space_channel_hosts
				WHERE conversation_id=$1 AND device_id=$2 AND take_runs=true`, conversationID, deviceID).Scan(&hostUserID)
			if errors.Is(err, sql.ErrNoRows) {
				return ErrChannelHostingOff
			}
			if err != nil {
				return err
			}
			if _, err := tx.ExecContext(ctx, `UPDATE space_conversations SET default_device_id=$2,default_device_user_id=$3 WHERE id=$1`,
				conversationID, deviceID, hostUserID); err != nil {
				return err
			}
		}
		_, err = recordSpaceEventTx(ctx, tx, spaceID, userID, "channel.devices_changed", conversationID, map[string]any{
			"conversation_id":   conversationID,
			"default_device_id": deviceID,
		})
		return err
	})
	if err != nil {
		return ChannelDevicesResult{}, err
	}
	return db.ChannelDevices(ctx, userID, spaceID, conversationID)
}

func channelHostReadyTx(ctx context.Context, tx *sql.Tx, spaceID, conversationID, hostUserID, deviceID string) (bool, error) {
	var engineID, projectID string
	if err := tx.QueryRowContext(ctx, `SELECT COALESCE(a.engine_id,''),COALESCE(a.project_id,'')
		FROM space_conversations c
		LEFT JOIN space_agents a ON a.space_id=c.space_id AND a.agent_id=c.agent_id
		WHERE c.id=$1 AND c.space_id=$2`, conversationID, spaceID).Scan(&engineID, &projectID); err != nil {
		return false, err
	}
	if projectID != "" {
		ok, err := agentProjectMemberTx(ctx, tx, hostUserID, projectID)
		if err != nil || !ok {
			return false, err
		}
	}
	var engines pq.StringArray
	var online bool
	if err := tx.QueryRowContext(ctx, `SELECT
		EXISTS(SELECT 1 FROM device_presence WHERE user_id=$1 AND device_id=$2),
		COALESCE((SELECT ARRAY_AGG(DISTINCT e) FROM device_presence p, UNNEST(p.ready_engines) e
			WHERE p.user_id=$1 AND p.device_id=$2), '{}'::text[])`, hostUserID, deviceID).Scan(&online, &engines); err != nil {
		return false, err
	}
	return online && engineInList(engineID, engines), nil
}

func channelDefaultDeviceTx(ctx context.Context, tx *sql.Tx, spaceID, conversationID string) (string, string, error) {
	var deviceID, hostUserID sql.NullString
	err := tx.QueryRowContext(ctx, `SELECT c.default_device_id,c.default_device_user_id
		FROM space_conversations c
		JOIN space_channel_hosts h ON h.conversation_id=c.id AND h.device_id=c.default_device_id AND h.user_id=c.default_device_user_id
		WHERE c.id=$1 AND c.space_id=$2 AND h.take_runs=true`, conversationID, spaceID).Scan(&deviceID, &hostUserID)
	if errors.Is(err, sql.ErrNoRows) || !deviceID.Valid || !hostUserID.Valid {
		return "", "", nil
	}
	if err != nil {
		return "", "", err
	}
	ready, err := channelHostReadyTx(ctx, tx, spaceID, conversationID, hostUserID.String, deviceID.String)
	if err != nil || !ready {
		return "", "", err
	}
	return deviceID.String, hostUserID.String, nil
}
