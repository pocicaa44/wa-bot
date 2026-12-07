package media

import (
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
)

const (
	vp8xFlagAnim  byte = 0x02
	vp8xFlagExif  byte = 0x08
	vp8xFlagAlpha byte = 0x10
)

// Little-endian TIFF header with WhatsApp custom tag 0x5741 ("AW") at IFD0 (regular stickers).
var webpExifHeaderLE = [22]byte{
	0x49, 0x49, 0x2a, 0x00, 0x08, 0x00, 0x00, 0x00,
	0x01, 0x00, 0x41, 0x57, 0x07, 0x00, 0x00, 0x00,
	0x00, 0x00, 0x16, 0x00, 0x00, 0x00,
}

type StickerMetadata struct {
	PackID        string   `json:"sticker-pack-id,omitempty"`
	PackName      string   `json:"sticker-pack-name,omitempty"`
	PackPublisher string   `json:"sticker-pack-publisher,omitempty"`
	Emojis        []string `json:"emojis,omitempty"`
	SoundSHA256   string   `json:"sound-sha256,omitempty"`
}

type WebPInfo struct {
	Width      uint32
	Height     uint32
	IsAnimated bool
	FrameCount int
	HasAlpha   bool
	HasExif    bool
	ByteLength int
	Metadata   *StickerMetadata
}

type riffChunk struct {
	fourCC [4]byte
	data   []byte
}

func ComputeSoundSHA256(oggPlaintext []byte) string {
	sum := sha256.Sum256(oggPlaintext)
	return base64.StdEncoding.EncodeToString(sum[:])
}

func PackIDFor(packName, publisher string) string {
	sum := sha256.Sum256([]byte("wa-sound-sticker|" + packName + "|" + publisher))
	h := hex.EncodeToString(sum[:16])
	return fmt.Sprintf("%s-%s-%s-%s-%s", h[0:8], h[8:12], h[12:16], h[16:20], h[20:32])
}

func BuildSoundStickerMetadata(packName, publisher string, emojis []string, oggPlaintext []byte) StickerMetadata {
	cleanName := strings.TrimSpace(packName)
	if len(cleanName) > 128 {
		cleanName = cleanName[:128]
	}
	cleanPub := strings.TrimSpace(publisher)
	if len(cleanPub) > 128 {
		cleanPub = cleanPub[:128]
	}
	cleanEmojis := make([]string, 0, len(emojis))
	for _, e := range emojis {
		if trimmed := strings.TrimSpace(e); trimmed != "" {
			cleanEmojis = append(cleanEmojis, trimmed)
		}
	}
	if len(cleanEmojis) == 0 {
		cleanEmojis = []string{"\U0001F50A"}
	}
	meta := StickerMetadata{
		PackID:        PackIDFor(cleanName, cleanPub),
		PackName:      cleanName,
		PackPublisher: cleanPub,
		Emojis:        cleanEmojis,
	}
	if len(oggPlaintext) > 0 {
		meta.SoundSHA256 = ComputeSoundSHA256(oggPlaintext)
	}
	return meta
}

func buildExifPayloadLE(packName, packPublisher string) ([]byte, error) {
	meta := StickerMetadata{
		PackName:      packName,
		PackPublisher: packPublisher,
	}
	payload, err := json.Marshal(meta)
	if err != nil {
		return nil, err
	}
	exif := make([]byte, len(webpExifHeaderLE)+len(payload))
	copy(exif, webpExifHeaderLE[:])
	binary.LittleEndian.PutUint32(exif[14:18], uint32(len(payload)))
	copy(exif[len(webpExifHeaderLE):], payload)
	return exif, nil
}

