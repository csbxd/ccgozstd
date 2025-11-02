package zstd

import (
	"fmt"
	"io"
	"runtime"
	"unsafe"

	"github.com/csbxd/libzstd"
	"modernc.org/libc"
)

var (
	cstreamInBufSize  = libzstd.ZSTD_CStreamInSize(nil)  // todo
	cstreamOutBufSize = libzstd.ZSTD_CStreamOutSize(nil) // todo
)

type cMemPtr *[1 << 30]byte

// Writer implements zstd writer.
type Writer struct {
	tls *libc.TLS

	w                io.Writer
	compressionLevel int
	wlog             int
	cs               uintptr
	cd               *CDict

	inBuf  *libzstd.ZSTD_inBuffer
	outBuf *libzstd.ZSTD_outBuffer

	inBufGo  cMemPtr
	outBufGo cMemPtr
}

// NewWriter returns new zstd writer writing compressed data to w.
//
// The returned writer must be closed with Close call in order
// to finalize the compressed stream.
//
// Call Release when the Writer is no longer needed.
func NewWriter(w io.Writer) *Writer {
	return NewWriterParams(w, nil)
}

// NewWriterLevel returns new zstd writer writing compressed data to w
// at the given compression level.
//
// The returned writer must be closed with Close call in order
// to finalize the compressed stream.
//
// Call Release when the Writer is no longer needed.
func NewWriterLevel(w io.Writer, compressionLevel int) *Writer {
	params := &WriterParams{
		CompressionLevel: compressionLevel,
	}
	return NewWriterParams(w, params)
}

// NewWriterDict returns new zstd writer writing compressed data to w
// using the given cd.
//
// The returned writer must be closed with Close call in order
// to finalize the compressed stream.
//
// Call Release when the Writer is no longer needed.
func NewWriterDict(w io.Writer, cd *CDict) *Writer {
	params := &WriterParams{
		Dict: cd,
	}
	return NewWriterParams(w, params)
}

const (
	// WindowLogMin is the minimum value of the windowLog parameter.
	WindowLogMin = 10 // from zstd.h
	// WindowLogMax32 is the maximum value of the windowLog parameter on 32-bit architectures.
	WindowLogMax32 = 30 // from zstd.h
	// WindowLogMax64 is the maximum value of the windowLog parameter on 64-bit architectures.
	WindowLogMax64 = 31 // from zstd.h

	// DefaultWindowLog is the default value of the windowLog parameter.
	DefaultWindowLog = 0
)

// A WriterParams allows users to specify compression parameters by calling
// NewWriterParams.
//
// Calling NewWriterParams with a nil WriterParams is equivalent to calling
// NewWriter.
type WriterParams struct {
	// Compression level. Special value 0 means 'default compression level'.
	CompressionLevel int

	// WindowLog. Must be clamped between WindowLogMin and WindowLogMin32/64.
	// Special value 0 means 'use default windowLog'.
	//
	// Note: enabling log distance matching increases memory usage for both
	// compressor and decompressor. When set to a value greater than 27, the
	// decompressor requires special treatment.
	WindowLog int

	// Dict is optional dictionary used for compression.
	Dict *CDict
}

// NewWriterParams returns new zstd writer writing compressed data to w
// using the given set of parameters.
//
// The returned writer must be closed with Close call in order
// to finalize the compressed stream.
//
// Call Release when the Writer is no longer needed.
func NewWriterParams(w io.Writer, params *WriterParams) *Writer {
	if params == nil {
		params = &WriterParams{}
	}
	tls := libc.NewTLS()

	cs := libzstd.ZSTD_createCStream(tls)
	initCStream(tls, cs, *params)

	inBuf := &libzstd.ZSTD_inBuffer{}
	inBuf.Fsrc = libc.Xcalloc(tls, 1, cstreamInBufSize)
	inBuf.Fsize = 0
	inBuf.Fpos = 0

	outBuf := &libzstd.ZSTD_outBuffer{}
	outBuf.Fdst = libc.Xcalloc(tls, 1, cstreamOutBufSize)
	outBuf.Fsize = cstreamOutBufSize
	outBuf.Fpos = 0

	zw := &Writer{
		tls:              tls,
		w:                w,
		compressionLevel: params.CompressionLevel,
		wlog:             params.WindowLog,
		cs:               cs,
		cd:               params.Dict,
		inBuf:            inBuf,
		outBuf:           outBuf,
	}

	zw.inBufGo = cMemPtr(unsafe.Pointer(zw.inBuf.Fsrc))
	zw.outBufGo = cMemPtr(unsafe.Pointer(zw.outBuf.Fdst))

	runtime.SetFinalizer(zw, freeCStream)
	return zw
}

