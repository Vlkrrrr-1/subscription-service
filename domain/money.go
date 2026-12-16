package domain

// Money is a monetary amount in integer minor units (cents).
//
// Financial math must never use float64: binary floats cannot represent
// most decimal fractions exactly, and the rounding drift silently leaks
// cents at scale. All layers — domain, contracts, persistence, and the
// wire format towards the billing API — carry money as int64 cents.
type Money int64
