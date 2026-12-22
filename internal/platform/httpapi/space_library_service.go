package api

import (
	"errors"

	"github.com/misty-org/misty-server/internal/platform/db"
)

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
