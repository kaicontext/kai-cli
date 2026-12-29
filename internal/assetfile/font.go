package assetfile

import (
	"bytes"
	"compress/zlib"
	"io"
	"sort"
)

// span is a part of a file, from its first byte to the one after its last.
type span struct {
	start, end int
}

// fills reports whether the parts cover data from start to its end. A gap is
// allowed only as padding: zeros, shorter than align. Two parts may be the
// same bytes, as fonts in the wild share tables, but may not overlap in part.
func fills(parts []span, data []byte, start, align int) bool {
	sort.Slice(parts, func(i, j int) bool {
		if parts[i].start != parts[j].start {
			return parts[i].start < parts[j].start
		}
		return parts[i].end < parts[j].end
	})
	at := start
	for i, part := range parts {
		if i > 0 && part == parts[i-1] {
			continue
		}
		if part.start < at || part.start-at >= max(align, 1) || part.end > len(data) || !allZero(data[at:part.start]) {
			return false
		}
		at = part.end
	}
	return len(data)-at < max(align, 1) && allZero(data[at:])
}

const (
	trueTypeFlavor = 0x00010000
	appleFlavor    = 0x74727565 // "true"
	openTypeFlavor = 0x4f54544f // "OTTO"
	headMagic      = 0x5f0f3cf5
	headSize       = 54
	maxFontTables  = 128
)

func validFlavor(flavor int) bool {
	return flavor == trueTypeFlavor || flavor == appleFlavor || flavor == openTypeFlavor
}

func validHead(head []byte) bool {
	return len(head) == headSize && be32(head, 12) == headMagic
}

func hasFontTables(tables map[string]bool) bool {
	return tables["head"] && tables["maxp"] && tables["cmap"]
}

// validSFNT is a TrueType or OpenType font: a table directory whose tables
// fill the file, with the ones every font has.
func validSFNT(data []byte) bool {
	if len(data) < 12 || !validFlavor(be32(data, 0)) {
		return false
	}
	count := be16(data, 4)
	if count == 0 || count > maxFontTables || 12+16*count > len(data) {
		return false
	}
	tables := map[string]bool{}
	parts := make([]span, 0, count)
	for i := range count {
		entry := data[12+16*i:]
		tag, at, size := string(entry[:4]), be32(entry, 8), be32(entry, 12)
		if tables[tag] || at > len(data) || size > len(data)-at {
			return false
		}
		if tag == "head" && !validHead(data[at:at+size]) {
			return false
		}
		tables[tag] = true
		if size > 0 {
			parts = append(parts, span{at, at + size})
		}
	}
	return hasFontTables(tables) && fills(parts, data, 12+16*count, 4)
}

// validWOFF is an SFNT with each table compressed on its own. Only the 54-byte
// head table is decompressed.
func validWOFF(data []byte) bool {
	if len(data) < 44 || string(data[:4]) != "wOFF" || !validFlavor(be32(data, 4)) || be32(data, 8) != len(data) || be16(data, 14) != 0 {
		return false
	}
	count := be16(data, 12)
	// A private block can hold anything.
	if count == 0 || count > maxFontTables || 44+20*count > len(data) || be32(data, 40) != 0 {
		return false
	}
	tables := map[string]bool{}
	parts := make([]span, 0, count+1)
	for i := range count {
		entry := data[44+20*i:]
		tag, at, packed, size := string(entry[:4]), be32(entry, 4), be32(entry, 8), be32(entry, 12)
		if tables[tag] || packed > size || at > len(data) || packed > len(data)-at {
			return false
		}
		if tag == "head" && !validPackedHead(data[at:at+packed], size) {
			return false
		}
		tables[tag] = true
		if packed > 0 {
			parts = append(parts, span{at, at + packed})
		}
	}
	if at, size := be32(data, 24), be32(data, 28); size > 0 {
		if at > len(data) || size > len(data)-at {
			return false
		}
		parts = append(parts, span{at, at + size})
	}
	return hasFontTables(tables) && fills(parts, data, 44+20*count, 4)
}

func validPackedHead(packed []byte, size int) bool {
	if size != headSize {
		return false
	}
	if len(packed) == size {
		return validHead(packed)
	}
	reader, err := zlib.NewReader(bytes.NewReader(packed))
	if err != nil {
		return false
	}
	head, err := io.ReadAll(io.LimitReader(reader, headSize+1))
	return err == nil && validHead(head)
}

// woff2Tags are the tables a WOFF2 directory names by number.
var woff2Tags = []string{"cmap", "head", "hhea", "hmtx", "maxp", "name", "OS/2", "post", "cvt ", "fpgm", "glyf", "loca", "prep",
	"CFF ", "VORG", "EBDT", "EBLC", "gasp", "hdmx", "kern", "LTSH", "PCLT", "VDMX", "vhea", "vmtx", "BASE", "GDEF", "GPOS", "GSUB",
	"EBSC", "JSTF", "MATH", "CBDT", "CBLC", "COLR", "CPAL", "SVG ", "sbix", "acnt", "avar", "bdat", "bloc", "bsln", "cvar", "fdsc",
	"feat", "fmtx", "fvar", "gvar", "hsty", "just", "lcar", "mort", "morx", "opbd", "prop", "trak", "Zapf", "Silf", "Glat", "Gloc",
	"Feat", "Sill"}

// validWOFF2 checks the header and the table directory, and that the one
// compressed stream after them ends the file. The stream itself is Brotli,
// which is not read.
func validWOFF2(data []byte) bool {
	if len(data) < 48 || string(data[:4]) != "wOF2" || !validFlavor(be32(data, 4)) || be32(data, 8) != len(data) || be16(data, 14) != 0 {
		return false
	}
	count := be16(data, 12)
	if count == 0 || count > maxFontTables || be32(data, 44) != 0 {
		return false
	}
	tables := map[string]bool{}
	at := 48
	for range count {
		if at >= len(data) {
			return false
		}
		flags := data[at]
		at++
		tag := ""
		if number := int(flags & 0x3f); number < len(woff2Tags) {
			tag = woff2Tags[number]
		} else {
			if at+4 > len(data) {
				return false
			}
			tag = string(data[at : at+4])
			at += 4
		}
		size, next, ok := base128(data, at)
		if !ok || tables[tag] || (tag == "head" && size != headSize) {
			return false
		}
		at = next
		// glyf and loca are transformed unless version 3 says not, any other
		// table only when its version is not 0. A transformed one has a
		// second length.
		version := flags >> 6
		if outline := tag == "glyf" || tag == "loca"; outline != (version != 0) {
			if _, at, ok = base128(data, at); !ok {
				return false
			}
		}
		tables[tag] = true
	}
	packed := be32(data, 20)
	if packed == 0 || packed > len(data)-at {
		return false
	}
	parts := []span{{at, at + packed}}
	if start, size := be32(data, 28), be32(data, 32); size > 0 {
		if start > len(data) || size > len(data)-start {
			return false
		}
		parts = append(parts, span{start, start + size})
	}
	return hasFontTables(tables) && fills(parts, data, at, 4)
}

// base128 reads WOFF2's variable-length number, at most five bytes.
func base128(data []byte, at int) (value, next int, ok bool) {
	for i := range 5 {
		if at+i >= len(data) || (i == 0 && data[at] == 0x80) {
			return 0, 0, false
		}
		value = value<<7 | int(data[at+i]&0x7f)
		if data[at+i]&0x80 == 0 {
			return value, at + i + 1, value <= 0xffffffff
		}
	}
	return 0, 0, false
}