// buildExifPayloadBE constructs a 26-byte big-endian TIFF ("MM\0*") IFD0 header
// with tag 0x5741 ("WA"), type UNDEFINED (7), count, offset 26, and next-IFD 0.
func buildExifPayloadBE(meta StickerMetadata) ([]byte, error) {
	payload, err := json.Marshal(meta)
	if err != nil {
		return nil, err
	}
	exif := make([]byte, 26+len(payload))
	exif[0], exif[1], exif[2], exif[3] = 0x4d, 0x4d, 0x00, 0x2a
	binary.BigEndian.PutUint32(exif[4:8], 8)
	binary.BigEndian.PutUint16(exif[8:10], 1)
	binary.BigEndian.PutUint16(exif[10:12], 0x5741)
	binary.BigEndian.PutUint16(exif[12:14], 7)
	binary.BigEndian.PutUint32(exif[14:18], uint32(len(payload)))
	binary.BigEndian.PutUint32(exif[18:22], 26)
	binary.BigEndian.PutUint32(exif[22:26], 0)
	copy(exif[26:], payload)
	return exif, nil
}

// AddStickerMetadata embeds WhatsApp sticker pack EXIF metadata into a WebP buffer.
// On parse error, it falls back to returning the original buffer unchanged.
func AddStickerMetadata(webpData []byte, packName, packPublisher string) []byte {
	out, err := InjectStickerMetadata(webpData, packName, packPublisher)
	if err != nil {
		return webpData
	}
	return out
}

func InjectStickerMetadata(webpData []byte, packName, packPublisher string) ([]byte, error) {
	chunks, err := parseWebPChunks(webpData)
	if err != nil {
		return nil, err
	}

	exifData, err := buildExifPayloadLE(packName, packPublisher)
	if err != nil {
		return nil, err
	}

	hasVP8X := false
	filtered := make([]riffChunk, 0, len(chunks)+2)
	for _, ch := range chunks {
		switch string(ch.fourCC[:]) {
		case "EXIF":
			continue
		case "VP8X":
			if len(ch.data) < 10 {
				return nil, errors.New("invalid VP8X chunk length")
			}
			hasVP8X = true
			vp8x := make([]byte, len(ch.data))
			copy(vp8x, ch.data)
			vp8x[0] |= vp8xFlagExif
			filtered = append(filtered, riffChunk{fourCC: ch.fourCC, data: vp8x})
		default:
			filtered = append(filtered, ch)
		}
	}

	if !hasVP8X {
		vp8x, err := synthesizeVP8X(filtered)
		if err != nil {
			return nil, err
		}
		filtered = append([]riffChunk{{fourCC: [4]byte{'V', 'P', '8', 'X'}, data: vp8x}}, filtered...)
	}

	filtered = append(filtered, riffChunk{fourCC: [4]byte{'E', 'X', 'I', 'F'}, data: exifData})
	return encodeWebPChunks(filtered), nil
}

// InjectSoundStickerExif embeds big-endian 0x5741 EXIF metadata (including sound-sha256)
// into a WebP buffer. If the WebP is static and forceAnimatedDurationMs > 0, it wraps
// the image bitstream into a valid animated WebP (VP8X + ANIM + ANMF + EXIF), using
// 2 ANMF frames when both fit within maxBytes for Android/iOS/Web compatibility.
func InjectSoundStickerExif(webpData []byte, meta StickerMetadata, forceAnimatedDurationMs int) ([]byte, error) {
	return InjectSoundStickerExifWithBudget(webpData, meta, forceAnimatedDurationMs, 500_000)
}

