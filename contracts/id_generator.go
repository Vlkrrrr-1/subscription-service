package contracts

// IDGenerator abstracts id creation so tests can assert exact ids
// instead of matching "any non-empty string".
type IDGenerator interface {
	NewID() string
}
