package assetfile

import (
	"bytes"
	"hash/crc32"
)

const pngSignature = "\x89PNG\r\n\x1a\n"

// validPNG walks the chunks: IHDR first, image data, IEND as the last bytes,
// every checksum right.
func validPNG(data []byte) bool {
	if !bytes.HasPrefix(data, []byte(pngSignature)) {
		return false
	}
	hasData := false
	for at, first := len(pngSignature), true; len(data)-at >= 12; first = false {
		size := be32(data, at)
		if size > len(data)-at-12 {
			return false
		}
		kind, body := string(data[at+4:at+8]), data[at+8:at+8+size]
		if crc32.ChecksumIEEE(data[at+4:at+8+size]) != uint32(be32(data, at+8+size)) || first != (kind == "IHDR") {
			return false
		}
		at += 12 + size
		switch kind {
		case "IHDR":
			if size != 13 || be32(body, 0) == 0 || be32(body, 4) == 0 || !validPNGDepth(body[8], body[9]) || body[10] != 0 || body[11] != 0 || body[12] > 1 {
				return false
			}
		case "IDAT":
			// The first bytes are a zlib header.
			if !hasData && size >= 2 && (body[0]&0x0f != 8 || be16(body, 0)%31 != 0) {
				return false
			}
			hasData = hasData || size > 0
		case "IEND":
			return size == 0 && hasData && at == len(data)
		}
	}
	return false
}

func validPNGDepth(depth, color byte) bool {
	switch color {
	case 0:
		return depth == 1 || depth == 2 || depth == 4 || depth == 8 || depth == 16
	case 3:
		return depth == 1 || depth == 2 || depth == 4 || depth == 8
	case 2, 4, 6:
		return depth == 8 || depth == 16
	}
	return false
}

// validJPEG walks the segments: a frame header with a size, at least one scan,
// and the end marker as the last bytes.
func validJPEG(data []byte) bool {
	if len(data) < 4 || data[0] != 0xff || data[1] != 0xd8 {
		return false
	}
	frame, scan := false, false
	for at := 2; at+2 <= len(data); {
		if data[at] != 0xff {
			return false
		}
		marker := data[at+1]
		if marker == 0xff { // a fill byte
			at++
			continue
		}
		at += 2
		if marker == 0xd9 {
			return frame && scan && at == len(data)
		}
		// Every other marker outside a scan has a length. TEM and restart
		// markers have none and do not belong here.
		if marker < 0xc0 || (marker >= 0xd0 && marker <= 0xd8) || at+2 > len(data) {
			return false
		}
		size := be16(data, at)
		if size < 2 || size > len(data)-at {
			return false
		}
		body := data[at+2 : at+size]
		at += size
		switch {
		case marker >= 0xc0 && marker <= 0xcf && marker != 0xc4 && marker != 0xc8 && marker != 0xcc:
			if len(body) < 6 || be16(body, 1) == 0 || be16(body, 3) == 0 || len(body) != 6+3*int(body[5]) {
				return false
			}
			frame = true
		case marker == 0xda:
			if !frame || len(body) < 1 || len(body) != 4+2*int(body[0]) {
				return false
			}
			scan = true
			at = jpegScanEnd(data, at)
		}
	}
	return false
}

// jpegScanEnd is the offset of the marker that ends the scan data at start: in
// it, 0xff is only ever followed by a zero, a restart marker or a fill byte.
func jpegScanEnd(data []byte, start int) int {
	for at := start; ; {
		offset := bytes.IndexByte(data[at:], 0xff)
		if offset < 0 || at+offset+1 >= len(data) {
			return len(data)
		}
		at += offset
		if next := data[at+1]; next != 0 && next != 0xff && (next < 0xd0 || next > 0xd7) {
			return at
		}
		at++
	}
}

// validGIF walks the blocks: a screen with a size, at least one image, and the
// trailer as the last byte.
func validGIF(data []byte) bool {
	if len(data) < 13 || (string(data[:6]) != "GIF87a" && string(data[:6]) != "GIF89a") || le16(data, 6) == 0 || le16(data, 8) == 0 {
		return false
	}
	at := 13 + gifPaletteSize(data[10])
	hasImage := false
	for at < len(data) {
		switch data[at] {
		case 0x3b:
			return hasImage && at == len(data)-1
		case 0x21:
			if at+2 > len(data) {
				return false
			}
			// Graphic control, comment, plain text and application.
			if label := data[at+1]; label != 0xf9 && label != 0xfe && label != 0x01 && label != 0xff {
				return false
			}
			at = gifBlocksEnd(data, at+2)
		case 0x2c:
			if at+10 > len(data) || le16(data, at+5) == 0 || le16(data, at+7) == 0 {
				return false
			}
			at += 10 + gifPaletteSize(data[at+9])
			if at+1 >= len(data) || data[at] < 2 || data[at] > 8 || data[at+1] == 0 {
				return false
			}
			at = gifBlocksEnd(data, at+1)
			hasImage = true
		default:
			return false
		}
	}
	return false
}

func gifPaletteSize(flags byte) int {
	if flags&0x80 == 0 {
		return 0
	}
	return 3 << (flags&7 + 1)
}