func InjectSoundStickerExifWithBudget(webpData []byte, meta StickerMetadata, forceAnimatedDurationMs int, maxBytes int64) ([]byte, error) {
	chunks, err := parseWebPChunks(webpData)
	if err != nil {
		return nil, err
	}

	exifBytes, err := buildExifPayloadBE(meta)
	if err != nil {
		return nil, err
	}

	width, height, hasAlpha, err := inferWebPDimensions(chunks)
	if err != nil {
		return nil, err
	}

	hasAnim := false
	hasAnmf := false
	var vp8xOldFlags byte
	for _, ch := range chunks {
		switch string(ch.fourCC[:]) {
		case "ANIM":
			hasAnim = true
		case "ANMF":
			hasAnmf = true
		case "VP8X":
			if len(ch.data) >= 10 {
				vp8xOldFlags = ch.data[0]
			}
		}
	}

	var outChunks []riffChunk
	if hasAnim && hasAnmf {
		vp8x := make([]byte, 10)
		vp8x[0] = vp8xOldFlags | vp8xFlagAnim | vp8xFlagExif
		if hasAlpha {
			vp8x[0] |= vp8xFlagAlpha
		}
		putUint24LE(vp8x[4:7], width-1)
		putUint24LE(vp8x[7:10], height-1)

		outChunks = append(outChunks, riffChunk{fourCC: [4]byte{'V', 'P', '8', 'X'}, data: vp8x})
		var xmpChunks []riffChunk
		for _, ch := range chunks {
			switch string(ch.fourCC[:]) {
			case "VP8X", "EXIF":
				continue
			case "XMP ":
				xmpChunks = append(xmpChunks, ch)
			default:
				outChunks = append(outChunks, ch)
			}
		}
		outChunks = append(outChunks, riffChunk{fourCC: [4]byte{'E', 'X', 'I', 'F'}, data: exifBytes})
		outChunks = append(outChunks, xmpChunks...)
	} else {
		var frameChunks []riffChunk
		hasBitstream := false
		for _, ch := range chunks {
			tag := string(ch.fourCC[:])
			if tag == "ALPH" || tag == "VP8 " || tag == "VP8L" {
				frameChunks = append(frameChunks, ch)
				if tag == "VP8 " || tag == "VP8L" {
					hasBitstream = true
				}
			}
		}
		if !hasBitstream {
			return nil, errors.New("WebP contains no image bitstream (VP8/VP8L)")
		}

		if forceAnimatedDurationMs > 0 {
			durMs := forceAnimatedDurationMs
			if durMs < 100 {
				durMs = 100
			}
			if durMs > 0xffffff {
				durMs = 0xffffff
			}

			vp8x := make([]byte, 10)
			vp8x[0] = vp8xFlagAnim | vp8xFlagExif
			if hasAlpha {
				vp8x[0] |= vp8xFlagAlpha
			}
			putUint24LE(vp8x[4:7], width-1)
			putUint24LE(vp8x[7:10], height-1)

			anim := make([]byte, 6) // transparent background (0) + infinite loop (0)

			var frameBody bytes.Buffer
			writeChunksBody(&frameBody, frameChunks)
			framePayload := frameBody.Bytes()

			durations := []int{durMs}
			useTwoFrames := maxBytes <= 0 || int64(len(framePayload)*2+len(exifBytes)+256) <= maxBytes
			if useTwoFrames && durMs >= 32 {
				half := durMs / 2
				durations = []int{half, durMs - half}
			}

			outChunks = make([]riffChunk, 0, 3+len(durations))
			outChunks = append(outChunks,
				riffChunk{fourCC: [4]byte{'V', 'P', '8', 'X'}, data: vp8x},
				riffChunk{fourCC: [4]byte{'A', 'N', 'I', 'M'}, data: anim},
			)
			for _, fDur := range durations {
				anmfData := make([]byte, 16+len(framePayload))
				putUint24LE(anmfData[0:3], 0)
				putUint24LE(anmfData[3:6], 0)
				putUint24LE(anmfData[6:9], width-1)
				putUint24LE(anmfData[9:12], height-1)
				putUint24LE(anmfData[12:15], uint32(fDur))
				anmfData[15] = 0x02 // do not blend
				copy(anmfData[16:], framePayload)
				outChunks = append(outChunks, riffChunk{fourCC: [4]byte{'A', 'N', 'M', 'F'}, data: anmfData})
			}
			outChunks = append(outChunks, riffChunk{fourCC: [4]byte{'E', 'X', 'I', 'F'}, data: exifBytes})
		} else {
			vp8x := make([]byte, 10)
			vp8x[0] = vp8xFlagExif
			if hasAlpha {
				vp8x[0] |= vp8xFlagAlpha
			}
			putUint24LE(vp8x[4:7], width-1)
			putUint24LE(vp8x[7:10], height-1)

			outChunks = append(outChunks, riffChunk{fourCC: [4]byte{'V', 'P', '8', 'X'}, data: vp8x})
			outChunks = append(outChunks, frameChunks...)
			outChunks = append(outChunks, riffChunk{fourCC: [4]byte{'E', 'X', 'I', 'F'}, data: exifBytes})
		}
	}

	return encodeWebPChunks(outChunks), nil
}

