package shared

import (
	"bytes"
	"compress/bzip2"
	"compress/zlib"
	"io"
	"sync"
)

// Decompressor decompresses val and returns the uncompressed bytes.
//
// sizeHint is the expected uncompressed length in bytes (the EWF chunk data
// size). When > 0 it is used to allocate the output buffer up front so the
// common case of fixed-size chunks performs a single allocation instead of the
// repeated doubling that io.ReadAll does. A hint of 0 means "unknown" and falls
// back to io.ReadAll. The hint is only an optimization: the returned slice is
// always sized to the actual decompressed length.
type Decompressor func(val []byte, sizeHint int) ([]byte, error)

func SkipDecompress(val []byte, _ int) ([]byte, error) {
	return val, nil
}

func DecompressBZip2(val []byte, sizeHint int) ([]byte, error) {
	zr := bzip2.NewReader(bytes.NewReader(val))

	return readAll(zr, sizeHint)
}

// zlibReaderPool reuses zlib readers across calls. A zlib reader retains a 32KB
// decompression window; reusing it via Reset avoids reallocating that window
// (and the rest of the flate state) for every chunk.
var zlibReaderPool sync.Pool

func DecompressZlib(val []byte, sizeHint int) ([]byte, error) {
	br := bytes.NewReader(val)

	var zr io.ReadCloser
	if v := zlibReaderPool.Get(); v != nil {
		zr = v.(io.ReadCloser)
		// Tolerate io.EOF exactly like the cold zlib.NewReader path below so
		// that empty/degenerate inputs behave identically whether or not the
		// reader came from the pool. Any other error means the reader is in an
		// unknown state, so drop it instead of returning it to the pool.
		if err := zr.(zlib.Resetter).Reset(br, nil); err != nil && err != io.EOF {
			return nil, err
		}
	} else {
		var err error
		zr, err = zlib.NewReader(br)
		if err != nil && err != io.EOF {
			return nil, err
		}
	}
	defer func() {
		_ = zr.Close()
		zlibReaderPool.Put(zr)
	}()

	return readAll(zr, sizeHint)
}

// readAll drains r. When sizeHint > 0 it allocates the destination once at the
// hinted size and reads into it directly. EWF chunks are a fixed uncompressed
// size, so the common case fills the buffer exactly with a single allocation
// and no reslicing/growth. A short final chunk simply returns a shorter slice,
// and a stream that unexpectedly exceeds the hint falls back to growth.
func readAll(r io.Reader, sizeHint int) ([]byte, error) {
	if sizeHint <= 0 {
		return io.ReadAll(r)
	}

	buf := make([]byte, sizeHint)
	n := 0
	for n < len(buf) {
		m, err := r.Read(buf[n:])
		n += m
		if err != nil {
			if err == io.EOF {
				return buf[:n], nil
			}
			return buf[:n], err
		}
	}

	// The buffer filled to the hint. Probe for any data beyond it. In the
	// common case the stream is exactly sizeHint and this returns EOF with no
	// further allocation.
	var probe [1]byte
	m, err := r.Read(probe[:])
	if m == 0 {
		if err == nil || err == io.EOF {
			return buf, nil
		}
		return buf, err
	}

	// Stream is larger than the hint (unexpected for EWF); read the remainder.
	rest, restErr := io.ReadAll(r)
	out := make([]byte, 0, len(buf)+1+len(rest))
	out = append(out, buf...)
	out = append(out, probe[0])
	out = append(out, rest...)
	return out, restErr
}

type ZlibCompressor struct {
	mu sync.Mutex

	buf *bytes.Buffer
	wr  *zlib.Writer
}

func NewZlibCompressor() (*ZlibCompressor, error) {
	buf := bytes.NewBuffer(nil)
	wr, err := zlib.NewWriterLevel(buf, zlib.BestCompression)
	if err != nil {
		return nil, err
	}
	return &ZlibCompressor{
		buf: buf,
		wr:  wr,
	}, nil
}

func (c *ZlibCompressor) Reset() {
	c.buf.Reset()
	c.wr.Reset(c.buf)
}

func (c *ZlibCompressor) Compress(val []byte) ([]byte, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	defer c.Reset()

	// Write the input data to the zlib writer
	_, err := c.wr.Write(val)
	if err != nil {
		_ = c.wr.Close()
		return nil, err
	}

	// Close the writer to flush the compressed data
	err = c.wr.Close()
	if err != nil {
		return nil, err
	}

	// Get the compressed data
	return c.buf.Bytes(), nil
}
