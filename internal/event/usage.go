package event

import "time"

// Granularity is the bucket size of GET /v1/usage (api/openapi.yaml, Granularity).
type Granularity string

// Granularities. All bucket boundaries are UTC (ADR 0033).
const (
	Hour  Granularity = "hour"
	Day   Granularity = "day"
	Month Granularity = "month"
)

// Bucket is one non-empty usage bucket.
type Bucket struct {
	// Start is the UTC start of the bucket.
	Start time.Time
	// Quantity is the sum of the event quantities as decimal integer digits. The database
	// column is numeric, so the sum may exceed int64; it is carried as text, never as a float.
	Quantity string
	// Events is the number of distinct events in the bucket.
	Events int64
}
