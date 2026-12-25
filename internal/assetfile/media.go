package assetfile

// validWAV needs one format description, then samples, in a RIFF file with no
// chunk that sound tools don't write.
func validWAV(data []byte) bool {
	described, samples := false, false
	sound := riffChunks(data, "WAVE", func(kind string, body []byte) bool {
		switch kind {
		case "fmt ":
			if described || len(body) < 16 || le16(body, 2) == 0 || le32(body, 4) == 0 {
				return false
			}
			described = true
		case "data":
			if !described || samples || len(body) == 0 {
				return false
			}
			samples = true
		case "fact", "LIST", "cue ", "smpl", "inst", "bext", "PEAK", "JUNK", "FLLR":
		default:
			return false
		}
		return true
	})
	return sound && samples
}

// mp4Boxes walks a run of boxes and calls visit for each. It is false unless
// they fill data exactly. A box that runs "to the end of the file" is refused:
// its length can't be checked.
func mp4Boxes(data []byte, visit func(kind string, body []byte) bool) bool {
	at := 0
	for len(data)-at >= 8 {
		size, header := be32(data, at), 8
		if size == 1 {
			if len(data)-at < 16 || be32(data, at+8) != 0 {
				return false
			}
			size, header = be32(data, at+12), 16
		}
		if size < header || size > len(data)-at || !visit(string(data[at+4:at+8]), data[at+header:at+size]) {
			return false
		}
		at += size
	}
	return at == len(data)
}

// validMP4 needs the file type first, a movie description with a header and a
// track, and media data.
func validMP4(data []byte) bool {
	seen := map[string]bool{}
	sound := mp4Boxes(data, func(kind string, body []byte) bool {
		if first := len(seen) == 0; first != (kind == "ftyp") {
			return false
		}
		seen[kind] = true
		switch kind {
		case "ftyp":
			return len(body) >= 8 && len(body)%4 == 0
		case "moov":
			return validMovie(body)
		case "mdat", "free", "skip", "wide", "moof", "mfra", "sidx", "styp", "meta", "pdin", "uuid":
			return true
		}
		return false
	})
	return sound && seen["moov"] && seen["mdat"]
}

func validMovie(body []byte) bool {
	hasHeader, hasTrack := false, false
	sound := mp4Boxes(body, func(kind string, inner []byte) bool {
		hasHeader = hasHeader || kind == "mvhd"
		hasTrack = hasTrack || kind == "trak"
		return kind != "mvhd" || len(inner) == 100 || len(inner) == 112
	})
	return sound && hasHeader && hasTrack
}
