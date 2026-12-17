package controller

import (
	"strconv"
	"strings"
)

// maxVideoChunk limits an open-ended range ("bytes=N-") on video/mp4 to 1 MiB, as before.
const maxVideoChunk int64 = 1 << 20

// byteRange is a satisfiable byte range of an object (both ends inclusive).
type byteRange struct {
	start, end int64
	// explicitEnd is true when the client gave the last byte ("bytes=a-b") or a suffix length ("bytes=-n").
	explicitEnd bool
}

// parseByteRange parses a Range header against an object of size bytes (RFC 9110, section 14.1.2).
//
//   - ignore=true: the header is not a single "bytes" range (another unit, or several ranges); the whole object is sent.
//   - ok=false (and ignore=false): the range cannot be satisfied; the caller answers 416.
//
// The last byte position is clamped to the end of the object. A first position at or beyond the end of the object,
// a last position before the first, a zero suffix length or a malformed number cannot be satisfied.
func parseByteRange(header string, size int64) (r byteRange, ignore, ok bool) {
	spec, found := strings.CutPrefix(strings.TrimSpace(header), "bytes=")
	if !found || strings.Contains(spec, ",") {
		return byteRange{}, true, false
	}

	first, last, found := strings.Cut(spec, "-")
	if !found || size <= 0 {
		return byteRange{}, false, false
	}

	first, last = strings.TrimSpace(first), strings.TrimSpace(last)

	if first == "" {
		// suffix range: the last n bytes
		n, err := strconv.ParseInt(last, 10, 64)
		if err != nil || n <= 0 {
			return byteRange{}, false, false
		}

		start := size - n
		if start < 0 {
			start = 0
		}

		return byteRange{start: start, end: size - 1, explicitEnd: true}, false, true
	}

	start, err := strconv.ParseInt(first, 10, 64)
	if err != nil || start < 0 || start >= size {
		return byteRange{}, false, false
	}

	if last == "" {
		return byteRange{start: start, end: size - 1}, false, true
	}

	end, err := strconv.ParseInt(last, 10, 64)
	if err != nil || end < start {
		return byteRange{}, false, false
	}

	if end >= size {
		end = size - 1
	}

	return byteRange{start: start, end: end, explicitEnd: true}, false, true
}

// limitVideoChunk keeps the existing behaviour for video/mp4: an open-ended range other than "bytes=0-" returns at most
// maxVideoChunk bytes.
func limitVideoChunk(r byteRange, contentType, header string) byteRange {
	if contentType != "video/mp4" || r.explicitEnd || strings.TrimSpace(header) == "bytes=0-" {
		return r
	}

	if r.end-r.start+1 > maxVideoChunk {
		r.end = r.start + maxVideoChunk - 1
	}

	return r
}
