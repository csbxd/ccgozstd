package zstd

import (
	"fmt"
	"io"
	"runtime"
	"sync"
	"unsafe"

	"github.com/csbxd/libzstd"
	"modernc.org/libc"
)

var (
	// ZSTD_CONTENTSIZE_UNKNOWN (0ULL - 1)
	ZSTD_CONTENTSIZE_UNKNOWN = libc.Uint64FromUint64(0) - libc.Uint64FromInt32(1)
	// ZSTD_CONTENTSIZE_ERROR   (0ULL - 2)
	ZSTD_CONTENTSIZE_ERROR = libc.Uint64FromUint64(0) - libc.Uint64FromInt32(2)
)

// DefaultCompressionLevel is the default compression level.
const DefaultCompressionLevel = 3 // Obtained from ZSTD_CLEVEL_DEFAULT.

// Compress appends compressed src to dst and returns the result.
func Compress(dst, src []byte) []byte {
	return compressDictLevel(dst, src, nil, DefaultCompressionLevel)
}

// CompressLevel appends compressed src to dst and returns the result.
//
// The given compressionLevel is used for the compression.
func CompressLevel(dst, src []byte, compressionLevel int) []byte {
	return compressDictLevel(dst, src, nil, compressionLevel)
}

// CompressDict appends compressed src to dst and returns the result.
//
// The given dictionary is used for the compression.
func CompressDict(dst, src []byte, cd *CDict) []byte {
	return compressDictLevel(dst, src, cd, 0)
}

func compressDictLevel(dst, src []byte, cd *CDict, compressionLevel int) []byte {
	var cctx, cctxDict *cctxWrapper
	if cd == nil {
		cctx = cctxPool.Get().(*cctxWrapper)
	} else {
		cctxDict = cctxDictPool.Get().(*cctxWrapper)
	}

	dst = compress(cctx, cctxDict, dst, src, cd, compressionLevel)

	if cd == nil {
		cctxPool.Put(cctx)
	} else {
		cctxDictPool.Put(cctxDict)
	}
	return dst
}

var cctxPool = &sync.Pool{
	New: newCCtx,
}

var cctxDictPool = &sync.Pool{
	New: newCCtx,
}

func newCCtx() interface{} {
	tls := libc.NewTLS()
	cctx := libzstd.ZSTD_createCCtx(tls)
	cw := &cctxWrapper{
		tls:  tls,
		cctx: cctx,
	}
	runtime.SetFinalizer(cw, freeCCtx)
	return cw
}

func freeCCtx(cw *cctxWrapper) {
	libzstd.ZSTD_freeCCtx(cw.tls, cw.cctx)
	cw.cctx = 0 // todo
	cw.tls.Close()
}

type cctxWrapper struct {
	tls *libc.TLS

	cctx uintptr
}

func compress(cctx, cctxDict *cctxWrapper, dst, src []byte, cd *CDict, compressionLevel int) []byte {
	if len(src) == 0 {
		return dst
	}
	var tls *libc.TLS // todo
	if cctx != nil {
		tls = cctx.tls
	} else if cctxDict != nil {
		tls = cctxDict.tls
	}

	dstLen := len(dst)
	if cap(dst) > dstLen {
		// Fast path - try compressing without dst resize.
		result := compressInternal(tls, cctx, cctxDict, dst[dstLen:cap(dst)], src, cd, compressionLevel, false)
		compressedSize := int(result)
		if compressedSize >= 0 {
			// All OK.
			return dst[:dstLen+compressedSize]
		}
		if libzstd.ZSTD_getErrorCode(tls, result) != libzstd.ZSTD_error_dstSize_tooSmall {
			// Unexpected error.
			panic(fmt.Errorf("BUG: unexpected error during compression with cd=%p: %s", cd, errStr(result)))
		}
	}

	// Slow path - resize dst to fit compressed data.
	compressBound := int(libzstd.ZSTD_compressBound(tls, libc.Tsize_t(len(src)))) + 1 // todo
	if n := dstLen + compressBound - cap(dst) + dstLen; n > 0 {
		// This should be optimized since go 1.11 - see https://golang.org/doc/go1.11#performance-compiler.
		dst = append(dst[:cap(dst)], make([]byte, n)...)
	}

	result := compressInternal(tls, cctx, cctxDict, dst[dstLen:dstLen+compressBound], src, cd, compressionLevel, true)
	compressedSize := int(result)
	dst = dst[:dstLen+compressedSize]
	if cap(dst)-len(dst) > 4096 {
		// Re-allocate dst in order to remove superflouos capacity and reduce memory usage.
		dst = append([]byte{}, dst...)
	}
	return dst
}

