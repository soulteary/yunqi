package utils

import (
	"encoding/binary"
	"slices"
	"testing"
)

func TestWAVDurationReadsDataHeaderBeforeFormatAndSkipsOddChunks(t *testing.T) {
	header := []byte("RIFF\x00\x00\x00\x00WAVE")
	oddChunk := append([]byte("JUNK\x01\x00\x00\x00"), 'x', 0)
	data := []byte("data\x04\x00\x00\x00abcd")
	format := []byte("fmt \x10\x00\x00\x00")
	formatBody := make([]byte, 16)
	binary.LittleEndian.PutUint32(formatBody[8:12], 2)
	input := slices.Concat(header, oddChunk, data, format, formatBody)
	if got := wavDurationSeconds(input); got != 2 {
		t.Fatalf("out-of-order WAV duration = %v, want 2", got)
	}
	for _, truncated := range [][]byte{input[:8], slices.Concat(header, data), slices.Concat(header, format)} {
		if got := wavDurationSeconds(truncated); got != 0 {
			t.Fatalf("incomplete WAV duration = %v", got)
		}
	}
}

func TestEBMLScannerStopsOnTruncatedHeadersAndNestedCallback(t *testing.T) {
	seen := 0
	callback := func(id uint32, payload []byte) bool {
		seen++
		if id != 0x81 || !slices.Equal(payload, []byte{7}) {
			t.Fatalf("nested element = %#x %v", id, payload)
		}
		return false
	}
	segment := []byte{0x18, 0x53, 0x80, 0x67, 0x83, 0x81, 0x81, 0x07}
	if completed := scanEBML(segment, 0, len(segment), 0, callback); completed || seen != 1 {
		t.Fatalf("nested stop was ignored: completed=%t visited=%d", completed, seen)
	}
	for _, incomplete := range [][]byte{{0x00, 0x00}, {0x40, 0x01}, {0x81, 0x00}} {
		if completed := scanEBML(incomplete, 0, len(incomplete), 0, callback); !completed {
			t.Fatalf("truncated header aborted valid prior scan: %v", incomplete)
		}
	}
	if seen != 1 {
		t.Fatalf("incomplete header emitted a visitor event: %d", seen)
	}
}