// Reset resets zw to write to w using the given dictionary cd and the given
// compressionLevel. Use ResetWriterParams if you wish to change other
// parameters that were set via WriterParams.
func (zw *Writer) Reset(w io.Writer, cd *CDict, compressionLevel int) {
	params := WriterParams{
		CompressionLevel: compressionLevel,
		WindowLog:        zw.wlog,
		Dict:             cd,
	}
	zw.ResetWriterParams(w, &params)
}

// ResetWriterParams resets zw to write to w using the given set of parameters.
func (zw *Writer) ResetWriterParams(w io.Writer, params *WriterParams) {
	zw.inBuf.Fsize = 0
	zw.inBuf.Fpos = 0
	zw.outBuf.Fsize = cstreamOutBufSize
	zw.outBuf.Fpos = 0

	zw.cd = params.Dict
	initCStream(zw.tls, zw.cs, *params)

	zw.w = w
}

func initCStream(tls *libc.TLS, cs uintptr, params WriterParams) {
	if params.Dict != nil {
		result := libzstd.ZSTD_CCtx_refCDict(
			tls,
			cs,
			params.Dict.pZSTDCDict)
		ensureNoError("ZSTD_CCtx_refCDict", result)
	} else {
		result := libzstd.ZSTD_initCStream(
			tls,
			cs,
			int32(params.CompressionLevel)) // todo
		ensureNoError("ZSTD_initCStream", result)
	}

	result := libzstd.ZSTD_CCtx_setParameter(
		tls,
		cs,
		libzstd.ZSTD_cParameter(libzstd.ZSTD_c_windowLog),
		int32(params.WindowLog)) // todo
	ensureNoError("ZSTD_CCtx_setParameter", result)
}

func freeCStream(v interface{}) {
	v.(*Writer).Release()
}

// Release releases all the resources occupied by zw.
//
// zw cannot be used after the release.
func (zw *Writer) Release() {
	if zw.cs == 0 { // todo
		return
	}

	result := libzstd.ZSTD_freeCStream(
		zw.tls,
		zw.cs)
	ensureNoError("ZSTD_freeCStream", result)
	zw.cs = 0 // todo

	libc.Xfree(zw.tls, zw.inBuf.Fsrc)
	//C.free(unsafe.Pointer(zw.inBuf))
	zw.inBuf = nil

	libc.Xfree(zw.tls, zw.outBuf.Fdst)
	//C.free(unsafe.Pointer(zw.outBuf))
	zw.outBuf = nil

	zw.w = nil
	zw.cd = nil

	zw.tls.Close()
}

// ReadFrom reads all the data from r and writes it to zw.
//
// Returns the number of bytes read from r.
//
// ReadFrom may not flush the compressed data to the underlying writer
// due to performance reasons.
// Call Flush or Close when the compressed data must propagate
// to the underlying writer.
func (zw *Writer) ReadFrom(r io.Reader) (int64, error) {
	nn := int64(0)
	for {
		// Fill the inBuf.
		for zw.inBuf.Fsize < cstreamInBufSize {
			n, err := r.Read(zw.inBufGo[zw.inBuf.Fsize:cstreamInBufSize])

			// Sometimes n > 0 even when Read() returns an error.
			// This is true especially if the error is io.EOF.
			zw.inBuf.Fsize += libc.Tsize_t(n)
			nn += int64(n)

			if err != nil {
				if err == io.EOF {
					return nn, nil
				}
				return nn, err
			}
		}

		// Flush the inBuf.
		if err := zw.flushInBuf(); err != nil {
			return nn, err
		}
	}
}

