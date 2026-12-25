package assetfile

import (
	"bytes"
	"compress/zlib"
	"encoding/binary"
	"image"
	"image/color"
	"image/gif"
	"image/jpeg"
	"image/png"
	"strings"
	"testing"
)

func number(order binary.ByteOrder, values ...any) string {
	var out bytes.Buffer
	for _, value := range values {
		if err := binary.Write(&out, order, value); err != nil {
			panic(err)
		}
	}
	return out.String()
}

func big(values ...any) string    { return number(binary.BigEndian, values...) }
func little(values ...any) string { return number(binary.LittleEndian, values...) }

func encoded(t *testing.T, encode func(out *bytes.Buffer) error) string {
	t.Helper()
	var out bytes.Buffer
	if err := encode(&out); err != nil {
		t.Fatal(err)
	}
	return out.String()
}

func riff(form string, chunks ...string) string {
	body := form + strings.Join(chunks, "")
	return "RIFF" + little(uint32(len(body))) + body
}

func riffChunk(kind, body string) string {
	chunk := kind + little(uint32(len(body))) + body
	if len(body)%2 == 1 {
		chunk += "\x00"
	}
	return chunk
}

func box(kind, body string) string { return big(uint32(8+len(body))) + kind + body }

const headTable = "\x00\x01\x00\x00\x00\x01\x00\x00\x00\x00\x00\x00\x5f\x0f\x3c\xf5" +
	"\x00\x00\x03\xe8\x00\x00\x00\x00\x00\x00\x00\x00\x00\x00\x00\x00\x00\x00\x00\x00\x00\x00\x00\x00\x00\x00\x00\x00\x00\x00\x00\x00\x00\x00\x00\x00\x00\x00"

type fontTable struct{ tag, body string }

var fontTables = []fontTable{{"cmap", "\x00\x00\x00\x00"}, {"head", headTable}, {"maxp", "\x00\x00\x50\x00\x00\x01\x00\x00"}}

func sfnt(flavor uint32, tables []fontTable) string {
	directory, body := big(flavor, uint16(len(tables)), uint16(0), uint16(0), uint16(0)), ""
	for _, table := range tables {
		directory += table.tag + big(uint32(0), uint32(12+16*len(tables)+len(body)), uint32(len(table.body)))
		body += table.body + strings.Repeat("\x00", -len(table.body)&3)
	}
	return directory + body
}

func woff(t *testing.T, tables []fontTable) string {
	directory, body := "", ""
	for _, table := range tables {
		packed := encoded(t, func(out *bytes.Buffer) error {
			writer := zlib.NewWriter(out)
			if _, err := writer.Write([]byte(table.body)); err != nil {
				return err
			}
			return writer.Close()
		})
		if len(packed) >= len(table.body) {
			packed = table.body
		}
		directory += table.tag + big(uint32(44+20*len(tables)+len(body)), uint32(len(packed)), uint32(len(table.body)), uint32(0))
		body += packed + strings.Repeat("\x00", -len(packed)&3)
	}
	size := 44 + len(directory) + len(body)
	return "wOFF" + big(uint32(trueTypeFlavor), uint32(size), uint16(len(tables)), uint16(0), uint32(0), uint32(0), uint32(0), uint32(0), uint32(0), uint32(0), uint32(0)) + directory + body
}

func woff2(directory string, count int, stream string) string {
	size := 48 + len(directory) + len(stream)
	return "wOF2" + big(uint32(trueTypeFlavor), uint32(size), uint16(count), uint16(0), uint32(0), uint32(len(stream)), uint32(0),
		uint32(0), uint32(0), uint32(0), uint32(0), uint32(0)) + directory + stream
}

