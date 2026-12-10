package media

import (
	"errors"
	"fmt"
	"math"
	"strconv"
	"strings"
	"unicode"
)

type ImageStickerOptions struct {
	Fit     string // crop (default), full, circle (also supports legacy contain/fill)
	BG      string // "" (none/transparent), or FFmpeg color string e.g. 0xFFFFFF
	NoBG    bool
	Flip    string // "", "h", "v"
	Rot     int    // 0, 90, 180, 270
	Quality int    // 1..100 (default 90)
	Pack    string
	Author  string
}

type VideoStickerOptions struct {
	Start    float64 // >= 0 seconds (default 0)
	Duration float64 // 1..15 seconds (default 5)
	FPS      int     // 5..24 (default 15)
	Fit      string  // crop (default), full
	Speed    float64 // 0.5..3.0 (default 1)
	Quality  int     // 1..100 (default 50)
	Pack     string
	Author   string
}

type SoundStickerOptions struct {
	Start       float64 // >= 0 seconds (default 0)
	Duration    float64 // >= 1 seconds (default 5)
	Volume      float64 // 0.5..5.0 (default 1)
	BitrateKbps int     // 8..64 kbps (default 24)
	Speed       float64 // 0.5..2.0 (default 1)
	FX          string  // "", "bass", "echo", "chipmunk", "robot"
	Pack        string
	Author      string
}

type ImageParseResult struct {
	Valid   bool
	Options ImageStickerOptions
	Error   string
}

type VideoParseResult struct {
	Valid    bool
	Options  VideoStickerOptions
	Duration float64 // mirror of Options.Duration for convenience
	Warning  string
	Error    string
}

type SoundParseResult struct {
	Valid    bool
	Options  SoundStickerOptions
	Duration float64 // mirror of Options.Duration for convenience
	Warning  string
	Error    string
	Explicit map[string]bool
}

func DefaultImageStickerOptions() ImageStickerOptions {
	return ImageStickerOptions{
		Fit:     "crop",
		BG:      "",
		NoBG:    false,
		Flip:    "",
		Rot:     0,
		Quality: 90,
	}
}

func DefaultVideoStickerOptions() VideoStickerOptions {
	return VideoStickerOptions{
		Start:    0,
		Duration: 5,
		FPS:      15,
		Fit:      "crop",
		Speed:    1,
		Quality:  50,
	}
}

func DefaultSoundStickerOptions() SoundStickerOptions {
	return SoundStickerOptions{
		Start:       0,
		Duration:    5,
		Volume:      1,
		BitrateKbps: 24,
		Speed:       1,
		FX:          "",
	}
}

func MergeSoundStickerOptions(base, override SoundStickerOptions, explicit map[string]bool) SoundStickerOptions {
	out := base
	if len(explicit) == 0 {
		return out
	}
	if explicit["start"] {
		out.Start = override.Start
	}
	if explicit["dur"] {
		out.Duration = override.Duration
	}
	if explicit["vol"] {
		out.Volume = override.Volume
	}
	if explicit["kb"] {
		out.BitrateKbps = override.BitrateKbps
	}
	if explicit["speed"] {
		out.Speed = override.Speed
	}
	if explicit["fx"] {
		out.FX = override.FX
	}
	if explicit["pack"] {
		out.Pack = override.Pack
	}
	if explicit["author"] {
		out.Author = override.Author
	}
	return out
}

