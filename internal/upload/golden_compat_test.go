package upload

// Golden compatibility fixtures for the durable upload-session record.
//
// The record is a small JSON file written next to the staging bytes and read back by
// recovery after a restart or an upgrade. Its fields include int64 offsets, a slice
// of ranges, timestamps and two omitempty booleans, which covers every formatting
// decision encoding/json makes. A restarted binary that cannot read the old record
// discards an in-flight upload — the exact loss WC-GAP-002 exists to prevent.
//
// The fixtures were generated under Go 1.26.11.

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/EdisonJwa/newCloud/internal/golden"
)

// goldenRecord is a session with out-of-order chunks already acknowledged, the
// state most likely to be recovered after a crash.
func goldenRecord() record {
	return record{
		ID:     "0123456789abcdef0123456789abcdef",
		Owner:  "11111111-1111-1111-1111-111111111111",
		Dir:    "alice/files",
		Name:   "quarterly report <final> & signed.pdf",
		Total:  1048576,
		Offset: 65536,
		Ranges: []Range{
			{Start: 0, End: 65536},
			{Start: 131072, End: 196608},
		},
		Created:   time.Date(2026, 10, 24, 12, 0, 0, 0, time.UTC),
		Touched:   time.Date(2026, 10, 24, 12, 0, 1, 500000000, time.UTC),
		LengthSet: true,
		Partial:   true,
	}
}

// TestGoldenUploadRecord pins the bytes persist() writes.
func TestGoldenUploadRecord(t *testing.T) {
	body, err := json.Marshal(goldenRecord())
	if err != nil {
		t.Fatalf("marshal record: %v", err)
	}
	golden.Assert(t, "upload-session-record.json", body)

	// The committed file must still decode into the same session shape. A record
	// that parses into different field names or offsets would be resumed wrongly.
	var back record
	if err := json.Unmarshal(body, &back); err != nil {
		t.Fatalf("unmarshal the pinned record: %v", err)
	}
	if back.Offset != 65536 || len(back.Ranges) != 2 || !back.LengthSet || !back.Partial {
		t.Fatalf("pinned record decoded differently: %+v", back)
	}
}

// TestGoldenUploadRecordMinimal pins the zero-value form: Optional booleans are
// absent, and a nil range list is null. Recovery treats that null as [0, Offset),
// which is what keeps a record written by the older sequential-only implementation
// readable — the compatibility case this fixture protects.
func TestGoldenUploadRecordMinimal(t *testing.T) {
	r := record{
		ID:      "fedcba9876543210fedcba9876543210",
		Owner:   "11111111-1111-1111-1111-111111111111",
		Dir:     "alice",
		Name:    "plain.bin",
		Total:   1024,
		Offset:  1024,
		Created: time.Date(2026, 10, 24, 12, 0, 0, 0, time.UTC),
		Touched: time.Date(2026, 10, 24, 12, 0, 0, 0, time.UTC),
	}
	body, err := json.Marshal(r)
	if err != nil {
		t.Fatalf("marshal record: %v", err)
	}
	golden.Assert(t, "upload-session-record-minimal.json", body)
}
