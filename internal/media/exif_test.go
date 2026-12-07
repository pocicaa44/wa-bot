package media

import (
	"encoding/binary"
	"testing"
)

func makeMinimalVP8(width, height uint16) []byte {
	vp8 := make([]byte, 12)
	vp8[3], vp8[4], vp8[5] = 0x9d, 0x01, 0x2a
	binary.LittleEndian.PutUint16(vp8[6:8], width)
	binary.LittleEndian.PutUint16(vp8[8:10], height)
	return encodeWebPChunks([]riffChunk{{fourCC: [4]byte{'V', 'P', '8', ' '}, data: vp8}})
}

func makeMinimalVP8L(width, height uint32, alpha bool) []byte {
	vp8l := make([]byte, 9)
	vp8l[0] = 0x2f
	bits := (width - 1) | ((height - 1) << 14)
	if alpha {
		bits |= 1 << 28
	}
	binary.LittleEndian.PutUint32(vp8l[1:5], bits)
	return encodeWebPChunks([]riffChunk{{fourCC: [4]byte{'V', 'P', '8', 'L'}, data: vp8l}})
}

func TestInjectAndExtractStickerMetadataVP8(t *testing.T) {
	raw := makeMinimalVP8(512, 512)
	out, err := InjectStickerMetadata(raw, "sm1", "@imagoodppl")
	if err != nil {
		t.Fatalf("InjectStickerMetadata failed: %v", err)
	}

	meta, err := ExtractStickerMetadata(out)
	if err != nil {
		t.Fatalf("ExtractStickerMetadata failed: %v", err)
	}
	if meta.PackName != "sm1" || meta.PackPublisher != "@imagoodppl" {
		t.Fatalf("unexpected metadata: %+v", meta)
	}

	chunks, err := parseWebPChunks(out)
	if err != nil {
		t.Fatalf("reparse failed: %v", err)
	}
	if string(chunks[0].fourCC[:]) != "VP8X" {
		t.Fatalf("expected VP8X first chunk, got %s", string(chunks[0].fourCC[:]))
	}
	if chunks[0].data[0]&vp8xFlagExif == 0 {
		t.Fatal("expected VP8X EXIF flag to be set")
	}
}

func TestInjectAndExtractStickerMetadataVP8LAlpha(t *testing.T) {
	raw := makeMinimalVP8L(512, 512, true)
	out, err := InjectStickerMetadata(raw, "pack", "pub")
	if err != nil {
		t.Fatalf("InjectStickerMetadata failed: %v", err)
	}

	chunks, err := parseWebPChunks(out)
	if err != nil {
		t.Fatalf("reparse failed: %v", err)
	}
	if chunks[0].data[0]&(vp8xFlagExif|vp8xFlagAlpha) != (vp8xFlagExif | vp8xFlagAlpha) {
		t.Fatalf("expected both EXIF and Alpha flags in VP8X, got 0x%x", chunks[0].data[0])
	}

	meta, err := ExtractStickerMetadata(out)
	if err != nil {
		t.Fatalf("ExtractStickerMetadata failed: %v", err)
	}
	if meta.PackName != "pack" || meta.PackPublisher != "pub" {
		t.Fatalf("unexpected metadata: %+v", meta)
	}
}

func TestAddStickerMetadataFallbackOnInvalidInput(t *testing.T) {
	bad := []byte("not-a-webp")
	got := AddStickerMetadata(bad, "sm1", "@imagoodppl")
	if string(got) != string(bad) {
		t.Fatalf("expected fallback to original buffer")
	}
}
