package engine

import (
	"errors"
	"io"
	"strings"
	"testing"
	"testing/iotest"
)

type readLinesResult struct {
	lines     []string
	oversized []int64
	err       error
}

func collectLines(r io.Reader) readLinesResult {
	var got readLinesResult
	got.err = readLines(r,
		func(line []byte) { got.lines = append(got.lines, string(line)) },
		func(size int64) { got.oversized = append(got.oversized, size) })
	return got
}

// Lines around the reader's own buffer size, CRLF, an empty line and a last
// line without a newline, also when the data comes in one byte at a time.
func TestReadLinesAnyLength(t *testing.T) {
	long := strings.Repeat("y", 3<<20)
	want := []string{"a", "", strings.Repeat("x", 64*1024), long, "crlf", "tail"}
	input := "a\n\n" + want[2] + "\n" + long + "\ncrlf\r\ntail"
	for name, r := range map[string]io.Reader{
		"at once":  strings.NewReader(input),
		"data+EOF": iotest.DataErrReader(strings.NewReader(input)),
		"halves":   iotest.HalfReader(strings.NewReader(input)),
	} {
		got := collectLines(r)
		if got.err != nil || len(got.oversized) != 0 || strings.Join(got.lines, "|") != strings.Join(want, "|") {
			t.Errorf("%s: %d lines, oversized %v, err %v", name, len(got.lines), got.oversized, got.err)
		}
	}
}

func TestReadLinesSkipsOverCapLine(t *testing.T) {
	exact := strings.Repeat("e", maxEventBytes)
	over := strings.Repeat("o", maxEventBytes+12345)

	got := collectLines(strings.NewReader("before\n" + over + "\n" + exact + "\nafter\n"))
	if got.err != nil || len(got.lines) != 3 || got.lines[0] != "before" || len(got.lines[1]) != maxEventBytes ||
		got.lines[2] != "after" {
		t.Fatalf("lines = %d, err = %v", len(got.lines), got.err)
	}
	if len(got.oversized) != 1 || got.oversized[0] != int64(len(over)) {
		t.Errorf("oversized = %v, want [%d]", got.oversized, len(over))
	}

	// An over-cap line that the stream ends in the middle of is reported too.
	got = collectLines(strings.NewReader(over))
	if got.err != nil || len(got.lines) != 0 || len(got.oversized) != 1 || got.oversized[0] != int64(len(over)) {
		t.Errorf("unterminated: lines %d, oversized %v, err %v", len(got.lines), got.oversized, got.err)
	}
}

func TestReadLinesReportsReadError(t *testing.T) {
	boom := errors.New("boom")
	got := collectLines(io.MultiReader(strings.NewReader("one\npart"), iotest.ErrReader(boom)))
	if !errors.Is(got.err, boom) || strings.Join(got.lines, "|") != "one|part" {
		t.Errorf("lines = %q, err = %v", got.lines, got.err)
	}
}

func TestLineAssemblerDropsItsLargeBuffer(t *testing.T) {
	var l lineAssembler
	ignore := func([]byte) {}
	l.feed([]byte(strings.Repeat("x", 4<<20)), ignore, nil)
	l.feed([]byte("\n"), ignore, nil)
	if cap(l.buf) > lineBufferKeep {
		t.Errorf("kept a %d byte buffer", cap(l.buf))
	}
}
