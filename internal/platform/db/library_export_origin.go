package db

import (
	"context"
	"database/sql"
	"errors"
)

func requireLibraryExportOriginTx(ctx context.Context, tx *sql.Tx, actor string, a Artifact, v ArtifactVersion) error {
	var thread string
	if err := tx.QueryRowContext(ctx, `SELECT saved_by_thread_id FROM space_artifact_versions WHERE space_id=$1 AND artifact_id=$2 AND version=$3 FOR SHARE`, a.SpaceID, a.ID, v.Version).Scan(&thread); err != nil {
		return err
	}
	if err := requireVisibleArtifactAgentsTx(ctx, tx, actor, a.SpaceID, a.AgentID, v.SavedByAgentID); err != nil {
		return err
	}
	for _, id := range []string{a.ThreadID, thread} {
		if id == "" {
			continue
		}
		space, conversation, err := agentThreadPlaceTx(ctx, tx, id)
		if errors.Is(err, ErrSpaceNotFound) {
			return ErrLibraryForbidden
		}
		if err != nil {
			return err
		}
		if space != a.SpaceID || personalChannel(conversation) {
			return ErrLibraryForbidden
		}
		channel, _, err := agentThreadAccessTx(ctx, tx, actor, space, conversation, id, true)
		if err != nil || channel.outsider {
			return ErrLibraryForbidden
		}
	}
	return nil
}

func requireVisibleArtifactAgentsTx(ctx context.Context, tx *sql.Tx, actor, space string, agents ...string) error {
	for _, id := range agents {
		if id == "" {
			continue
		}
		var allowed bool
		err := tx.QueryRowContext(ctx, `SELECT visibility='public' OR ($3<>'' AND COALESCE(private_viewer_id=$3,false))
            FROM space_agents WHERE space_id=$1 AND agent_id=$2 FOR SHARE`, space, id, actor).Scan(&allowed)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		if !allowed {
			return ErrLibraryForbidden
		}
	}
	return nil
}
