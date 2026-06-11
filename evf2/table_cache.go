package evf2

import (
	"container/list"
	"encoding/binary"
	"io"
	"sync"
)

const (
	// tableEntryBlockSize is the granularity at which table-entry bytes are read
	// and cached. 1MB holds 65536 entries and coalesces well over the 1MB source
	// pages underneath. It is a multiple of tableEntrySize, so an entry never
	// straddles a block boundary.
	tableEntryBlockSize = 1 << 20

	// tableEntryCacheMaxBlocks bounds the shared cache to 32MB (32 x 1MB),
	// independent of image size. It replaces caching a full decoded entry array
	// per table section, which grew with the number of chunks (image size).
	tableEntryCacheMaxBlocks = 32
)

// tableEntrySize is the on-disk size of one EWFTableSectionEntry (DataOffset
// uint64 + Size uint32 + DataFlags uint32). Derived from the struct so it can
// never drift from the wire layout.
var tableEntrySize = int64(binary.Size(EWFTableSectionEntry{}))

// tableBlockKey identifies one cached block. The segment number disambiguates
// equal offsets across segment files that share a single reader-wide cache.
type tableBlockKey struct {
	seg int
	off int64
}

type tableBlockEntry struct {
	key  tableBlockKey
	data []byte
}

// tableEntryCache is a bounded LRU of fixed-size raw blocks of table-entry
// bytes, shared by every table section of one EWFReader. Entries are decoded
// on demand from these blocks instead of materializing a full per-table array,
// so the chunk-lookup memory stays bounded regardless of image size.
type tableEntryCache struct {
	mu        sync.Mutex
	ll        *list.List
	items     map[tableBlockKey]*list.Element
	maxBlocks int
}

func newTableEntryCache(maxBlocks int) *tableEntryCache {
	if maxBlocks <= 0 {
		maxBlocks = tableEntryCacheMaxBlocks
	}
	return &tableEntryCache{
		ll:        list.New(),
		items:     make(map[tableBlockKey]*list.Element, maxBlocks),
		maxBlocks: maxBlocks,
	}
}

// block returns the cached block for key, filling it on a miss by reading
// fillLen bytes at key.off from fh. fh access and cache mutation are serialized,
// and the caller's seek position is preserved so the subsequent chunk read is
// unaffected.
func (c *tableEntryCache) block(fh io.ReadSeeker, key tableBlockKey, fillLen int) ([]byte, error) {
	c.mu.Lock()
	defer c.mu.Unlock()

	if el, ok := c.items[key]; ok {
		c.ll.MoveToFront(el)
		return el.Value.(*tableBlockEntry).data, nil
	}

	cpos, err := fh.Seek(0, io.SeekCurrent)
	if err != nil {
		return nil, err
	}
	if _, err := fh.Seek(key.off, io.SeekStart); err != nil {
		return nil, err
	}
	data := make([]byte, fillLen)
	_, rerr := io.ReadFull(fh, data)
	if _, serr := fh.Seek(cpos, io.SeekStart); serr != nil && rerr == nil {
		rerr = serr
	}
	if rerr != nil {
		return nil, rerr
	}

	el := c.ll.PushFront(&tableBlockEntry{key: key, data: data})
	c.items[key] = el
	for c.ll.Len() > c.maxBlocks {
		oldest := c.ll.Back()
		if oldest == nil {
			break
		}
		c.ll.Remove(oldest)
		delete(c.items, oldest.Value.(*tableBlockEntry).key)
	}

	return data, nil
}
