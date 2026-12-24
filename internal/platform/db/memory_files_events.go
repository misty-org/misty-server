package db

import (
	"context"
	"database/sql"
)

// AccountTopicMemoryFile says that a memory file changed. It carries nothing of the file, not even its name.
const AccountTopicMemoryFile = "memory_file"

// tellMemoryFileTx tells the owner's devices that a file changed. Someone else in its Space hears of it only when they
// could see the file before or can see it now.
func tellMemoryFileTx(ctx context.Context, tx *sql.Tx, before, after *MemoryFile) error {
	if err := tellMemoryOwnerTx(ctx, tx, after.OwnerUserID, after.ID); err != nil {
		return err
	}
	told := ""
	for _, file := range []*MemoryFile{before, after} {
		if file == nil || !file.IsPublic || file.SpaceID == nil || *file.SpaceID == told {
			continue
		}
		told = *file.SpaceID
		if err := tellMemoryReadersTx(ctx, tx, told, after.OwnerUserID, after.ID); err != nil {
			return err
		}
	}
	return nil
}

func tellMemoryOwnerTx(ctx context.Context, tx *sql.Tx, ownerID, fileID string) error {
	return notifyAccountEventTx(ctx, tx, AccountEvent{UserID: ownerID, Topic: AccountTopicMemoryFile, ID: fileID})
}

func tellMemoryReadersTx(ctx context.Context, tx *sql.Tx, spaceID, ownerID, fileID string) error {
	rows, err := tx.QueryContext(ctx, `SELECT user_id FROM space_members WHERE space_id=$1 AND user_id<>$2`, spaceID, ownerID)
	if err != nil {
		return err
	}
	defer rows.Close()
	readers := []string{}
	for rows.Next() {
		var reader string
		if err := rows.Scan(&reader); err != nil {
			return err
		}
		readers = append(readers, reader)
	}
	if err := rows.Err(); err != nil {
		return err
	}
	for _, reader := range readers {
		if err := notifyAccountEventTx(ctx, tx, AccountEvent{UserID: reader, Topic: AccountTopicMemoryFile, ID: fileID}); err != nil {
			return err
		}
	}
	return nil
}