func InspectWebP(webpData []byte) (*WebPInfo, error) {
	chunks, err := parseWebPChunks(webpData)
	if err != nil {
		return nil, err
	}
	width, height, hasAlpha, err := inferWebPDimensions(chunks)
	if err != nil {
		return nil, err
	}

	hasAnim := false
	frameCount := 0
	hasExif := false
	for _, ch := range chunks {
		switch string(ch.fourCC[:]) {
		case "ANIM":
			hasAnim = true
		case "ANMF":
			frameCount++
		case "EXIF":
			hasExif = true
		}
	}

	meta, _ := ExtractStickerMetadata(webpData)
	return &WebPInfo{
		Width:      width,
		Height:     height,
		IsAnimated: hasAnim && frameCount > 0,
		FrameCount: frameCount,
		HasAlpha:   hasAlpha,
		HasExif:    hasExif,
		ByteLength: len(webpData),
		Metadata:   meta,
	}, nil
}

func ExtractStickerMetadata(webpData []byte) (*StickerMetadata, error) {
	chunks, err := parseWebPChunks(webpData)
	if err != nil {
		return nil, err
	}
	for _, ch := range chunks {
		if string(ch.fourCC[:]) != "EXIF" {
			continue
		}
		payload := ch.data
		// Big-endian 26-byte TIFF ("MM\0*")
		if len(payload) >= 26 && payload[0] == 0x4d && payload[1] == 0x4d && binary.BigEndian.Uint16(payload[10:12]) == 0x5741 {
			jsonLen := int(binary.BigEndian.Uint32(payload[14:18]))
			jsonOff := int(binary.BigEndian.Uint32(payload[18:22]))
			if jsonOff+jsonLen > len(payload) {
				return nil, errors.New("BE EXIF payload truncated")
			}
			var meta StickerMetadata
			if err := json.Unmarshal(payload[jsonOff:jsonOff+jsonLen], &meta); err != nil {
				return nil, err
			}
			return &meta, nil
		}
		// Little-endian 22-byte TIFF ("II*\0")
		if len(payload) >= len(webpExifHeaderLE) && payload[0] == 0x49 && payload[1] == 0x49 {
			jsonLen := int(binary.LittleEndian.Uint32(payload[14:18]))
			if len(webpExifHeaderLE)+jsonLen > len(payload) {
				return nil, errors.New("LE EXIF payload truncated")
			}
			var meta StickerMetadata
			if err := json.Unmarshal(payload[len(webpExifHeaderLE):len(webpExifHeaderLE)+jsonLen], &meta); err != nil {
				return nil, err
			}
			return &meta, nil
		}
		return nil, errors.New("unsupported EXIF header format")
	}
	return nil, errors.New("EXIF chunk not found")
}

