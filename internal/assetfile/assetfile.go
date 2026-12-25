// Package assetfile tells whether a file is a genuine image, font, sound or
// video, by its whole structure and not by its name or its first bytes.
//
// It walks a format's own framing from the first byte to the last: chunk
// lengths and checksums, segment markers, box sizes, table offsets. Nothing is
// decoded, and only a font's 54-byte header is decompressed. No byte is checked
// for more than one part of a file, so the cost is a pass or two over it,
// whatever its tables claim. A file with anything before, after or between its
// parts is not one, and neither is a file in a format this package doesn't
// know. The answer errs towards no.
//
// It says the container is sound. It does not say what the pixels, samples or
// metadata inside it hold.
package assetfile

import (
	"encoding/binary"
	"path"
	"strings"
)

// Kind is what a file is.
type Kind string

// The kinds. None is any other file.
const (
	None  Kind = ""
	Image Kind = "image"
	Font  Kind = "font"
	Media Kind = "media"
)

type format struct {
	kind  Kind
	valid func(data []byte) bool
}

// formats is every format that can be checked, by extension. SVG is left out
// on purpose: it is text and can carry a script.
var formats = map[string]format{
	".png":   {Image, validPNG},
	".jpg":   {Image, validJPEG},
	".jpeg":  {Image, validJPEG},
	".gif":   {Image, validGIF},
	".webp":  {Image, validWebP},
	".ico":   {Image, validICO},
	".ttf":   {Font, validSFNT},
	".otf":   {Font, validSFNT},
	".woff":  {Font, validWOFF},
	".woff2": {Font, validWOFF2},
	".wav":   {Media, validWAV},
	".mp4":   {Media, validMP4},
}

func formatOf(name string) format {
	return formats[strings.ToLower(path.Ext(name))]
}

// Claimed is the kind a file's name claims, None when its extension is not one
// this package can check.
func Claimed(name string) Kind {
	return formatOf(name).kind
}

// Check is the kind of a file from its name and its whole content, None unless
// the content is a sound file of the format the name claims.
func Check(name string, data []byte) Kind {
	claimed := formatOf(name)
	if claimed.valid == nil || !claimed.valid(data) {
		return None
	}
	return claimed.kind
}

// be16 and the others read a number at an offset the caller has checked.
func be16(data []byte, at int) int { return int(binary.BigEndian.Uint16(data[at:])) }
func be32(data []byte, at int) int { return int(binary.BigEndian.Uint32(data[at:])) }
func le16(data []byte, at int) int { return int(binary.LittleEndian.Uint16(data[at:])) }
func le32(data []byte, at int) int { return int(binary.LittleEndian.Uint32(data[at:])) }

func allZero(data []byte) bool {
	for _, value := range data {
		if value != 0 {
			return false
		}
	}
	return true
}