func ParseImageStickerCommand(body string) ImageParseResult {
	const formatErr = "Format salah. Gunakan: .s atau .s [argumen] (contoh: .s fit=full bg=white q=90)"
	tokens, err := tokenizeCommandArgs(body)
	if err != nil {
		return ImageParseResult{Valid: false, Error: err.Error()}
	}
	if len(tokens) == 0 || strings.ToLower(tokens[0]) != ".s" {
		return ImageParseResult{Valid: false, Error: formatErr}
	}

	opts := DefaultImageStickerOptions()
	for _, tok := range tokens[1:] {
		key, val, ok := splitKeyVal(tok)
		if !ok {
			return ImageParseResult{Valid: false, Error: fmt.Sprintf("Argumen tidak valid untuk .s: %s. Gunakan format key=value (contoh: fit=full).", tok)}
		}
		switch key {
		case "fit":
			v := strings.ToLower(val)
			switch v {
			case "crop", "full", "circle":
				opts.Fit = v
			case "contain":
				opts.Fit = "full"
			default:
				return ImageParseResult{Valid: false, Error: "Nilai fit tidak valid. Gunakan: fit=crop, fit=full, atau fit=circle."}
			}
		case "bg":
			c, bgErr := parseBGColor(val)
			if bgErr != nil {
				return ImageParseResult{Valid: false, Error: bgErr.Error()}
			}
			opts.BG = c
		case "nobg":
			b, bErr := parseBoolArg(val)
			if bErr != nil {
				return ImageParseResult{Valid: false, Error: "Nilai nobg tidak valid. Gunakan: nobg=1, nobg=true, nobg=on, atau nobg=0."}
			}
			opts.NoBG = b
		case "flip":
			v := strings.ToLower(val)
			switch v {
			case "h", "v":
				opts.Flip = v
			case "none", "":
				opts.Flip = ""
			default:
				return ImageParseResult{Valid: false, Error: "Nilai flip tidak valid. Gunakan: flip=h atau flip=v."}
			}
		case "rot":
			deg, nErr := strconv.Atoi(val)
			if nErr != nil || (deg != 0 && deg != 90 && deg != 180 && deg != 270) {
				return ImageParseResult{Valid: false, Error: "Nilai rot tidak valid. Gunakan: rot=90, rot=180, atau rot=270."}
			}
			opts.Rot = deg
		case "q":
			q, nErr := strconv.Atoi(val)
			if nErr != nil || q < 1 || q > 100 {
				return ImageParseResult{Valid: false, Error: "Nilai q tidak valid. Gunakan angka 1-100 (contoh: q=80)."}
			}
			opts.Quality = q
		case "pack":
			opts.Pack = clampMetaField(val)
		case "author":
			opts.Author = clampMetaField(val)
		default:
			return ImageParseResult{Valid: false, Error: fmt.Sprintf("Argumen tidak dikenal untuk .s: %s. Gunakan /help untuk melihat daftar argumen.", key)}
		}
	}

	return ImageParseResult{Valid: true, Options: opts}
}

func ParseVStickerCommand(body string) VideoParseResult {
	const formatErr = "Format salah. Gunakan: .sv atau .sv [argumen] (contoh: .sv start=10 dur=7 fps=10)"
	tokens, err := tokenizeCommandArgs(body)
	if err != nil {
		return VideoParseResult{Valid: false, Error: err.Error()}
	}
	if len(tokens) == 0 || strings.ToLower(tokens[0]) != ".sv" {
		return VideoParseResult{Valid: false, Error: formatErr}
	}

	opts := DefaultVideoStickerOptions()
	var warning string
	positionalDurUsed := false

	for _, tok := range tokens[1:] {
		key, val, ok := splitKeyVal(tok)
		if !ok {
			if !positionalDurUsed {
				d, dErr := parsePositiveFloat(tok)
				if dErr == nil {
					positionalDurUsed = true
					if d < 1 {
						return VideoParseResult{Valid: false, Error: "Durasi minimal 1 detik."}
					}
					if d > 15 {
						opts.Duration = 15
						warning = "Durasi maksimal 15 detik. Menggunakan 15 detik pertama."
					} else {
						opts.Duration = d
					}
					continue
				}
			}
			return VideoParseResult{Valid: false, Error: formatErr}
		}

		switch key {
		case "start":
			sec, tErr := parseTimestampSeconds(val)
			if tErr != nil {
				return VideoParseResult{Valid: false, Error: "Nilai start tidak valid. Gunakan detik (15) atau mm:ss (01:15)."}
			}
			opts.Start = sec
		case "dur":
			d, dErr := parsePositiveFloat(val)
			if dErr != nil {
				return VideoParseResult{Valid: false, Error: "Nilai dur tidak valid. Gunakan angka detik 1-15 (contoh: dur=7)."}
			}
			if d < 1 {
				return VideoParseResult{Valid: false, Error: "Durasi minimal 1 detik."}
			}
			if d > 15 {
				opts.Duration = 15
				warning = "Durasi maksimal 15 detik. Menggunakan 15 detik pertama."
			} else {
				opts.Duration = d
			}
		case "fps":
			fps, nErr := strconv.Atoi(val)
			if nErr != nil || fps < 5 || fps > 24 {
				return VideoParseResult{Valid: false, Error: "Nilai fps tidak valid. Gunakan angka 5-24 (contoh: fps=10)."}
			}
			opts.FPS = fps
		case "fit":
			v := strings.ToLower(val)
			switch v {
			case "crop", "full":
				opts.Fit = v
			case "contain":
				opts.Fit = "full"
			default:
				return VideoParseResult{Valid: false, Error: "Nilai fit tidak valid. Gunakan: fit=crop atau fit=full."}
			}
		case "speed":
			sp, fErr := parsePositiveFloat(val)
			if fErr != nil || sp < 0.5 || sp > 3.0 {
				return VideoParseResult{Valid: false, Error: "Nilai speed tidak valid. Gunakan angka 0.5-3 (contoh: speed=1.5)."}
			}
			opts.Speed = sp
		case "q":
			q, nErr := strconv.Atoi(val)
			if nErr != nil || q < 1 || q > 100 {
				return VideoParseResult{Valid: false, Error: "Nilai q tidak valid. Gunakan angka 1-100 (contoh: q=35)."}
			}
			opts.Quality = q
		case "pack":
			opts.Pack = clampMetaField(val)
		case "author":
			opts.Author = clampMetaField(val)
		default:
			return VideoParseResult{Valid: false, Error: fmt.Sprintf("Argumen tidak dikenal untuk .sv: %s. Gunakan /help untuk melihat daftar argumen.", key)}
		}
	}

	return VideoParseResult{
		Valid:    true,
		Options:  opts,
		Duration: opts.Duration,
		Warning:  warning,
	}
}