// gifBlocksEnd is the offset after a run of length-prefixed blocks and the
// zero that ends it, or past the data when it has no end.
func gifBlocksEnd(data []byte, at int) int {
	for at < len(data) {
		size := int(data[at])
		at += 1 + size
		if size == 0 {
			return at
		}
	}
	return len(data) + 1
}

// riffChunks walks a RIFF file of the given form and calls visit for each
// chunk. It is false unless the chunks fill the file exactly.
func riffChunks(data []byte, form string, visit func(kind string, body []byte) bool) bool {
	if len(data) < 12 || string(data[:4]) != "RIFF" || string(data[8:12]) != form || le32(data, 4) != len(data)-8 {
		return false
	}
	at := 12
	for len(data)-at >= 8 {
		size := le32(data, at+4)
		if size > len(data)-at-8 || !visit(string(data[at:at+4]), data[at+8:at+8+size]) {
			return false
		}
		at += 8 + size
		if size%2 == 1 { // padded to an even length
			if at >= len(data) || data[at] != 0 {
				return false
			}
			at++
		}
	}
	return at == len(data)
}

// validWebP needs image data with a sound header, alone or in an animation's
// frames, and no chunk WebP does not define.
func validWebP(data []byte) bool {
	hasImage := false
	sound := riffChunks(data, "WEBP", func(kind string, body []byte) bool {
		switch kind {
		case "VP8 ":
			hasImage = true
			return validVP8(body)
		case "VP8L":
			hasImage = true
			return validVP8L(body)
		case "VP8X":
			return len(body) == 10
		case "ANIM":
			return len(body) == 6
		case "ANMF":
			hasImage = true
			return validWebPFrame(body)
		case "ALPH", "ICCP", "EXIF", "XMP ":
			return true
		}
		return false
	})
	return sound && hasImage
}

func validVP8(body []byte) bool {
	return len(body) > 10 && body[0]&1 == 0 && string(body[3:6]) == "\x9d\x01\x2a" && le16(body, 6)&0x3fff != 0 && le16(body, 8)&0x3fff != 0
}

func validVP8L(body []byte) bool {
	return len(body) > 5 && body[0] == 0x2f && body[4]>>5 == 0
}

// validWebPFrame is an animation frame: 16 bytes, then its own chunks.
func validWebPFrame(body []byte) bool {
	if len(body) < 24 {
		return false
	}
	hasImage := false
	at := 16
	for len(body)-at >= 8 {
		kind, size := string(body[at:at+4]), le32(body, at+4)
		if size > len(body)-at-8 {
			return false
		}
		chunk := body[at+8 : at+8+size]
		switch kind {
		case "ALPH":
		case "VP8 ":
			hasImage = validVP8(chunk)
		case "VP8L":
			hasImage = validVP8L(chunk)
		default:
			return false
		}
		at += 8 + size + size%2
	}
	return hasImage && at == len(body)
}

// maxIcons is more sizes than an icon file has in practice.
const maxIcons = 64

// validICO needs every icon in the directory to be a PNG or a bitmap. The
// directory is checked first: its icons share no bytes, so checking each one
// reads the file once at most, however many there are.
func validICO(data []byte) bool {
	parts, ok := iconParts(data)
	if !ok {
		return false
	}
	for _, part := range parts {
		icon := data[part.start:part.end]
		if !validPNG(icon) && !validIconBitmap(icon) {
			return false
		}
	}
	return true
}

// iconParts is where each icon of the directory is, false unless they fill the
// file with nothing between them and no two are the same bytes.
func iconParts(data []byte) ([]span, bool) {
	if len(data) < 22 || le16(data, 0) != 0 || le16(data, 2) != 1 || le16(data, 4) == 0 {
		return nil, false
	}
	count := le16(data, 4)
	if count > maxIcons || 6+16*count > len(data) {
		return nil, false
	}
	parts := make([]span, 0, count)
	total := 0
	for i := range count {
		entry := data[6+16*i:]
		size, at := le32(entry, 8), le32(entry, 12)
		if size < 40 || at > len(data) || size > len(data)-at {
			return nil, false
		}
		total += size
		parts = append(parts, span{at, at + size})
	}
	// fills allows two parts to be the same bytes; the total does not.
	return parts, total == len(data)-6-16*count && fills(parts, data, 6+16*count, 1)
}

// validIconBitmap is a 40-byte bitmap header with exactly the pixels it
// describes: the image, then a one-bit mask of the same size.
func validIconBitmap(icon []byte) bool {
	if le32(icon, 0) != 40 || le16(icon, 12) != 1 || le32(icon, 16) != 0 {
		return false
	}
	width, height, depth := le32(icon, 4), le32(icon, 8)/2, le16(icon, 14)
	if width == 0 || width > 1024 || height == 0 || height > 1024 {
		return false
	}
	palette := 0
	switch depth {
	case 1, 4, 8:
		if palette = le32(icon, 32); palette == 0 {
			palette = 1 << depth
		}
		if palette > 1<<depth {
			return false
		}
	case 24, 32:
	default:
		return false
	}
	pixels := (width*depth + 31) / 32 * 4 * height
	mask := (width + 31) / 32 * 4 * height
	return len(icon) == 40+4*palette+pixels+mask
}
