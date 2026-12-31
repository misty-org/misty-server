package db

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"
	"unicode/utf8"
)

type AttachmentUpdate struct {
	DisplayName *string
	AltText     *string
	Spoiler     *bool
	DurationMs  *int
	Waveform    []int
	Transcript  *string
}

func (db *Database) UpdateMessageAttachment(ctx context.Context, userID, spaceID, attachmentID string, patch AttachmentUpdate) (*MessageAttachment, error) {
	if patch.DisplayName == nil && patch.AltText == nil && patch.Spoiler == nil && patch.DurationMs == nil && len(patch.Waveform) == 0 && patch.Transcript == nil {
		return nil, ErrLibraryInvalid
	}
	if patch.DurationMs != nil && (*patch.DurationMs < 0 || *patch.DurationMs > 600000) {
		return nil, ErrLibraryInvalid
	}
	var waveformJSON []byte
	if len(patch.Waveform) > 0 {
		if len(patch.Waveform) > 64 {
			return nil, ErrLibraryInvalid
		}
		clamped := make([]int, len(patch.Waveform))
		for i, v := range patch.Waveform {
			if v < 0 {
				v = 0
			} else if v > 100 {
				v = 100
			}
			clamped[i] = v
		}
		waveformJSON, _ = json.Marshal(clamped)
	}
	var transcript string
	if patch.Transcript != nil {
		transcript = strings.TrimSpace(*patch.Transcript)
		if utf8.RuneCountInString(transcript) > 4000 {
			return nil, ErrLibraryInvalid
		}
	}
	var displayName string
	if patch.DisplayName != nil {
		displayName = strings.TrimSpace(*patch.DisplayName)
		if displayName == "" || utf8.RuneCountInString(displayName) > 255 || strings.ContainsAny(displayName, "/\\\x00") {
			return nil, ErrLibraryInvalid
		}
	}
	var altText string
	if patch.AltText != nil {
		altText = strings.TrimSpace(*patch.AltText)
		if utf8.RuneCountInString(altText) > 1000 {
			return nil, ErrLibraryInvalid
		}
	}
	out := &MessageAttachment{}
	err := db.SpaceTx(ctx, func(tx *sql.Tx) error {
		var messageID, uploaderID, currentName, currentAlt, currentTranscript string
		var currentSpoiler bool
		var currentDuration sql.NullInt64
		var currentWaveform []byte
		err := tx.QueryRowContext(ctx, `SELECT COALESCE(message_id,''),uploader_user_id,display_name,alt_text,spoiler,duration_ms,waveform,transcript
			FROM space_message_attachments
			WHERE id=$1 AND space_id=$2 AND lifecycle_state='ready' FOR UPDATE`, attachmentID, spaceID).
			Scan(&messageID, &uploaderID, &currentName, &currentAlt, &currentSpoiler, &currentDuration, &currentWaveform, &currentTranscript)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrLibraryNotFound
		}
		if err != nil {
			return err
		}
		conversationID := ""
		if messageID == "" {
			if uploaderID != userID {
				return ErrLibraryForbidden
			}
			if _, err := requireSpaceMemberTx(ctx, tx, spaceID, userID); err != nil {
				return ErrLibraryForbidden
			}
		} else {
			if patch.DisplayName != nil {
				return ErrLibraryInvalid
			}
			var senderID string
			if err := tx.QueryRowContext(ctx, `SELECT COALESCE(conversation_id,''),sender_user_id
				FROM space_messages WHERE id=$1 AND space_id=$2`, messageID, spaceID).
				Scan(&conversationID, &senderID); errors.Is(err, sql.ErrNoRows) {
				return ErrLibraryNotFound
			} else if err != nil {
				return err
			}
			permissions, err := messagePermissionsTx(ctx, tx, userID, spaceID, conversationID)
			if err != nil {
				return ErrLibraryForbidden
			}
			if !permissions.Has(PermissionMessagesRead) {
				return ErrLibraryForbidden
			}
			isAuthor := senderID == userID || uploaderID == userID
			if isAuthor && !permissions.Has(PermissionMessagesWrite) && !permissions.Has(PermissionMessagesManage) {
				return ErrLibraryForbidden
			}
			if !isAuthor && !permissions.Has(PermissionMessagesManage) {
				return ErrLibraryForbidden
			}
		}
		nextName := currentName
		if patch.DisplayName != nil {
			nextName = displayName
		}
		nextAlt := currentAlt
		if patch.AltText != nil {
			nextAlt = altText
		}
		nextSpoiler := currentSpoiler
		if patch.Spoiler != nil {
			nextSpoiler = *patch.Spoiler
		}
		var nextDuration any
		if currentDuration.Valid {
			nextDuration = int(currentDuration.Int64)
		}
		if patch.DurationMs != nil {
			nextDuration = *patch.DurationMs
		}
		var nextWaveform any
		if len(currentWaveform) > 0 {
			nextWaveform = currentWaveform
		}
		if len(waveformJSON) > 0 {
			nextWaveform = waveformJSON
		}
		nextTranscript := currentTranscript
		if patch.Transcript != nil {
			nextTranscript = transcript
		}
		if _, err := tx.ExecContext(ctx, `UPDATE space_message_attachments
			SET display_name=$1,alt_text=$2,spoiler=$3,duration_ms=$4,waveform=$5,transcript=$6 WHERE id=$7`,
			nextName, nextAlt, nextSpoiler, nextDuration, nextWaveform, nextTranscript, attachmentID); err != nil {
			return err
		}
		if err := scanMessageAttachment(tx.QueryRowContext(ctx, messageAttachmentSelect+` WHERE a.id=$1`, attachmentID), out); err != nil {
			return err
		}
		if messageID != "" {
			if _, err := recordSpaceEventTx(ctx, tx, spaceID, userID, "message.attachment_updated", messageID, map[string]any{
				"conversation_id": conversationID,
				"message_id":      messageID,
				"attachment":      out,
			}); err != nil {
				return err
			}
		}
		return nil
	})
	return out, err
}