func ParseSoundStickerCommand(body string) SoundParseResult {
	const formatErr = "Format salah. Gunakan: .sa atau .sa [argumen] (contoh: .sa start=00:45 dur=15 vol=2 fx=bass)"
	tokens, err := tokenizeCommandArgs(body)
	if err != nil {
		return SoundParseResult{Valid: false, Error: err.Error()}
	}
	if len(tokens) == 0 || strings.ToLower(tokens[0]) != ".sa" {
		return SoundParseResult{Valid: false, Error: formatErr}
	}

	opts := DefaultSoundStickerOptions()
	explicit := make(map[string]bool)
	positionalDurUsed := false

	for _, tok := range tokens[1:] {
		key, val, ok := splitKeyVal(tok)
		if !ok {
			if !positionalDurUsed {
				d, dErr := parsePositiveFloat(tok)
				if dErr == nil {
					positionalDurUsed = true
					if d < 1 {
						return SoundParseResult{Valid: false, Error: "Durasi minimal 1 detik."}
					}
					opts.Duration = d
					explicit["dur"] = true
					continue
				}
			}
			return SoundParseResult{Valid: false, Error: formatErr}
		}

		switch key {
		case "start":
			sec, tErr := parseTimestampSeconds(val)
			if tErr != nil {
				return SoundParseResult{Valid: false, Error: "Nilai start tidak valid. Gunakan detik (10) atau mm:ss (01:20)."}
			}
			opts.Start = sec
			explicit["start"] = true
		case "dur":
			d, dErr := parsePositiveFloat(val)
			if dErr != nil {
				return SoundParseResult{Valid: false, Error: "Nilai dur tidak valid. Gunakan angka detik >= 1 (contoh: dur=15)."}
			}
			if d < 1 {
				return SoundParseResult{Valid: false, Error: "Durasi minimal 1 detik."}
			}
			opts.Duration = d
			explicit["dur"] = true
		case "vol":
			v, fErr := parsePositiveFloat(val)
			if fErr != nil || v < 0.5 || v > 5.0 {
				return SoundParseResult{Valid: false, Error: "Nilai vol tidak valid. Gunakan angka 0.5-5 (contoh: vol=2)."}
			}
			opts.Volume = v
			explicit["vol"] = true
		case "kb":
			kb, nErr := strconv.Atoi(val)
			if nErr != nil || kb < 8 || kb > 64 {
				return SoundParseResult{Valid: false, Error: "Nilai kb tidak valid. Gunakan angka 8-64 (contoh: kb=16)."}
			}
			opts.BitrateKbps = kb
			explicit["kb"] = true
		case "speed":
			sp, fErr := parsePositiveFloat(val)
			if fErr != nil || sp < 0.5 || sp > 2.0 {
				return SoundParseResult{Valid: false, Error: "Nilai speed tidak valid. Gunakan angka 0.5-2 (contoh: speed=1.25)."}
			}
			opts.Speed = sp
			explicit["speed"] = true
		case "fx":
			v := strings.ToLower(val)
			switch v {
			case "none", "":
				opts.FX = ""
			case "bass", "echo", "chipmunk", "robot":
				opts.FX = v
			default:
				return SoundParseResult{Valid: false, Error: "Nilai fx tidak valid. Gunakan: fx=bass, fx=echo, fx=chipmunk, fx=robot, atau fx=none."}
			}
			explicit["fx"] = true
		case "pack":
			opts.Pack = clampMetaField(val)
			explicit["pack"] = true
		case "author":
			opts.Author = clampMetaField(val)
			explicit["author"] = true
		default:
			return SoundParseResult{Valid: false, Error: fmt.Sprintf("Argumen tidak dikenal untuk .sa: %s. Gunakan /help untuk melihat daftar argumen.", key)}
		}
	}

	return SoundParseResult{
		Valid:    true,
		Options:  opts,
		Duration: opts.Duration,
		Explicit: explicit,
	}
}

