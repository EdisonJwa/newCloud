package av

// Read-gate overhead. Every local byte route performs one verdict lookup when scanning is enabled,
// so this benchmark is the number an operator pays per download for the security guarantee. Run it
// before and after any change to the gate's storage or policy path.

import (
	"context"
	"testing"

	"github.com/EdisonJwa/newCloud/internal/store"
)

func benchGate(b *testing.B, state store.ScanState) {
	b.Helper()
	m := store.NewMemory()
	var hash [32]byte
	hash[0] = 0x5a
	if err := m.WithTx(context.Background(), func(ctx context.Context, tx store.Tx) error {
		return tx.SetBlobScan(ctx, store.ScanRecord{
			Hash: hash, Size: 1024, State: state, Complete: true,
			ScannedBytes: 1024, Engine: "bench",
		})
	}); err != nil {
		b.Fatal(err)
	}
	g := NewGate(m, Policy{Enabled: true, OnUnscanned: AccessDeny})
	ctx := context.Background()

	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if err := g.AllowHash(ctx, hash); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkGateAllowHashClean(b *testing.B) { benchGate(b, store.ScanClean) }
func BenchmarkGateAllowHashPending(b *testing.B) {
	// The refusal path allocates a BlockedError; measure it separately so the clean number is the
	// steady-state cost and the refusal cost is not hidden inside it.
	m := store.NewMemory()
	var hash [32]byte
	hash[0] = 0x5b
	g := NewGate(m, Policy{Enabled: true, OnUnscanned: AccessDeny})
	ctx := context.Background()
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if err := g.AllowHash(ctx, hash); err == nil {
			b.Fatal("pending content was allowed")
		}
	}
}
