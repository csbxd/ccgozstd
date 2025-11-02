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
	dstreamInBufSize  = libzstd.ZSTD_DStreamInSize(nil)
	dstreamOutBufSize = libzstd.ZSTD_DStreamOutSize(nil)
)

// Reader implements zstd reader.
type Reader struct {
	tls *libc.TLS

	r  io.Reader
	ds *libzstd.ZSTD_DStream
	dd *DDict

	inBuf  *libzstd.ZSTD_inBuffer
	outBuf *libzstd.ZSTD_outBuffer

	inBufGo  cMemPtr
	outBufGo cMemPtr
}

// NewReader returns new zstd reader reading compressed data from r.
//
// Call Release when the Reader is no longer needed.
func NewReader(r io.Reader) *Reader {
	return NewReaderDict(r, nil)
}

// NewReaderDict returns new zstd reader reading compressed data from r
// using the given DDict.
//
// Call Release when the Reader is no longer needed.
func NewReaderDict(r io.Reader, dd *DDict) *Reader {
	tls := libc.NewTLS()

	ds := libzstd.ZSTD_createDStream(tls)
	initDStream(tls, (*libzstd.ZSTD_DStream)(unsafe.Pointer(ds)), dd)

	inBuf := &libzstd.ZSTD_inBuffer{}
	inBuf.Fsrc = libc.Xcalloc(tls, 1, dstreamInBufSize)
	inBuf.Fsize = 0
	inBuf.Fpos = 0

	outBuf := &libzstd.ZSTD_outBuffer{}
	outBuf.Fdst = libc.Xcalloc(tls, 1, dstreamOutBufSize)
	outBuf.Fsize = 0
	outBuf.Fpos = 0

	zr := &Reader{
		tls:    tls,
		r:      r,
		ds:     (*libzstd.ZSTD_DStream)(unsafe.Pointer(ds)),
		dd:     dd,
		inBuf:  inBuf,
		outBuf: outBuf,
	}

	zr.inBufGo = cMemPtr(unsafe.Pointer(zr.inBuf.Fsrc))
	zr.outBufGo = cMemPtr(unsafe.Pointer(zr.outBuf.Fdst))

	runtime.SetFinalizer(zr, freeDStream)
	return zr
}

// Reset resets zr to read from r using the given dictionary dd.
func (zr *Reader) Reset(r io.Reader, dd *DDict) {
	zr.inBuf.Fsize = 0
	zr.inBuf.Fpos = 0
	zr.outBuf.Fsize = 0
	zr.outBuf.Fpos = 0

	zr.dd = dd
	initDStream(zr.tls, zr.ds, zr.dd)

	zr.r = r
}

func initDStream(tls *libc.TLS, ds *libzstd.ZSTD_DStream, dd *DDict) {
	var ddict uintptr
	if dd != nil {
		ddict = dd.pZSTDDDict
	}
	result := libzstd.ZSTD_initDStream_usingDDict(
		tls,
		uintptr(unsafe.Pointer(ds)),
		ddict)
	ensureNoError("ZSTD_initDStream_usingDDict", result)
}

func freeDStream(v interface{}) {
	v.(*Reader).Release()
}

// Release releases all the resources occupied by zr.
//
// zr cannot be used after the release.
func (zr *Reader) Release() {
	if zr.ds == nil {
		return
	}

	result := libzstd.ZSTD_freeDStream(
		zr.tls,
		uintptr(unsafe.Pointer(zr.ds)))
	ensureNoError("ZSTD_freeDStream", result)
	zr.ds = nil

	libc.Xfree(zr.tls, zr.inBuf.Fsrc)
	zr.inBuf = nil

	libc.Xfree(zr.tls, zr.outBuf.Fdst)
	zr.outBuf = nil

	zr.r = nil
	zr.dd = nil

	zr.tls.Close()
}

