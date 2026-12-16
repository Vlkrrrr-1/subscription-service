package contracts

import "time"

// Clock abstracts "now" so time-dependent logic is deterministic in
// tests. Production code injects a real clock; domain methods receive
// time as an argument and never call time.Now() themselves.
type Clock interface {
	Now() time.Time
}