// tokenizeCommandArgs splits a command string on whitespace while preserving quoted substrings
// (supporting ASCII ", ' and mobile smart quotes “ ”, ‘ ’).
func tokenizeCommandArgs(raw string) ([]string, error) {
	var tokens []string
	var cur strings.Builder
	inToken := false
	var closeQuote rune

	runes := []rune(strings.TrimSpace(raw))
	for i := 0; i < len(runes); i++ {
		r := runes[i]
		if closeQuote != 0 {
			if r == '\\' && i+1 < len(runes) && (runes[i+1] == closeQuote || runes[i+1] == '\\') {
				i++
				cur.WriteRune(runes[i])
				continue
			}
			if r == closeQuote {
				closeQuote = 0
				continue
			}
			cur.WriteRune(r)
			continue
		}

		if unicode.IsSpace(r) {
			if inToken {
				tokens = append(tokens, cur.String())
				cur.Reset()
				inToken = false
			}
			continue
		}

		if cq := matchingCloseQuote(r); cq != 0 {
			closeQuote = cq
			inToken = true
			continue
		}

		cur.WriteRune(r)
		inToken = true
	}

	if closeQuote != 0 {
		return nil, errors.New("Format argumen salah: tanda kutip tidak ditutup.")
	}
	if inToken {
		tokens = append(tokens, cur.String())
	}
	return tokens, nil
}

func matchingCloseQuote(r rune) rune {
	switch r {
	case '"':
		return '"'
	case '\'':
		return '\''
	case '\u201c': // “
		return '\u201d' // ”
	case '\u2018': // ‘
		return '\u2019' // ’
	default:
		return 0
	}
}

func splitKeyVal(tok string) (key, val string, ok bool) {
	eq := strings.IndexByte(tok, '=')
	if eq <= 0 {
		return "", "", false
	}
	return strings.ToLower(strings.TrimSpace(tok[:eq])), strings.TrimSpace(tok[eq+1:]), true
}

func parsePositiveFloat(raw string) (float64, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" || strings.HasPrefix(raw, "-") || strings.HasPrefix(raw, "+") {
		return 0, errors.New("invalid number")
	}
	v, err := strconv.ParseFloat(raw, 64)
	if err != nil || math.IsNaN(v) || math.IsInf(v, 0) || v < 0 {
		return 0, errors.New("invalid number")
	}
	return v, nil
}

func parseTimestampSeconds(raw string) (float64, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return 0, errors.New("empty timestamp")
	}
	if !strings.Contains(raw, ":") {
		return parsePositiveFloat(raw)
	}
	parts := strings.Split(raw, ":")
	if len(parts) < 2 || len(parts) > 3 {
		return 0, errors.New("invalid timestamp format")
	}

	var hours, mins int
	var secs float64
	var err error
	if len(parts) == 2 {
		mins, err = strconv.Atoi(parts[0])
		if err != nil || mins < 0 {
			return 0, errors.New("invalid minutes")
		}
		secs, err = parsePositiveFloat(parts[1])
		if err != nil || secs >= 60 {
			return 0, errors.New("invalid seconds")
		}
	} else {
		hours, err = strconv.Atoi(parts[0])
		if err != nil || hours < 0 {
			return 0, errors.New("invalid hours")
		}
		mins, err = strconv.Atoi(parts[1])
		if err != nil || mins < 0 || mins >= 60 {
			return 0, errors.New("invalid minutes")
		}
		secs, err = parsePositiveFloat(parts[2])
		if err != nil || secs >= 60 {
			return 0, errors.New("invalid seconds")
		}
	}
	return float64(hours*3600+mins*60) + secs, nil
}

func parseBoolArg(raw string) (bool, error) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "1", "true", "on", "yes":
		return true, nil
	case "0", "false", "off", "no":
		return false, nil
	default:
		return false, errors.New("invalid bool")
	}
}

func parseBGColor(raw string) (string, error) {
	v := strings.ToLower(strings.TrimSpace(raw))
	switch v {
	case "", "none", "transparent":
		return "", nil
	case "white":
		return "0xFFFFFF", nil
	case "black":
		return "0x000000", nil
	}
	if strings.HasPrefix(v, "#") {
		hexPart := v[1:]
		if !isHexString(hexPart) {
			return "", errors.New("Nilai bg tidak valid. Gunakan: none, white, black, atau #hex (contoh: bg=#ff0000).")
		}
		switch len(hexPart) {
		case 3:
			expanded := []byte{
				hexPart[0], hexPart[0],
				hexPart[1], hexPart[1],
				hexPart[2], hexPart[2],
			}
			return "0x" + strings.ToUpper(string(expanded)), nil
		case 6, 8:
			return "0x" + strings.ToUpper(hexPart), nil
		}
	}
	return "", errors.New("Nilai bg tidak valid. Gunakan: none, white, black, atau #hex (contoh: bg=#ff0000).")
}

func isHexString(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f') || (c >= 'A' && c <= 'F')) {
			return false
		}
	}
	return true
}

func clampMetaField(v string) string {
	v = strings.TrimSpace(v)
	if len(v) > 128 {
		return v[:128]
	}
	return v
}