func compressInternal(tls *libc.TLS, cctx, cctxDict *cctxWrapper, dst, src []byte, cd *CDict, compressionLevel int, mustSucceed bool) libc.Tsize_t {
	if cd != nil {
		result := libzstd.ZSTD_compress_usingCDict(
			tls,
			cctxDict.cctx,
			uintptr(unsafe.Pointer(&dst[0])),
			libc.Tsize_t(cap(dst)),
			uintptr(unsafe.Pointer(&src[0])),
			libc.Tsize_t(len(src)),
			cd.pZSTDCDict)
		// Prevent from GC'ing of dst and src during CGO call above.
		runtime.KeepAlive(dst)
		runtime.KeepAlive(src)
		if mustSucceed {
			ensureNoError("ZSTD_compress_usingCDict_wrapper", result)
		}
		return result
	}
	result := libzstd.ZSTD_compressCCtx(
		tls,
		cctx.cctx,
		uintptr(unsafe.Pointer(&dst[0])),
		libc.Tsize_t(cap(dst)),
		uintptr(unsafe.Pointer(&src[0])),
		libc.Tsize_t(len(src)),
		int32(compressionLevel)) // todo
	// Prevent from GC'ing of dst and src during CGO call above.
	runtime.KeepAlive(dst)
	runtime.KeepAlive(src)
	if mustSucceed {
		ensureNoError("ZSTD_compressCCtx_wrapper", result)
	}
	return result
}

// Decompress appends decompressed src to dst and returns the result.
func Decompress(dst, src []byte) ([]byte, error) {
	return DecompressDict(dst, src, nil)
}

// DecompressDict appends decompressed src to dst and returns the result.
//
// The given dictionary dd is used for the decompression.
func DecompressDict(dst, src []byte, dd *DDict) ([]byte, error) {
	var dctx, dctxDict *dctxWrapper
	if dd == nil {
		dctx = dctxPool.Get().(*dctxWrapper)
	} else {
		dctxDict = dctxDictPool.Get().(*dctxWrapper)
	}

	var err error
	dst, err = decompress(dctx, dctxDict, dst, src, dd)

	if dd == nil {
		dctxPool.Put(dctx)
	} else {
		dctxDictPool.Put(dctxDict)
	}
	return dst, err
}

var dctxPool = &sync.Pool{
	New: newDCtx,
}

var dctxDictPool = &sync.Pool{
	New: newDCtx,
}

func newDCtx() interface{} {
	tls := libc.NewTLS()

	dctx := libzstd.ZSTD_createDCtx(tls)
	dw := &dctxWrapper{
		tls:  tls,
		dctx: dctx,
	}
	runtime.SetFinalizer(dw, freeDCtx)
	return dw
}

func freeDCtx(dw *dctxWrapper) {
	libzstd.ZSTD_freeDCtx(dw.tls, dw.dctx)
	dw.dctx = 0 // todo
	dw.tls.Close()
}

type dctxWrapper struct {
	tls *libc.TLS

	dctx uintptr
}

