package evf2

import (
	"bytes"
	"io"
	"os"
	"path/filepath"
	"testing"
)

// writeTestEWF writes chunkCount chunks of deterministic data to a new EVF2 file
// and returns its path. maxTableLength is lowered by the caller to force splits.
func writeTestEWF(t *testing.T, chunkCount int) string {
	t.Helper()

	data := make([]byte, chunkCount*DefaultChunkSize)
	for i := range data {
		data[i] = byte((i*131 + 7) % 251)
	}

	path := filepath.Join(t.TempDir(), "cache.Ex01")
	f, err := os.Create(path)
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	creator, err := CreateEWF(f)
	if err != nil {
		t.Fatalf("CreateEWF: %v", err)
	}
	w, err := creator.Start(int64(len(data)))
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	if _, err := io.Copy(w, bytes.NewReader(data)); err != nil {
		t.Fatalf("write: %v", err)
	}
	if err := w.Close(); err != nil {
		t.Fatalf("writer close: %v", err)
	}
	if err := f.Close(); err != nil {
		t.Fatalf("file close: %v", err)
	}
	return path
}

// TestTableEntryCacheMatchesFullLoad verifies the block-cached getEntry returns
// exactly the same entries as the full-array fallback for every entry across
// multiple table sections.
func TestTableEntryCacheMatchesFullLoad(t *testing.T) {
	old := maxTableLength
	maxTableLength = 2
	defer func() { maxTableLength = old }()

	path := writeTestEWF(t, 5) // 5 chunks, maxTableLength=2 -> 3 tables (2,2,1)

	rf, err := os.Open(path)
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	defer func() {
		if err := rf.Close(); err != nil {
			t.Errorf("close: %v", err)
		}
	}()

	reader, err := OpenEWF(rf)
	if err != nil {
		t.Fatalf("OpenEWF: %v", err)
	}
	seg := reader.First
	if len(seg.Tables) < 2 {
		t.Fatalf("expected multiple tables, got %d", len(seg.Tables))
	}

	// Capture the expected entries via the full-load fallback (cache disabled).
	cache := seg.entryCache
	seg.entryCache = nil
	expected := make([][]EWFTableSectionEntry, len(seg.Tables))
	for ti, tbl := range seg.Tables {
		tbl.Entries.Data = nil
		for i := int64(0); i < int64(tbl.Header.NumEntries); i++ {
			e, err := tbl.getEntry(i)
			if err != nil {
				t.Fatalf("fallback getEntry table %d idx %d: %v", ti, i, err)
			}
			expected[ti] = append(expected[ti], e)
		}
	}

	// Now read the same entries via the block cache and compare.
	seg.entryCache = cache
	for ti, tbl := range seg.Tables {
		tbl.Entries.Data = nil // force the cache path
		for i := int64(0); i < int64(tbl.Header.NumEntries); i++ {
			got, err := tbl.getEntry(i)
			if err != nil {
				t.Fatalf("cached getEntry table %d idx %d: %v", ti, i, err)
			}
			if got != expected[ti][i] {
				t.Fatalf("entry mismatch table %d idx %d: cache=%+v full=%+v",
					ti, i, got, expected[ti][i])
			}
		}
	}
}

// TestTableEntryCacheEvictsToBound checks the cache never exceeds its block
// bound, evicts least-recently-used blocks, and returns correct block bytes on
// both miss and hit.
func TestTableEntryCacheEvictsToBound(t *testing.T) {
	const (
		bound     = 3
		blockSize = 16
	)
	c := newTableEntryCache(bound)

	data := make([]byte, 1024)
	for i := range data {
		data[i] = byte(i)
	}
	fh := bytes.NewReader(data)

	total := bound + 5
	for i := 0; i < total; i++ {
		off := int64(i * blockSize)
		got, err := c.block(fh, tableBlockKey{off: off}, blockSize)
		if err != nil {
			t.Fatalf("block %d: %v", i, err)
		}
		if !bytes.Equal(got, data[off:off+blockSize]) {
			t.Fatalf("block %d content mismatch", i)
		}
		if c.ll.Len() > bound {
			t.Fatalf("cache exceeded bound after %d inserts: len=%d", i+1, c.ll.Len())
		}
	}

	if c.ll.Len() != bound {
		t.Fatalf("expected %d blocks, got %d", bound, c.ll.Len())
	}
	// Oldest offset must be evicted; the most recent must remain.
	if _, ok := c.items[tableBlockKey{off: 0}]; ok {
		t.Fatalf("oldest block (off=0) should have been evicted")
	}
	if _, ok := c.items[tableBlockKey{off: int64((total - 1) * blockSize)}]; !ok {
		t.Fatalf("most-recent block should be present")
	}

	// A second read of a resident key is a cache hit and still correct.
	hitOff := int64((total - 1) * blockSize)
	got, err := c.block(fh, tableBlockKey{off: hitOff}, blockSize)
	if err != nil {
		t.Fatalf("hit read: %v", err)
	}
	if !bytes.Equal(got, data[hitOff:hitOff+blockSize]) {
		t.Fatalf("hit content mismatch")
	}
}