// Write writes p to zw.
//
// Write doesn't flush the compressed data to the underlying writer
// due to performance reasons.
// Call Flush or Close when the compressed data must propagate
// to the underlying writer.
func (zw *Writer) Write(p []byte) (int, error) {
	pLen := len(p)
	if pLen == 0 {
		return 0, nil
	}

	for {
		n := copy(zw.inBufGo[zw.inBuf.Fsize:cstreamInBufSize], p)
		zw.inBuf.Fsize += libc.Tsize_t(n)
		p = p[n:]
		if len(p) == 0 {
			// Fast path - just copy the data to input buffer.
			return pLen, nil
		}
		if err := zw.flushInBuf(); err != nil {
			return 0, err
		}
	}
}

func (zw *Writer) flushInBuf() error {
	prevInBufPos := zw.inBuf.Fpos
	result := libzstd.ZSTD_compressStream(
		zw.tls,
		zw.cs,
		uintptr(unsafe.Pointer(zw.outBuf)),
		uintptr(unsafe.Pointer(zw.inBuf)))
	ensureNoError("ZSTD_compressStream", result)

	// Move the remaining data to the start of inBuf.
	copy(zw.inBufGo[:cstreamInBufSize], zw.inBufGo[zw.inBuf.Fpos:zw.inBuf.Fsize])
	zw.inBuf.Fsize -= zw.inBuf.Fpos
	zw.inBuf.Fpos = 0

	if zw.outBuf.Fsize-zw.outBuf.Fpos > zw.outBuf.Fpos && prevInBufPos != zw.inBuf.Fpos {
		// There is enough space in outBuf and the last compression
		// succeeded, so don't flush outBuf yet.
		return nil
	}

	// Flush outBuf, since there is low space in it or the last compression
	// attempt was unsuccessful.
	return zw.flushOutBuf()
}

func (zw *Writer) flushOutBuf() error {
	if zw.outBuf.Fpos == 0 {
		// Nothing to flush.
		return nil
	}

	outBuf := zw.outBufGo[:zw.outBuf.Fpos]
	n, err := zw.w.Write(outBuf)
	zw.outBuf.Fpos = 0
	if err != nil {
		return fmt.Errorf("cannot flush internal buffer to the underlying writer: %s", err)
	}
	if n != len(outBuf) {
		panic(fmt.Errorf("BUG: the underlying writer violated io.Writer contract and didn't return error after writing incomplete data; written %d bytes; want %d bytes",
			n, len(outBuf)))
	}
	return nil
}

// Flush flushes the remaining data from zw to the underlying writer.
func (zw *Writer) Flush() error {
	// Flush inBuf.
	for zw.inBuf.Fsize > 0 {
		if err := zw.flushInBuf(); err != nil {
			return err
		}
	}

	// Flush the internal buffer to outBuf.
	for {
		result := libzstd.ZSTD_flushStream(
			zw.tls,
			zw.cs,
			uintptr(unsafe.Pointer(zw.outBuf)))
		ensureNoError("ZSTD_flushStream", result)
		if err := zw.flushOutBuf(); err != nil {
			return err
		}
		if result == 0 {
			// No more data left in the internal buffer.
			return nil
		}
	}
}

// Close finalizes the compressed stream and flushes all the compressed data
// to the underlying writer.
//
// It doesn't close the underlying writer passed to New* functions.
func (zw *Writer) Close() error {
	if err := zw.Flush(); err != nil {
		return err
	}

	for {
		result := libzstd.ZSTD_endStream(
			zw.tls,
			zw.cs,
			uintptr(unsafe.Pointer(zw.outBuf)))
		ensureNoError("ZSTD_endStream", result)
		if err := zw.flushOutBuf(); err != nil {
			return err
		}
		if result == 0 {
			return nil
		}
	}
}
