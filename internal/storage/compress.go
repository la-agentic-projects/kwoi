package storage

import (
	"bytes"
	_ "embed"
	"fmt"
	"strconv"
	"sync"
	"sync/atomic"

	"github.com/klauspost/compress/zstd"
)

// Stored objects can be kept as zstd frames compressed against a fixed dictionary of typical
// Kubernetes objects (task 22, ADR 0016). Stored object JSON dominates the heap (81 % at
// 15,000 clusters); with the dictionary a pod shrinks from ~1.3 KB to ~150 bytes. A compressed
// object keeps the resourceVersion sentinel in its bytes and gets its resourceVersion spliced
// in on read, so compression runs outside the store lock and Finalize copies no bytes.

//go:embed objects.dict
var dictionary []byte

const dictID = 0x6b776f69 // "kwoi"

var (
	compressOn atomic.Bool
	codecOnce  sync.Once
	codecErr   error
	// Encoders and decoders with concurrency 1, pooled per P: zstd's own concurrent
	// Encoder/Decoder hand their state over one shared channel, which at 15,000 clusters on 18
	// cores cost more in lock contention and scheduler wake-ups than the compression itself.
	encoders = sync.Pool{New: func() any { e, _ := newEncoder(); return e }}
	decoders = sync.Pool{New: func() any { d, _ := newDecoder(); return d }}
)

func newEncoder() (*zstd.Encoder, error) {
	return zstd.NewWriter(nil, zstd.WithEncoderLevel(zstd.SpeedFastest), zstd.WithEncoderConcurrency(1),
		zstd.WithEncoderCRC(false), zstd.WithZeroFrames(true), zstd.WithEncoderDictRaw(dictID, dictionary))
}

func newDecoder() (*zstd.Decoder, error) {
	return zstd.NewReader(nil, zstd.WithDecoderConcurrency(1), zstd.WithDecoderDictRaw(dictID, dictionary),
		zstd.IgnoreChecksum(true), zstd.WithDecoderLowmem(true))
}

// SetCompression enables or disables compression of objects stored from now on. Objects stored
// before keep their representation; both kinds can be read at any time. Set it at startup.
func SetCompression(on bool) error {
	if on {
		if err := initCodec(); err != nil {
			return err
		}
	}
	compressOn.Store(on)
	return nil
}

// CompressionEnabled reports whether new objects are stored compressed.
func CompressionEnabled() bool { return compressOn.Load() }

func initCodec() error {
	codecOnce.Do(func() { // validate the options and dictionary once; pools create the rest
		var e *zstd.Encoder
		var d *zstd.Decoder
		if e, codecErr = newEncoder(); codecErr != nil {
			return
		}
		if d, codecErr = newDecoder(); codecErr != nil {
			return
		}
		encoders.Put(e)
		decoders.Put(d)
	})
	return codecErr
}

// Compress compresses a pending object's bytes when compression is enabled. Stores call it in
// Finalize if the caller did not; callers call it before taking a store lock.
func (o *Object) Compress() {
	if o.z || !o.pending || !compressOn.Load() {
		return
	}
	o.raw = o.data
	e := encoders.Get().(*zstd.Encoder)
	o.data = e.EncodeAll(o.data, make([]byte, 0, len(o.data)/4))
	encoders.Put(e)
	o.z = true
}

// Bytes returns the object's JSON (without apiVersion/kind). For a compressed object it is
// decoded into a new slice; for an uncompressed one the stored slice is returned, which must
// not be modified.
func (o *Object) Bytes() []byte {
	if !o.z {
		return o.data
	}
	return o.AppendBytes(make([]byte, 0, o.n))
}

// AppendBytes appends the object's JSON to dst.
func (o *Object) AppendBytes(dst []byte) []byte {
	if !o.z {
		return append(dst, o.data...)
	}
	if o.pending {
		return append(dst, o.raw...)
	}
	start := len(dst)
	d := decoders.Get().(*zstd.Decoder)
	out, err := d.DecodeAll(o.data, dst)
	decoders.Put(d)
	if err != nil {
		// Frames are produced by this process with a fixed dictionary: corruption is a bug.
		panic(fmt.Sprintf("storage: corrupt compressed object %s/%s: %v", o.Namespace, o.Name, err))
	}
	i := bytes.Index(out[start:], sentinelField)
	if i < 0 {
		panic(fmt.Sprintf("storage: compressed object %s/%s lacks the resourceVersion sentinel", o.Namespace, o.Name))
	}
	at := start + i + len(`"resourceVersion":"`)
	rv := o.RV
	if o.jsonRV != 0 {
		rv = o.jsonRV
	}
	var num [20]byte
	rvs := strconv.AppendUint(num[:0], rv, 10)
	n := copy(out[at:], rvs)
	m := copy(out[at+n:], out[at+len(RVSentinel):])
	return out[:at+n+m]
}

// Size is the length of the object's JSON (exact for uncompressed objects, the length with the
// sentinel for compressed ones: an upper bound for buffer sizing).
func (o *Object) Size() int {
	if o.z {
		return int(o.n)
	}
	return len(o.data)
}

// StoredSize is the number of bytes the object occupies in memory for its JSON.
func (o *Object) StoredSize() int { return len(o.data) }

// AppendWithPrefix appends prefix (an object's `{"kind":..,"apiVersion":..,` with trailing
// comma) followed by the object's JSON fields to dst.
func (o *Object) AppendWithPrefix(dst, prefix []byte) []byte {
	start := len(dst) + len(prefix) - 1
	dst = append(dst, prefix[:len(prefix)-1]...)
	dst = o.AppendBytes(dst) // starts with '{', which takes the place of the prefix's ','
	if len(dst) == start+2 { // "{}"
		return append(dst[:start], '}')
	}
	dst[start] = ','
	return dst
}

var readBuffers = sync.Pool{New: func() any { b := make([]byte, 0, 4096); return &b }}

// ReadTemp calls f with the object's JSON in a temporary buffer that is reused after f
// returns: f must not retain it (decoding into typed or unstructured objects copies).
func (o *Object) ReadTemp(f func([]byte) error) error {
	if !o.z || o.pending {
		return f(o.Bytes())
	}
	bp := readBuffers.Get().(*[]byte)
	b := o.AppendBytes((*bp)[:0])
	err := f(b)
	if cap(b) <= 64<<10 { // do not keep buffers of huge objects
		*bp = b[:0]
		readBuffers.Put(bp)
	}
	return err
}
