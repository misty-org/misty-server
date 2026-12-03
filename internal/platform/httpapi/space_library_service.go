package api

import (
	"errors"
	"strings"

	"github.com/misty-org/misty-server/internal/platform/db"
)

func (s *SpaceLibraryService) transferPurposeEnabled(purpose UploadPurpose) bool {
	if purpose == UploadPurposeNoteAttachment {
		return s.NoteAssetsEnabled
	}
	if purpose == UploadPurposeArtifact {
		return false
	}
	return s.UploadPurposeEnabled(purpose)
}

func IsJournalAssetPurpose(purpose UploadPurpose) bool {
	return purpose == UploadPurposeNoteAttachment
}

var noteAssetMIMETypes = map[string]bool{
	"image/avif":               true,
	"image/bmp":                true,
	"image/gif":                true,
	"image/jpeg":               true,
	"image/png":                true,
	"image/webp":               true,
	"image/x-icon":             true,
	"image/vnd.microsoft.icon": true,
}

func SupportedNoteAssetMIME(value string) bool {
	value = strings.ToLower(strings.TrimSpace(strings.Split(value, ";")[0]))
	return noteAssetMIMETypes[value]
}

func NewSpaceLibraryService(database *db.Database, store LibraryObjectStore, limits UploadLimits) (*SpaceLibraryService, error) {
	if database == nil || store == nil {
		return nil, errors.New("Library database and permanent object store are required")
	}
	if err := limits.Validate(); err != nil {
		return nil, err
	}
	service := &SpaceLibraryService{
		database: database, Store: store, UploadLimits: limits,
		egress: NewEgressGuard(DefaultEgressBudget()),
	}
	if err := service.ConfigureTransfers(DefaultTransferTTLs()); err != nil {
		return nil, err
	}
	return service, nil
}

func (s *SpaceLibraryService) SetEgressBudget(budget EgressBudget) {
	s.egress = NewEgressGuard(budget)
}