// WriteTo writes all the data from zr to w.
//
// It returns the number of bytes written to w.
func (zr *Reader) WriteTo(w io.Writer) (int64, error) {
	nn := int64(0)
	for {
		if zr.outBuf.Fpos == zr.outBuf.Fsize {
			if err := zr.fillOutBuf(); err != nil {
				if err == io.EOF {
					return nn, nil
				}
				return nn, err
			}
		}
		n, err := w.Write(zr.outBufGo[zr.outBuf.Fpos:zr.outBuf.Fsize])
		zr.outBuf.Fpos += libc.Tsize_t(n)
		nn += int64(n)
		if err != nil {
			return nn, err
		}
	}
}

// Read reads up to len(p) bytes from zr to p.
func (zr *Reader) Read(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}

	if zr.outBuf.Fpos == zr.outBuf.Fsize {
		if err := zr.fillOutBuf(); err != nil {
			return 0, err
		}
	}

	n := copy(p, zr.outBufGo[zr.outBuf.Fpos:zr.outBuf.Fsize])
	zr.outBuf.Fpos += libc.Tsize_t(n)
	return n, nil
}

func (zr *Reader) fillOutBuf() error {
	if zr.inBuf.Fpos == zr.inBuf.Fsize && zr.outBuf.Fsize < dstreamOutBufSize {
		// inBuf is empty and the previously decompressed data size
		// is smaller than the maximum possible zr.outBuf.size.
		// This means that the internal buffer in zr.ds doesn't contain
		// more data to decompress, so read new data into inBuf.
		if err := zr.fillInBuf(); err != nil {
			return err
		}
	}

tryDecompressAgain:
	// Try decompressing inBuf into outBuf.
	zr.outBuf.Fsize = dstreamOutBufSize
	zr.outBuf.Fpos = 0
	prevInBufPos := zr.inBuf.Fpos
	result := libzstd.ZSTD_decompressStream(
		zr.tls,
		uintptr(unsafe.Pointer(zr.ds)),
		uintptr(unsafe.Pointer(zr.outBuf)),
		uintptr(unsafe.Pointer(zr.inBuf)))
	zr.outBuf.Fsize = zr.outBuf.Fpos
	zr.outBuf.Fpos = 0

	if libzstd.ZSTD_getErrorCode(zr.tls, result) != 0 {
		return fmt.Errorf("cannot decompress data: %s", errStr(result))
	}

	if zr.outBuf.Fsize > 0 {
		// Something has been decompressed to outBuf. Return it.
		return nil
	}

	// Nothing has been decompressed from inBuf.
	if zr.inBuf.Fpos != prevInBufPos && zr.inBuf.Fpos < zr.inBuf.Fsize {
		// Data has been consumed from inBuf, but decompressed
		// into nothing. There is more data in inBuf, so try
		// decompressing it again.
		goto tryDecompressAgain
	}

	// Either nothing has been consumed from inBuf or it has been
	// decompressed into nothing and inBuf became empty.
	// Read more data into inBuf and try decompressing again.
	if err := zr.fillInBuf(); err != nil {
		return err
	}
	goto tryDecompressAgain
}

func (zr *Reader) fillInBuf() error {
	// Copy the remaining data to the start of inBuf.
	copy(zr.inBufGo[:dstreamInBufSize], zr.inBufGo[zr.inBuf.Fpos:zr.inBuf.Fsize])
	zr.inBuf.Fsize -= zr.inBuf.Fpos
	zr.inBuf.Fpos = 0

readAgain:
	// Read more data into inBuf.
	n, err := zr.r.Read(zr.inBufGo[zr.inBuf.Fsize:dstreamInBufSize])
	zr.inBuf.Fsize += libc.Tsize_t(n)
	if err == nil {
		if n == 0 {
			// Nothing has been read. Try reading data again.
			goto readAgain
		}
		return nil
	}
	if n > 0 {
		// Do not return error if at least a single byte read, i.e. forward progress is made.
		return nil
	}
	if err == io.EOF {
		// Do not wrap io.EOF, so the caller may notify the end of stream.
		return err
	}
	return fmt.Errorf("cannot read data from the underlying reader: %s", err)
}
