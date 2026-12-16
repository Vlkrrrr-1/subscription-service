package adapters

import (
	"github.com/google/uuid"

	"github.com/Vlkrrrr-1/subscription-service/contracts"
)

// UUIDGenerator is the production contracts.IDGenerator.
type UUIDGenerator struct{}

var _ contracts.IDGenerator = UUIDGenerator{}

func (UUIDGenerator) NewID() string { return uuid.NewString() }
