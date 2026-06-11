package shared

import (
	"bytes"
	"compress/zlib"
	"io"
	"math/rand"
	"sync"
	"testing"
)

func zlibCompress(t *testing.T, data []byte) []byte {
	t.Helper()
	var buf bytes.Buffer
	w := zlib.NewWriter(&buf)
	if _, err := w.Write(data); err != nil {
		t.Fatalf("write: %v", err)
	}
	if err := w.Close(); err != nil {
		t.Fatalf("close: %v", err)
	}
	return buf.Bytes()
}

func TestDecompressZlibSizeHints(t *testing.T) {
	payload := bytes.Repeat([]byte("the quick brown fox 0123456789 "), 4096) // ~128KB
	compressed := zlibCompress(t, payload)

	cases := []struct {
		name string
		hint int
	}{
		{"hint-zero", 0},
		{"hint-exact", len(payload)},
		{"hint-too-small", 1},
		{"hint-too-large", len(payload) * 2},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := DecompressZlib(compressed, tc.hint)
			if err != nil {
				t.Fatalf("DecompressZlib: %v", err)
			}
			if !bytes.Equal(got, payload) {
				t.Fatalf("decompressed mismatch: got %d bytes, want %d", len(got), len(payload))
			}
		})
	}
}

// TestDecompressZlibReuse exercises the reader pool across many sequential and
// concurrent calls to make sure Reset does not leak state between chunks.
func TestDecompressZlibReuse(t *testing.T) {
	payloads := make([][]byte, 8)
	compressed := make([][]byte, len(payloads))
	for i := range payloads {
		payloads[i] = bytes.Repeat([]byte{byte(i), 0xAB, 0xCD}, 1000+i*257)
		compressed[i] = zlibCompress(t, payloads[i])
	}

	var wg sync.WaitGroup
	for g := 0; g < 16; g++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := range payloads {
				got, err := DecompressZlib(compressed[i], len(payloads[i]))
				if err != nil {
					t.Errorf("DecompressZlib: %v", err)
					return
				}
				if !bytes.Equal(got, payloads[i]) {
					t.Errorf("payload %d mismatch: got %d bytes, want %d", i, len(got), len(payloads[i]))
					return
				}
			}
		}()
	}
	wg.Wait()
}

// BenchmarkDecompressZlib compares the io.ReadAll fallback (hint 0) against the
// pre-sized path (exact hint) to show the allocation reduction per chunk.
func BenchmarkDecompressZlib(b *testing.B) {
	// 32KB chunk, typical EWF chunk data size (64 sectors * 512 bytes).
	// The repeated unit is 32 bytes, so this is exactly 32KB.
	payload := bytes.Repeat([]byte("forensic-evidence-chunk-payload\n"), 1024)
	var cbuf bytes.Buffer
	w := zlib.NewWriter(&cbuf)
	_, _ = w.Write(payload)
	_ = w.Close()
	compressed := cbuf.Bytes()

	b.Run("hint-zero", func(b *testing.B) {
		b.ReportAllocs()
		for i := 0; i < b.N; i++ {
			if _, err := DecompressZlib(compressed, 0); err != nil {
				b.Fatal(err)
			}
		}
	})
	b.Run("hint-exact", func(b *testing.B) {
		b.ReportAllocs()
		for i := 0; i < b.N; i++ {
			if _, err := DecompressZlib(compressed, len(payload)); err != nil {
				b.Fatal(err)
			}
		}
	})
}

// referenceDecompressZlib is the original implementation (fresh reader +
// io.ReadAll) used as the source of truth for the differential test.
func referenceDecompressZlib(t *testing.T, val []byte) []byte {
	t.Helper()
	zr, err := zlib.NewReader(bytes.NewReader(val))
	if err != nil && err != io.EOF {
		t.Fatalf("ref new reader: %v", err)
	}
	defer func() { _ = zr.Close() }()
	out, err := io.ReadAll(zr)
	if err != nil {
		t.Fatalf("ref read: %v", err)
	}
	return out
}

// TestDecompressZlibDifferential fuzzes many payload sizes and contents through
// the pooled/pre-sized decompressor and asserts byte-for-byte equality with the
// reference implementation, across every size-hint variant. This is the
// definitive check that the optimization never alters the decompressed bytes.
func TestDecompressZlibDifferential(t *testing.T) {
	rnd := rand.New(rand.NewSource(1))

	sizes := []int{0, 1, 7, 511, 512, 513, 4095, 4096, 32 * 1024, 33 * 1024, 200 * 1024}
	for iter := 0; iter < 400; iter++ {
		size := sizes[rnd.Intn(len(sizes))]
		payload := make([]byte, size)
		// Mix compressible runs and incompressible noise so the decompressed
		// length is sometimes equal to, less than and greater than the hint.
		for i := range payload {
			if rnd.Intn(3) == 0 {
				payload[i] = byte(rnd.Intn(256))
			} else {
				payload[i] = byte(i % 7)
			}
		}
		compressed := zlibCompress(t, payload)
		want := referenceDecompressZlib(t, compressed)

		for _, hint := range []int{0, size, size / 2, size * 2, size + 1} {
			got, err := DecompressZlib(compressed, hint)
			if err != nil {
				t.Fatalf("iter=%d size=%d hint=%d: %v", iter, size, hint, err)
			}
			if !bytes.Equal(got, want) {
				t.Fatalf("iter=%d size=%d hint=%d: bytes differ (got %d, want %d)",
					iter, size, hint, len(got), len(want))
			}
		}
	}
}

func TestSkipDecompress(t *testing.T) {
	in := []byte("uncompressed")
	out, err := SkipDecompress(in, 1234)
	if err != nil {
		t.Fatalf("SkipDecompress: %v", err)
	}
	if !bytes.Equal(out, in) {
		t.Fatalf("SkipDecompress altered data: %q", out)
	}
}
