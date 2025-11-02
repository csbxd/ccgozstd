package zstd

import (
	"fmt"
	"runtime"
	"sync"
	"unsafe"

	"github.com/csbxd/libzstd"
	"modernc.org/libc"
)

const minDictLen = libzstd.ZDICT_DICTSIZE_MIN

// BuildDict returns dictionary built from the given samples.
//
// The resulting dictionary size will be close to desiredDictLen.
//
// The returned dictionary may be passed to NewCDict* and NewDDict.
func BuildDict(samples [][]byte, desiredDictLen int) []byte {
	tls := libc.NewTLS() // todo
	defer tls.Close()

	if desiredDictLen < minDictLen {
		desiredDictLen = minDictLen
	}
	dict := make([]byte, desiredDictLen)

	// Calculate the total samples size.
	samplesBufLen := 0
	for _, sample := range samples {
		if len(sample) == 0 {
			// Skip empty samples.
			continue
		}
		samplesBufLen += len(sample)
	}

	// Construct flat samplesBuf and samplesSizes.
	samplesBuf := make([]byte, 0, samplesBufLen)
	samplesSizes := make([]libc.Tsize_t, 0, len(samples))
	for _, sample := range samples {
		samplesBuf = append(samplesBuf, sample...)
		samplesSizes = append(samplesSizes, libc.Tsize_t(len(sample)))
	}

	// Add fake samples if the original samples are too small.
	minSamplesBufLen := int(libzstd.ZDICT_CONTENTSIZE_MIN)
	if minSamplesBufLen < minDictLen {
		minSamplesBufLen = minDictLen
	}
	for samplesBufLen < minSamplesBufLen {
		fakeSample := []byte(fmt.Sprintf("this is a fake sample %d", samplesBufLen))
		samplesBuf = append(samplesBuf, fakeSample...)
		samplesSizes = append(samplesSizes, libc.Tsize_t(len(fakeSample)))
		samplesBufLen += len(fakeSample)
	}

	// Run ZDICT_trainFromBuffer under lock, since it looks like it
	// is unsafe for concurrent usage (it just randomly crashes).
	// TODO: remove this restriction.

	buildDictLock.Lock()
	result := libzstd.ZDICT_trainFromBuffer(
		tls,
		uintptr(unsafe.Pointer(&dict[0])),
		libc.Tsize_t(len(dict)),
		uintptr(unsafe.Pointer(&samplesBuf[0])),
		uintptr(unsafe.Pointer(&samplesSizes[0])),
		uint32(len(samplesSizes))) // todo
	buildDictLock.Unlock()
	if libzstd.ZDICT_isError(tls, result) != 0 {
		// Return empty dictionary, since the original samples are too small.
		return nil
	}

	dictLen := int(result)
	return dict[:dictLen]
}

var buildDictLock sync.Mutex

// CDict is a dictionary used for compression.
//
// A single CDict may be re-used in concurrently running goroutines.
type CDict struct {
	tls *libc.TLS

	pZSTDCDict       uintptr
	compressionLevel int
}

// NewCDict creates new CDict from the given dict.
//
// Call Release when the returned dict is no longer used.
func NewCDict(dict []byte) (*CDict, error) {
	return NewCDictLevel(dict, DefaultCompressionLevel)
}

// NewCDictLevel creates new CDict from the given dict
// using the given compressionLevel.
//
// Call Release when the returned dict is no longer used.
func NewCDictLevel(dict []byte, compressionLevel int) (*CDict, error) {
	if len(dict) == 0 {
		return nil, fmt.Errorf("dict cannot be empty")
	}
	tls := libc.NewTLS()

	cd := &CDict{
		pZSTDCDict: libzstd.ZSTD_createCDict(
			tls,
			uintptr(unsafe.Pointer(&dict[0])),
			libc.Tsize_t(len(dict)),
			int32(compressionLevel),
		), // todo
		compressionLevel: compressionLevel,
	}
	// Prevent from GC'ing of dict during CGO call above.
	runtime.KeepAlive(dict)
	runtime.SetFinalizer(cd, freeCDict)
	return cd, nil
}

// Release releases resources occupied by cd.
//
// cd cannot be used after the release.
func (cd *CDict) Release() {
	if cd.pZSTDCDict != 0 { // todo
		result := libzstd.ZSTD_freeCDict(cd.tls, cd.pZSTDCDict)
		ensureNoError("ZSTD_freeCDict", result)
		cd.pZSTDCDict = 0 // todo
	}

	if cd.tls != nil {
		cd.tls.Close()
	}
}

func freeCDict(v interface{}) {
	v.(*CDict).Release()
}

// DDict is a dictionary used for decompression.
//
// A single DDict may be re-used in concurrently running goroutines.
type DDict struct {
	tls *libc.TLS

	pZSTDDDict uintptr
}

// NewDDict creates new DDict from the given dict.
//
// Call Release when the returned dict is no longer needed.
func NewDDict(dict []byte) (*DDict, error) {
	if len(dict) == 0 {
		return nil, fmt.Errorf("dict cannot be empty")
	}
	tls := libc.NewTLS()

	dd := &DDict{
		pZSTDDDict: libzstd.ZSTD_createDDict(
			tls,
			uintptr(unsafe.Pointer(&dict[0])),
			libc.Tsize_t(len(dict))),
	}
	// Prevent from GC'ing of dict during CGO call above.
	runtime.KeepAlive(dict)
	runtime.SetFinalizer(dd, freeDDict)
	return dd, nil
}

// Release releases resources occupied by dd.
//
// dd cannot be used after the release.
func (dd *DDict) Release() {
	if dd.pZSTDDDict != 0 { // todo
		result := libzstd.ZSTD_freeDDict(dd.tls, dd.pZSTDDDict)
		ensureNoError("ZSTD_freeDDict", result)
		dd.pZSTDDDict = 0 // todo
	}

	if dd.tls != nil {
		dd.tls.Close()
	}
}

func freeDDict(v interface{}) {
	v.(*DDict).Release()
}
