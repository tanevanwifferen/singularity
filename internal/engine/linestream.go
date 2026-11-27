package engine

// Line-by-line reading of agent, driver and transcript streams. None of them
// may use a bufio.Scanner: it gives up for good on a line over its limit, and
// a pipe nobody reads blocks the process writing it. One event is easily
// several megabytes (a screenshot a tool read, inline as base64).

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"io"
)

// maxEventBytes is the sanity cap on one line of a stream. A longer line is
// dropped, still drained, and reading goes on with the next one.
const maxEventBytes = 64 << 20

// lineBufferKeep is the largest buffer an assembler keeps between lines, so
// that one large line does not stay allocated for the life of the stream.
const lineBufferKeep = 1 << 20

// lineAssembler puts lines together from chunks of any size, holding at most
// maxEventBytes. The zero value is ready to use.
type lineAssembler struct {
	buf []byte
	// dropped counts the bytes of an over-cap line being discarded; zero
	// when the current line is being kept.
	dropped int64
}

// feed consumes chunk. line gets each completed line without its "\n" or
// "\r\n"; the slice is valid only during the call. oversized gets the length
// of each line that was over the cap.
func (l *lineAssembler) feed(chunk []byte, line func([]byte), oversized func(size int64)) {
	for len(chunk) > 0 {
		part, rest, ended := bytes.Cut(chunk, []byte{'\n'})
		chunk = rest
		switch {
		case l.dropped > 0:
			l.dropped += int64(len(part))
		case len(l.buf)+len(part) > maxEventBytes:
			l.dropped = int64(len(l.buf) + len(part))
			l.buf = nil
		case ended && len(l.buf) == 0:
			// The whole line is in this chunk: no copy.
			line(bytes.TrimSuffix(part, []byte{'\r'}))
			continue
		default:
			l.buf = append(l.buf, part...)
		}
		if ended {
			l.finish(line, oversized)
		}
	}
}

// finish ends the current line, if there is one. Call it at end of stream for
// a last line that has no newline.
func (l *lineAssembler) finish(line func([]byte), oversized func(size int64)) {
	switch {
	case l.dropped > 0:
		size := l.dropped
		l.dropped = 0
		oversized(size)
		return
	case len(l.buf) > 0:
		line(bytes.TrimSuffix(l.buf, []byte{'\r'}))
	default:
		line(nil)
	}
	if cap(l.buf) > lineBufferKeep {
		l.buf = nil
	} else {
		l.buf = l.buf[:0]
	}
}

// pending reports whether part of a line is waiting for its end.
func (l *lineAssembler) pending() bool { return len(l.buf) > 0 || l.dropped > 0 }

// readLines reads r to its end, handing over each line as lineAssembler.feed
// does. No line, whatever its length, stops it: the only error it returns is
// a failed read of r itself (nil at EOF).
func readLines(r io.Reader, line func([]byte), oversized func(size int64)) error {
	br := bufio.NewReaderSize(r, 64*1024)
	var lines lineAssembler
	for {
		chunk, err := br.ReadSlice('\n')
		lines.feed(chunk, line, oversized)
		if err == nil || errors.Is(err, bufio.ErrBufferFull) {
			continue
		}
		if lines.pending() {
			lines.finish(line, oversized)
		}
		if errors.Is(err, io.EOF) {
			return nil
		}
		return err
	}
}

// oversizedEventNote is what stands in for a line that was over the cap.
func oversizedEventNote(size int64) string {
	return fmt.Sprintf("skipped an oversized event of %d bytes (the limit is %d)", size, maxEventBytes)
}
