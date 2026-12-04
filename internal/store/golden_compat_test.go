package store

// Golden compatibility fixtures for JSON written through PostgreSQL's jsonb columns.
//
// The two persisted documents pinned here are read by LATER versions, not by the
// request that wrote them:
//
//   - jobs.payload is the input to a worker that may be a different binary after a
//     rolling deploy. A payload it cannot decode is work that is retried forever.
//   - notifications.meta is rendered to a user after the fact, and the inbox is not
//     rewritten when the schema changes.
//
// Both are encoded by pgx's JSONB codec, which for map values delegates to
// encoding/json (pgtype_default.go registers JSONCodec{Marshal: json.Marshal} in
// pgx v5.11.0). The text form below is what PostgreSQL receives and parses; jsonb
// then normalises whitespace and key order, but the value's string/number semantics
// come from these bytes. Pinning the codec path rather than a hand-written
// json.Marshal call is what makes this evidence about the storage layer.
//
// The fixtures were generated under Go 1.26.11.

import (
	"encoding/json"
	"testing"

	"github.com/jackc/pgx/v5/pgtype"

	"github.com/EdisonJwa/newCloud/internal/golden"
)

// encodeJSONBText runs the same pgx plan the store uses for a $n::jsonb argument and
// returns the text form PostgreSQL parses.
func encodeJSONBText(t *testing.T, value any) []byte {
	t.Helper()
	m := pgtype.NewMap()
	plan := m.PlanEncode(pgtype.JSONBOID, pgtype.TextFormatCode, value)
	if plan == nil {
		t.Fatal("pgx has no JSONB encode plan for the payload; the storage path changed")
	}
	out, err := plan.Encode(value, nil)
	if err != nil {
		t.Fatalf("pgx JSONB encode: %v", err)
	}
	return out
}

// TestGoldenJobPayloadJSON pins an av.scan payload as pgx encodes it for jsonb.
//
// The keys are deliberately out of insertion order, one value is HTML-sensitive and
// size is an int64: key sorting, escaping and integer formatting are the three
// properties a JSON reimplementation tends to change.
func TestGoldenJobPayloadJSON(t *testing.T) {
	payload := map[string]any{
		"sha256":  "9f86d081884c7d659a2feaa0c55ad015a3bf4f1b2b0b822cd15d6c15b0f00a08",
		"node_id": "11111111-1111-1111-1111-111111111111",
		"size":    int64(1048576),
		"label":   "quarterly <2026> & final",
		"retry":   true,
	}

	body := encodeJSONBText(t, payload)
	golden.Assert(t, "store-job-payload.json", body)

	var back map[string]any
	if err := json.Unmarshal(body, &back); err != nil {
		t.Fatalf("the pinned job payload is not readable: %v", err)
	}
	if back["node_id"] != payload["node_id"] || back["sha256"] != payload["sha256"] {
		t.Fatalf("job payload did not round-trip: %v", back)
	}
	// jsonb has one number type; the worker's decode sees float64 regardless of the
	// Go type written. That is why the fixture pins the textual integer form.
	if back["size"] != float64(1048576) {
		t.Fatalf("size round-tripped as %T %v", back["size"], back["size"])
	}
}

// TestGoldenNotificationMetaJSON pins notifications.meta after marshalableMeta has
// normalised the Go integer types into the float form a jsonb round-trip produces.
func TestGoldenNotificationMetaJSON(t *testing.T) {
	meta := map[string]any{
		"actor":   "alice",
		"label":   "shared <photos> & docs",
		"count":   int(3),
		"size":    int64(1048576),
		"nested":  map[string]any{"b": 2, "a": 1},
		"deleted": nil,
	}
	body, err := json.Marshal(marshalableMeta(meta))
	if err != nil {
		t.Fatalf("marshal notification meta: %v", err)
	}
	golden.Assert(t, "store-notification-meta.json", body)

	var back map[string]any
	if err := json.Unmarshal(body, &back); err != nil {
		t.Fatalf("the pinned notification meta is not readable: %v", err)
	}
	if back["actor"] != "alice" || back["label"] != "shared <photos> & docs" {
		t.Fatalf("notification meta did not round-trip: %v", back)
	}
}