func parseWebPChunks(data []byte) ([]riffChunk, error) {
	if len(data) < 12 || string(data[0:4]) != "RIFF" || string(data[8:12]) != "WEBP" {
		return nil, errors.New("not a valid RIFF WEBP buffer")
	}

	riffSize := int(binary.LittleEndian.Uint32(data[4:8]))
	end := 8 + riffSize
	if end > len(data) {
		end = len(data)
	}

	var chunks []riffChunk
	offset := 12
	for offset+8 <= end {
		var fourCC [4]byte
		copy(fourCC[:], data[offset:offset+4])
		size := int(binary.LittleEndian.Uint32(data[offset+4 : offset+8]))
		payloadStart := offset + 8
		payloadEnd := payloadStart + size
		if payloadEnd > len(data) {
			return nil, fmt.Errorf("chunk %s exceeds buffer bounds", string(fourCC[:]))
		}
		chunks = append(chunks, riffChunk{
			fourCC: fourCC,
			data:   data[payloadStart:payloadEnd],
		})
		offset = payloadEnd
		if size%2 == 1 {
			offset++
		}
	}

	if len(chunks) == 0 {
		return nil, errors.New("no chunks found in WEBP buffer")
	}
	return chunks, nil
}

func inferWebPDimensions(chunks []riffChunk) (width, height uint32, hasAlpha bool, err error) {
	for _, ch := range chunks {
		switch string(ch.fourCC[:]) {
		case "VP8X":
			if len(ch.data) < 10 {
				return 0, 0, false, errors.New("invalid VP8X chunk length")
			}
			width = readUint24LE(ch.data[4:7]) + 1
			height = readUint24LE(ch.data[7:10]) + 1
			if ch.data[0]&vp8xFlagAlpha != 0 {
				hasAlpha = true
			}
		case "VP8 ":
			if width == 0 && len(ch.data) >= 10 && ch.data[3] == 0x9d && ch.data[4] == 0x01 && ch.data[5] == 0x2a {
				width = uint32(binary.LittleEndian.Uint16(ch.data[6:8]) & 0x3fff)
				height = uint32(binary.LittleEndian.Uint16(ch.data[8:10]) & 0x3fff)
			}
		case "VP8L":
			if len(ch.data) >= 5 && ch.data[0] == 0x2f {
				bits := binary.LittleEndian.Uint32(ch.data[1:5])
				if width == 0 {
					width = (bits & 0x3fff) + 1
					height = ((bits >> 14) & 0x3fff) + 1
				}
				if ((bits >> 28) & 1) == 1 {
					hasAlpha = true
				}
			}
		case "ALPH":
			hasAlpha = true
		}
	}
	if width == 0 || height == 0 {
		return 0, 0, false, errors.New("could not determine WebP canvas dimensions")
	}
	return width, height, hasAlpha, nil
}

func synthesizeVP8X(chunks []riffChunk) ([]byte, error) {
	width, height, hasAlpha, err := inferWebPDimensions(chunks)
	if err != nil {
		return nil, err
	}
	vp8x := make([]byte, 10)
	vp8x[0] = vp8xFlagExif
	if hasAlpha {
		vp8x[0] |= vp8xFlagAlpha
	}
	putUint24LE(vp8x[4:7], width-1)
	putUint24LE(vp8x[7:10], height-1)
	return vp8x, nil
}

func putUint24LE(dst []byte, v uint32) {
	dst[0] = byte(v)
	dst[1] = byte(v >> 8)
	dst[2] = byte(v >> 16)
}

func readUint24LE(src []byte) uint32 {
	return uint32(src[0]) | uint32(src[1])<<8 | uint32(src[2])<<16
}

func writeChunksBody(dst *bytes.Buffer, chunks []riffChunk) {
	for _, ch := range chunks {
		dst.Write(ch.fourCC[:])
		var sz [4]byte
		binary.LittleEndian.PutUint32(sz[:], uint32(len(ch.data)))
		dst.Write(sz[:])
		dst.Write(ch.data)
		if len(ch.data)%2 == 1 {
			dst.WriteByte(0)
		}
	}
}

func encodeWebPChunks(chunks []riffChunk) []byte {
	var body bytes.Buffer
	writeChunksBody(&body, chunks)

	out := make([]byte, 12+body.Len())
	copy(out[0:4], "RIFF")
	binary.LittleEndian.PutUint32(out[4:8], uint32(4+body.Len()))
	copy(out[8:12], "WEBP")
	copy(out[12:], body.Bytes())
	return out
}