// samples is one sound file of each format, by name.
func samples(t *testing.T) map[string]string {
	picture := image.NewPaletted(image.Rect(0, 0, 40, 30), color.Palette{color.Black, color.White})
	for i := range picture.Pix {
		picture.Pix[i] = uint8(i * 7 % 2)
	}
	pngFile := encoded(t, func(out *bytes.Buffer) error { return png.Encode(out, picture) })
	bitmap := little(uint32(40), uint32(16), uint32(32), uint16(1), uint16(32), uint32(0), uint32(0), uint32(0), uint32(0), uint32(0), uint32(0)) + strings.Repeat("\x01", 16*16*4+16*4)
	directory := little(uint16(0), uint16(1), uint16(2)) +
		"\x28\x1e\x00\x00" + little(uint16(1), uint16(32), uint32(len(pngFile)), uint32(38)) +
		"\x10\x10\x00\x00" + little(uint16(1), uint16(32), uint32(len(bitmap)), uint32(38+len(pngFile)))
	return map[string]string{
		"a.png": pngFile,
		"a.jpg": encoded(t, func(out *bytes.Buffer) error { return jpeg.Encode(out, picture, nil) }),
		"a.gif": encoded(t, func(out *bytes.Buffer) error {
			return gif.EncodeAll(out, &gif.GIF{Image: []*image.Paletted{picture, picture}, Delay: []int{1, 1}})
		}),
		"a.webp":  riff("WEBP", riffChunk("VP8X", strings.Repeat("\x00", 10)), riffChunk("VP8L", "\x2f\x00\x00\x00\x00\x88\x88\x08")),
		"a.ico":   directory + pngFile + bitmap,
		"a.ttf":   sfnt(trueTypeFlavor, fontTables),
		"a.otf":   sfnt(openTypeFlavor, fontTables),
		"a.woff":  woff(t, fontTables),
		"a.woff2": woff2("\x00\x04\x01\x36\x04\x08", 3, "brotli!!"),
		"a.wav":   riff("WAVE", riffChunk("fmt ", little(uint16(1), uint16(1), uint32(8000), uint32(8000), uint16(1), uint16(8))), riffChunk("data", "\x80\x81\x82")),
		"a.mp4":   box("ftyp", "isom\x00\x00\x02\x00isom") + box("moov", box("mvhd", strings.Repeat("\x00", 100))+box("trak", "")) + box("mdat", "frames"),
	}
}

func kindOf(name string) Kind {
	switch name {
	case "a.ttf", "a.otf", "a.woff", "a.woff2":
		return Font
	case "a.wav", "a.mp4":
		return Media
	}
	return Image
}

func TestCheckAcceptsSoundFiles(t *testing.T) {
	files := samples(t)
	for name, data := range files {
		if got := Check(name, []byte(data)); got != kindOf(name) || Claimed(name) != got {
			t.Errorf("%s: %q, want %q", name, got, kindOf(name))
		}
		if got := Check("dir/"+strings.ToUpper(name), []byte(data)); got != kindOf(name) {
			t.Errorf("%s in capitals: %q", name, got)
		}
	}
	for extension := range formats {
		if _, found := files["a"+extension]; !found && extension != ".jpeg" {
			t.Errorf("no sample for %s", extension)
		}
	}
}

// Image data that does not match its checksum was written by something else.
func TestCheckRefusesAWrongChecksum(t *testing.T) {
	data := []byte(samples(t)["a.png"])
	data[len(data)-13] ^= 1 // the last byte of the image data's checksum
	if Check("a.png", data) != None {
		t.Error("a PNG with a wrong checksum is accepted")
	}
}

// An icon's directory is refused for its layout alone, before any icon in it is
// looked at: entries that name the same bytes cost nothing.
func TestIconsShareNoBytes(t *testing.T) {
	icon := samples(t)["a.png"]
	file := func(count int, body string, place func(i int) (size, at int)) []byte {
		directory := little(uint16(0), uint16(1), uint16(count))
		for i := range count {
			size, at := place(i)
			directory += "\x10\x10\x00\x00" + little(uint16(1), uint16(32), uint32(size), uint32(6+16*count+at))
		}
		return []byte(directory + body)
	}
	many := func(count int) []byte {
		return file(count, strings.Repeat(icon, count), func(i int) (int, int) { return len(icon), i * len(icon) })
	}
	for _, count := range []int{1, 2, maxIcons} {
		if Check("a.ico", many(count)) != Image {
			t.Errorf("%d icons, each its own bytes: refused", count)
		}
	}
	for name, data := range map[string][]byte{
		"two entries for one icon":   file(2, icon, func(int) (int, int) { return len(icon), 0 }),
		"an entry inside another":    file(2, icon, func(i int) (int, int) { return len(icon) - 40*i, 40 * i }),
		"one icon twice, one unused": file(2, icon+icon, func(int) (int, int) { return len(icon), 0 }),
		"too many icons":             many(maxIcons + 1),
	} {
		if _, ok := iconParts(data); ok || Check("a.ico", data) != None {
			t.Errorf("%s: accepted", name)
		}
	}
}

