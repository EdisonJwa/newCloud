package blobstore

// Content-store throughput baseline. These numbers describe the storage primitive the upload and
// download routes sit on; HTTP-level throughput adds request parsing, authorization, gating and
// response framing on top and is not measured here.

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"testing"

	"github.com/EdisonJwa/newCloud/internal/blob/local"
)

// newBenchStore mirrors newStore without *testing.T.
func newBenchStore(b *testing.B) *Store {
	b.Helper()
	bs, err := local.New(b.TempDir())
	if err != nil {
		b.Fatal(err)
	}
	s, err := New(bs, newResolver())
	if err != nil {
		b.Fatal(err)
	}
	return s
}

func BenchmarkBlobPut(b *testing.B) {
	for _, size := range []int{1 << 20, 10 << 20} {
		b.Run(fmt.Sprintf("%dMiB", size>>20), func(b *testing.B) {
			s := newBenchStore(b)
			body := bytes.Repeat([]byte("x"), size)
			b.SetBytes(int64(size))
			b.ReportAllocs()
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				if _, err := s.Put(context.Background(), node("bench", fmt.Sprintf("f-%d", i), false), bytes.NewReader(body), int64(size)); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}

func BenchmarkBlobOpen(b *testing.B) {
	for _, size := range []int{1 << 20, 10 << 20} {
		b.Run(fmt.Sprintf("%dMiB", size>>20), func(b *testing.B) {
			s := newBenchStore(b)
			body := bytes.Repeat([]byte("y"), size)
			n := node("bench", "read", false)
			if _, err := s.Put(context.Background(), n, bytes.NewReader(body), int64(size)); err != nil {
				b.Fatal(err)
			}
			b.SetBytes(int64(size))
			b.ReportAllocs()
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				rc, err := s.Open(context.Background(), n)
				if err != nil {
					b.Fatal(err)
				}
				if _, err := io.Copy(io.Discard, rc); err != nil {
					b.Fatal(err)
				}
				rc.Close()
			}
		})
	}
}
