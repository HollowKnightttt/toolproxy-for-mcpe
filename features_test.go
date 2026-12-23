package main

import (
	"bytes"
	"encoding/binary"
	"testing"
)

func TestBlockHash(t *testing.T) {
	// The known hashed network ID of air.
	if got := int32(blockHash("air", map[string]any{})); got != -604749536 {
		t.Fatalf("air hash = %d", got)
	}
}

func TestSwapSubChunks(t *testing.T) {
	// A version 9 sub chunk, 1 bit per block, two palette entries, then
	// trailing bytes that must survive.
	build := func(a, b int64) []byte {
		d := []byte{9, 1, 0, 1<<1 | 1}
		d = append(d, make([]byte, 128*4)...)
		d = binary.AppendVarint(d, 2)
		d = binary.AppendVarint(d, a)
		d = binary.AppendVarint(d, b)
		return append(d, 0xaa, 0xbb)
	}
	got := swapSubChunks(build(5, -1000), 1, map[uint32]uint32{5: 700000})
	if !bytes.Equal(got, build(700000, -1000)) {
		t.Fatal("palette not rewritten correctly")
	}
	short := build(5, 6)[:100]
	if !bytes.Equal(swapSubChunks(short, 1, hidden), short) {
		t.Fatal("bad data must be left alone")
	}
}