func decompress(dctx, dctxDict *dctxWrapper, dst, src []byte, dd *DDict) ([]byte, error) {
	if len(src) == 0 {
		return dst, nil
	}
	var tls *libc.TLS // todo
	if dctx != nil {
		tls = dctx.tls
	} else if dctxDict != nil {
		tls = dctxDict.tls
	}

	dstLen := len(dst)
	if cap(dst) > dstLen {
		// Fast path - try decompressing without dst resize.
		result := decompressInternal(tls, dctx, dctxDict, dst[dstLen:cap(dst)], src, dd)
		decompressedSize := int(result)
		if decompressedSize >= 0 {
			// All OK.
			return dst[:dstLen+decompressedSize], nil
		}

		if libzstd.ZSTD_getErrorCode(tls, result) != libzstd.ZSTD_error_dstSize_tooSmall {
			// Error during decompression.
			return dst[:dstLen], fmt.Errorf("decompression error: %s", errStr(result))
		}
	}

	// Slow path - resize dst to fit decompressed data.
	decompressBoundULL := libzstd.ZSTD_findDecompressedSize(
		tls,
		uintptr(unsafe.Pointer(&src[0])), libc.Tsize_t(len(src)))
	// Prevent from GC'ing of src during CGO call above.
	runtime.KeepAlive(src)
	switch decompressBoundULL {
	case ZSTD_CONTENTSIZE_UNKNOWN: // todo
		return streamDecompress(dst, src, dd)
	case ZSTD_CONTENTSIZE_ERROR: // todo
		return dst, fmt.Errorf("cannot decompress invalid src")
	}
	decompressBound := int(decompressBoundULL) + 1

	if n := dstLen + decompressBound - cap(dst); n > 0 {
		// This should be optimized since go 1.11 - see https://golang.org/doc/go1.11#performance-compiler.
		dst = append(dst[:cap(dst)], make([]byte, n)...)
	}

	result := decompressInternal(tls, dctx, dctxDict, dst[dstLen:dstLen+decompressBound], src, dd)
	decompressedSize := int(result)
	if decompressedSize >= 0 {
		dst = dst[:dstLen+decompressedSize]
		if cap(dst)-len(dst) > 4096 {
			// Re-allocate dst in order to remove superflouos capacity and reduce memory usage.
			dst = append([]byte{}, dst...)
		}
		return dst, nil
	}

	// Error during decompression.
	return dst[:dstLen], fmt.Errorf("decompression error: %s", errStr(result))
}

func decompressInternal(tls *libc.TLS, dctx, dctxDict *dctxWrapper, dst, src []byte, dd *DDict) libc.Tsize_t {
	var n libc.Tsize_t
	if dd != nil {
		n = libzstd.ZSTD_decompress_usingDDict(
			tls,
			dctxDict.dctx,
			uintptr(unsafe.Pointer(&dst[0])),
			libc.Tsize_t(cap(dst)),
			uintptr(unsafe.Pointer(&src[0])),
			libc.Tsize_t(len(src)),
			dd.pZSTDDDict)
	} else {
		n = libzstd.ZSTD_decompressDCtx(
			tls,
			dctx.dctx,
			uintptr(unsafe.Pointer(&dst[0])),
			libc.Tsize_t(cap(dst)),
			uintptr(unsafe.Pointer(&src[0])),
			libc.Tsize_t(len(src)))
	}
	// Prevent from GC'ing of dst and src during CGO calls above.
	runtime.KeepAlive(dst)
	runtime.KeepAlive(src)
	return n
}

func errStr(result libc.Tsize_t) string {
	errCode := libzstd.ZSTD_getErrorCode(nil, result)    // todo
	errCStr := libzstd.ZSTD_getErrorString(nil, errCode) // todo
	return libc.GoString(errCStr)
}

func ensureNoError(funcName string, result libc.Tsize_t) {
	if int(result) >= 0 {
		// Fast path - avoid calling C function.
		return
	}
	if libzstd.ZSTD_getErrorCode(nil, result) != 0 { // todo
		panic(fmt.Errorf("BUG: unexpected error in %s: %s", funcName, errStr(result)))
	}
}

func streamDecompress(dst, src []byte, dd *DDict) ([]byte, error) {
	sd := getStreamDecompressor(dd)
	sd.dst = dst
	sd.src = src
	_, err := sd.zr.WriteTo(sd)
	dst = sd.dst
	putStreamDecompressor(sd)
	return dst, err
}

type streamDecompressor struct {
	dst       []byte
	src       []byte
	srcOffset int

	zr *Reader
}

type srcReader streamDecompressor

func (sr *srcReader) Read(p []byte) (int, error) {
	sd := (*streamDecompressor)(sr)
	n := copy(p, sd.src[sd.srcOffset:])
	sd.srcOffset += n
	if n < len(p) {
		return n, io.EOF
	}
	return n, nil
}

func (sd *streamDecompressor) Write(p []byte) (int, error) {
	sd.dst = append(sd.dst, p...)
	return len(p), nil
}

func getStreamDecompressor(dd *DDict) *streamDecompressor {
	v := streamDecompressorPool.Get()
	if v == nil {
		sd := &streamDecompressor{
			zr: NewReader(nil),
		}
		v = sd
	}
	sd := v.(*streamDecompressor)
	sd.zr.Reset((*srcReader)(sd), dd)
	return sd
}

func putStreamDecompressor(sd *streamDecompressor) {
	sd.dst = nil
	sd.src = nil
	sd.srcOffset = 0
	sd.zr.Reset(nil, nil)
	streamDecompressorPool.Put(sd)
}

var streamDecompressorPool sync.Pool
