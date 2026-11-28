// Package event defines the validated usage event shared by the HTTP layer,
// the ingest queue and the store.
package event

import "time"

// MaxPerRequest is the largest number of events in one POST /v1/events request
// (api/openapi.yaml, IngestRequest.events.maxItems).
const MaxPerRequest = 1000

// Event is a usage event that passed validation (api/openapi.yaml, schema Event).
type Event struct {
	TenantID string
	// ID is the event_id, a UUID in binary form; (TenantID, ID) is the identity (ADR 0030).
	ID [16]byte
	// SubjectID is empty when the event has none.
	SubjectID string
	Meter     string
	// Quantity is within 0..2^53-1.
	Quantity int64
	// OccurredAt is in UTC with microsecond precision.
	OccurredAt time.Time
}