// Anything cut off, added or in the middle makes it another file.
func TestCheckRefusesDamagedFiles(t *testing.T) {
	const script = "\nalert(1)//\x00"
	for name, data := range samples(t) {
		// The first bytes are all still there, whatever is wrong after them.
		for length := range len(data) {
			if Check(name, []byte(data[:length])) != None {
				t.Errorf("%s cut to %d of %d bytes is accepted", name, length, len(data))
			}
		}
		for what, changed := range map[string]string{
			"a script after it":       data + script,
			"a script before it":      script + data,
			"a zero-filled tail":      data + strings.Repeat("\x00", 64),
			"a script for its body":   data[:16] + script + strings.Repeat(" ", len(data)),
			"its signature and zeros": data[:12] + strings.Repeat("\x00", len(data)),
		} {
			if Check(name, []byte(changed)) != None {
				t.Errorf("%s with %s is accepted", name, what)
			}
		}
		for other := range formats {
			if same := other == ".ttf" || other == ".otf"; Check("a"+other, []byte(data)) != None && "a"+other != name &&
				!(same && kindOf(name) == Font) && !(other == ".jpeg" && name == "a.jpg") {
				t.Errorf("%s is accepted as %s", name, other)
			}
		}
	}
}

func TestCheckRefusesSpoofedFiles(t *testing.T) {
	good := samples(t)
	gifHead := "GIF89a\x01\x00\x01\x00\x00\x00\x00"
	for name, tc := range map[string]struct{ name, data string }{
		"a GIF signature on a script":       {"a.gif", "GIF89a=1;alert(1)//\x00"},
		"a script in a GIF's header":        {"a.gif", "GIF89a=1;alert(1)//" + strings.Repeat("\x00", 100) + ";"},
		"a GIF with no image":               {"a.gif", gifHead + ";"},
		"a script in no GIF block":          {"a.gif", gifHead + "alert(1);"},
		"a shell script with BM":            {"a.bmp", "BM=1\nrm -rf x\n\x00"},
		"a real-looking bitmap file":        {"a.bmp", "BM" + strings.Repeat("\x00", 60)},
		"a PNG with a chunk changed":        {"a.png", strings.Replace(good["a.png"], "IDAT", "IDAX", 1)},
		"a PNG with no pixels":              {"a.png", good["a.png"][:33] + good["a.png"][len(good["a.png"])-12:]},
		"a JPEG with no picture":            {"a.jpg", "\xff\xd8\xff\xfe\x00\x0calert(1)//\xff\xd9"},
		"a WebP with a chunk of its own":    {"a.webp", riff("WEBP", riffChunk("VP8L", "\x2f\x00\x00\x00\x00\x88"), riffChunk("CODE", "alert(1)"))},
		"a WAV with no samples":             {"a.wav", riff("WAVE", riffChunk("LIST", "alert(1)"))},
		"a WOFF2 signature on a script":     {"a.woff2", "wOF2\x00\x01\x00\x00\x00\x00\x01\x00alert(1)"},
		"a font without a head table":       {"a.ttf", sfnt(trueTypeFlavor, []fontTable{fontTables[0], fontTables[2]})},
		"a font whose head is a script":     {"a.ttf", sfnt(trueTypeFlavor, []fontTable{fontTables[0], {"head", strings.Repeat("x();//", 9)}, fontTables[2]})},
		"an MP4 with no movie":              {"a.mp4", box("ftyp", "isom\x00\x00\x02\x00") + box("mdat", "alert(1)")},
		"an MP4 with no track":              {"a.mp4", box("ftyp", "isom\x00\x00\x02\x00") + box("moov", box("mvhd", strings.Repeat("\x00", 100))) + box("mdat", "x")},
		"an MP4 with no movie header":       {"a.mp4", box("ftyp", "isom\x00\x00\x02\x00") + box("moov", box("trak", "")) + box("mdat", "x")},
		"an MP4 with a box of its own":      {"a.mp4", good["a.mp4"] + box("code", "alert(1)")},
		"an MP4 box to the end of the file": {"a.mp4", good["a.mp4"] + "\x00\x00\x00\x00mdatalert(1)"},
		"an SVG":                            {"a.svg", `<svg onload="x()"/>`},
		"a PDF":                             {"a.pdf", "%PDF-1.7\x00"},
		"a sound format not checked":        {"a.mp3", "ID3\x04\x00\x00\x00\x00\x00\x00"},
		"no extension":                      {"a", good["a.png"]},
		"an empty file":                     {"a.png", ""},
	} {
		if got := Check(tc.name, []byte(tc.data)); got != None {
			t.Errorf("%s: accepted as %q", name, got)
		}
	}
}

// No input may panic, whatever a length in it says.
func FuzzCheck(f *testing.F) {
	for _, seed := range []string{"GIF89a", pngSignature, "\xff\xd8\xff", "RIFF", "wOFF", "wOF2", "\x00\x01\x00\x00", "\x00\x00\x01\x00"} {
		f.Add([]byte(seed + strings.Repeat("\xff", 64)))
	}
	f.Fuzz(func(t *testing.T, data []byte) {
		for extension := range formats {
			Check("a"+extension, data)
		}
	})
}
