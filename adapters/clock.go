package adapters

import (
	"time"

	"github.com/Vlkrrrr-1/subscription-service/contracts"
)

// SystemClock is the production contracts.Clock: the single place in the
// bounded context that reads the wall clock.
type SystemClock struct{}

var _ contracts.Clock = SystemClock{}

func (SystemClock) Now() time.Time { return time.Now().UTC() }
