package sources

import (
	"bytes"
	"math"
	"slices"
	"strings"
	gounicode "unicode"
	"unicode/utf8"

	"github.com/saintfish/chardet"
	"golang.org/x/text/encoding"
	"golang.org/x/text/encoding/charmap"
	"golang.org/x/text/encoding/htmlindex"
	"golang.org/x/text/encoding/ianaindex"
	"golang.org/x/text/encoding/unicode"
	"golang.org/x/text/encoding/unicode/utf32"
)

// decodeText returns a file's content as UTF-8 text, whatever encoding it
// was saved in, detected per file: UTF-8 (a BOM dropped), UTF-16 and
// UTF-32 (with or without a BOM), or a legacy code page such as
// Windows-1250 or Windows-1252, recognized from its byte statistics. ok is
// false only for binary content: zero bytes that don't follow a UTF-16 or
// UTF-32 pattern, or many control characters.
//
// A code page is a guess from the file's own bytes (see decodeLegacy); code
// is right whichever it picks, as every candidate shares ASCII, and only
// accented letters can come out as a neighbouring code page's letters.
func decodeText(data []byte) (text string, ok bool) {
	switch {
	case bytes.HasPrefix(data, bomUTF8):
		data = data[len(bomUTF8):]
	case bytes.HasPrefix(data, bomUTF32LE):
		return decodeUnicode(data[len(bomUTF32LE):], utf32.UTF32(utf32.LittleEndian, utf32.IgnoreBOM), 4)
	case bytes.HasPrefix(data, bomUTF32BE):
		return decodeUnicode(data[len(bomUTF32BE):], utf32.UTF32(utf32.BigEndian, utf32.IgnoreBOM), 4)
	case bytes.HasPrefix(data, bomUTF16LE):
		return decodeUnicode(data[len(bomUTF16LE):], unicode.UTF16(unicode.LittleEndian, unicode.IgnoreBOM), 2)
	case bytes.HasPrefix(data, bomUTF16BE):
		return decodeUnicode(data[len(bomUTF16BE):], unicode.UTF16(unicode.BigEndian, unicode.IgnoreBOM), 2)
	}

	if bytes.IndexByte(data, 0) >= 0 {
		// Zero bytes: UTF-16 or UTF-32 without a BOM, else binary.
		if enc, width := wideEncoding(data); enc != nil {
			if text, ok := decodeUnicode(data, enc, width); ok && mostlyPrintable(text) {
				return text, true
			}
		}
		return "", false
	}
	if utf8.Valid(data) {
		return string(data), true
	}
	if controlHeavy(string(data)) {
		return "", false
	}
	return decodeLegacy(data), true
}

// textOf is decodeText for content shown as text when it is text: binary
// content comes back as it was, which isBinary still recognizes.
func textOf(data []byte) string {
	if text, ok := decodeText(data); ok {
		return text
	}
	return string(data)
}

var (
	bomUTF8    = []byte{0xEF, 0xBB, 0xBF}
	bomUTF16LE = []byte{0xFF, 0xFE}
	bomUTF16BE = []byte{0xFE, 0xFF}
	bomUTF32LE = []byte{0xFF, 0xFE, 0x00, 0x00}
	bomUTF32BE = []byte{0x00, 0x00, 0xFE, 0xFF}
)

// decodeUnicode decodes UTF-16 or UTF-32 (width bytes per unit), dropping a
// trailing partial unit. Content that decodes to control characters wasn't
// text after all.
func decodeUnicode(data []byte, enc encoding.Encoding, width int) (string, bool) {
	data = data[:len(data)-len(data)%width]
	out, err := enc.NewDecoder().Bytes(data)
	if err != nil {
		return "", false
	}
	text := strings.TrimPrefix(string(out), string(rune(0xFEFF)))
	if strings.IndexByte(text, 0) >= 0 || controlHeavy(text) {
		return "", false
	}
	return text, true
}

// wideEncoding recognizes UTF-32 or UTF-16 without a BOM from where its zero
// bytes fall: text that is mostly ASCII has a zero in every unit's high
// byte (or bytes), and almost never in its low byte.
func wideEncoding(data []byte) (encoding.Encoding, int) {
	n := min(len(data), 8192)
	if n < minWideBytes {
		return nil, 0 // too few bytes to tell a pattern from chance
	}
	if n4 := n &^ 3; n4 >= 8 {
		var zero [4]int
		for i := range n4 {
			if data[i] == 0 {
				zero[i%4]++
			}
		}
		units := n4 / 4
		mostly := func(c int) bool { return c*100 >= units*95 }
		rarely := func(c int) bool { return c*100 <= units*5 }
		switch {
		case mostly(zero[2]) && mostly(zero[3]) && rarely(zero[0]):
			return utf32.UTF32(utf32.LittleEndian, utf32.IgnoreBOM), 4
		case mostly(zero[0]) && mostly(zero[1]) && rarely(zero[3]):
			return utf32.UTF32(utf32.BigEndian, utf32.IgnoreBOM), 4
		}
	}
	if n2 := n &^ 1; n2 >= 4 {
		var even, odd int
		for i := 0; i < n2; i += 2 {
			if data[i] == 0 {
				even++
			}
			if data[i+1] == 0 {
				odd++
			}
		}
		units := n2 / 2
		switch {
		case odd*10 >= units*3 && even*20 <= units:
			return unicode.UTF16(unicode.LittleEndian, unicode.IgnoreBOM), 2
		case even*10 >= units*3 && odd*20 <= units:
			return unicode.UTF16(unicode.BigEndian, unicode.IgnoreBOM), 2
		}
	}
	return nil, 0
}

// minWideBytes is the least a file without a BOM must hold to be read as
// UTF-16 or UTF-32: eight UTF-16 units.
const minWideBytes = 16

// mostlyPrintable reports whether at least 95% of text is letters, marks,
// digits, punctuation, symbols or white space, as decoded text is and
// binary content read as UTF-16 rarely is.
func mostlyPrintable(text string) bool {
	printable, total := 0, 0
	for _, r := range text {
		total++
		if r != utf8.RuneError && (gounicode.IsPrint(r) || gounicode.IsSpace(r)) {
			printable++
		}
	}
	return printable*100 >= total*95
}

// controlHeavy reports whether more than 1% of s is control characters a
// text file doesn't hold (all but tab, line feed, vertical tab, form feed
// and carriage return), as binary content does.
func controlHeavy(s string) bool {
	controls := 0
	for i := 0; i < len(s); i++ {
		if c := s[i]; c < 0x20 && (c < '\t' || c > '\r') {
			controls++
		}
	}
	return controls*100 > len(s)
}

// decodeLegacy decodes text in a legacy code page, picked per file: an East
// Asian multi-byte code page when the detector is confident of one, else
// the single-byte code page that reads the file's non-ASCII bytes most
// plausibly (see singleByteScore). When that is a non-Latin script, the
// detector names the code page when it can tell: the score tells Latin
// from non-Latin text, but not one non-Latin script from another (Greek
// read as Windows-1251 is Cyrillic letters too), nor KOI8-R from
// Windows-1251.
func decodeLegacy(data []byte) string {
	sample := nonASCIILines(data)
	if enc := detectCharset(sample, multiByteCharsets, minMultiByteConfidence); enc != nil {
		if out, err := enc.NewDecoder().Bytes(data); err == nil && utf8.Valid(out) {
			return string(out)
		}
	}
	best, bestScore := singleByteCodePages[0], math.MinInt
	for _, cp := range singleByteCodePages {
		if score := singleByteScore(data, cp); score > bestScore {
			best, bestScore = cp, score
		}
	}
	if best.script != nil {
		if enc := detectCharset(sample, scriptCharsets, minScriptConfidence); enc != nil {
			if out, err := enc.NewDecoder().Bytes(data); err == nil && utf8.Valid(out) {
				return string(out)
			}
		}
	}
	return decodeSingleByte(data, best.charmap)
}

// The detector confidence (0–100) a code page it names needs. An East
// Asian multi-byte one needs more: a few accented bytes between ASCII
// letters can each happen to form a valid two-byte character.
const (
	minMultiByteConfidence = 50
	minScriptConfidence    = 20
)

// multiByteCharsets are the East Asian code pages taken from the detector,
// by the names it gives them.
var multiByteCharsets = map[string]string{
	"shift_jis": "shift_jis", "euc-jp": "euc-jp", "iso-2022-jp": "iso-2022-jp",
	"euc-kr": "euc-kr", "iso-2022-kr": "iso-2022-kr",
	"big5": "big5", "gb-18030": "gb18030", "iso-2022-cn": "iso-2022-cn",
}

// scriptCharsets are the detector's names for the code pages of non-Latin
// scripts, mapped to the code page to decode with. An ISO code page is read
// as its Windows counterpart where that differs in a letter or two at most,
// as browsers do.
var scriptCharsets = map[string]string{
	"windows-1251": "windows-1251", "koi8-r": "koi8-r", "iso-8859-5": "iso-8859-5", // Cyrillic
	"windows-1253": "windows-1253", "iso-8859-7": "windows-1253", // Greek
	"windows-1255": "windows-1255", "iso-8859-8": "windows-1255", "iso-8859-8-i": "windows-1255", // Hebrew
	"windows-1256": "windows-1256", "iso-8859-6": "windows-1256", // Arabic
}

// nonASCIILines is the lines of data that hold a non-ASCII byte, so that
// the surrounding code doesn't drown them out for the detector.
func nonASCIILines(data []byte) []byte {
	var sample []byte
	for line := range bytes.Lines(data) {
		if slices.ContainsFunc(line, func(b byte) bool { return b >= 0x80 }) {
			sample = append(sample, line...)
		}
	}
	return sample
}

// detectCharset returns the decoder for the detector's best guess among
// allowed (its names, lowercase, mapped to the code page to decode with)
// when it is at least minConfidence sure of it.
func detectCharset(sample []byte, allowed map[string]string, minConfidence int) encoding.Encoding {
	r, err := chardet.NewTextDetector().DetectBest(sample)
	if err != nil || r.Confidence < minConfidence {
		return nil
	}
	name, ok := allowed[strings.ToLower(r.Charset)]
	if !ok {
		return nil
	}
	if enc, err := htmlindex.Get(name); err == nil {
		return enc
	}
	if enc, err := ianaindex.IANA.Encoding(name); err == nil {
		return enc
	}
	return nil
}

// codePage is a single-byte Windows code page: the accented letters of each
// language written in it, or, for a non-Latin one, its script.
type codePage struct {
	charmap   *charmap.Charmap
	languages []string
	script    *gounicode.RangeTable
}

// singleByteCodePages are the candidates, in the order a tie is settled.
var singleByteCodePages = []codePage{
	{charmap: charmap.Windows1252, languages: []string{ // Western European
		"àâæçéèêëîïôœùûüÿ", // French
		"äöüß",             // German
		"áéíñóúü",          // Spanish
		"áâãàçéêíóôõú",     // Portuguese
		"àèéìíîòóù",        // Italian
		"áéëíïóöúü",        // Dutch
		"åäöé",             // Swedish, Finnish
		"æøåé",             // Danish, Norwegian
		"àçèéíïòóúü",       // Catalan
	}},
	{charmap: charmap.Windows1250, languages: []string{ // Central European
		"áčďéěíňóřšťúůýž",   // Czech
		"áäčďéíĺľňóôŕšťúýž", // Slovak
		"ąćęłńóśźż",         // Polish
		"áéíóöőúüű",         // Hungarian
		"čšž",               // Slovenian
		"čćđšž",             // Croatian
		"ăâîşţ",             // Romanian
		"äöüß",              // German
	}},
	{charmap: charmap.Windows1251, script: gounicode.Cyrillic},
	{charmap: charmap.Windows1257, languages: []string{ // Baltic
		"ąčęėįšųūž",   // Lithuanian
		"āčēģīķļņšūž", // Latvian
		"äõöüšž",      // Estonian
	}},
	{charmap: charmap.Windows1254, languages: []string{"çğıöşüâî"}}, // Turkish
	{charmap: charmap.Windows1253, script: gounicode.Greek},
	{charmap: charmap.Windows1255, script: gounicode.Hebrew},
	{charmap: charmap.Windows1256, script: gounicode.Arabic},
}

func decodeSingleByte(data []byte, cm *charmap.Charmap) string {
	var b strings.Builder
	b.Grow(len(data) + len(data)/8)
	for _, c := range data {
		if c < 0x80 {
			b.WriteByte(c)
		} else {
			b.WriteRune(cm.DecodeByte(c))
		}
	}
	return b.String()
}

// singleByteScore rates how plausibly cp reads data's non-ASCII bytes, each
// weighed in the word around it. Letters score up when they all belong to
// one language written in cp (the best-fitting one counts) or, for a
// non-Latin code page, to its script. A byte cp doesn't define, a symbol
// inside a word, a letter of another script inside an ASCII word, and a
// word made mostly of accented Latin letters (what Cyrillic or Greek read
// as a Latin code page looks like) score down.
func singleByteScore(data []byte, cp codePage) int {
	runes := []rune(decodeSingleByte(data, cp.charmap))
	if len(runes) != len(data) {
		return math.MinInt // every byte decodes to one rune
	}
	letter := func(i int) bool { return i >= 0 && i < len(runes) && gounicode.IsLetter(runes[i]) }
	score := 0
	var letters []rune // the non-ASCII Latin letters, lowercase
	for i, c := range data {
		if c < 0x80 {
			continue
		}
		r := runes[i]
		switch {
		case r == utf8.RuneError || (r >= 0x80 && r <= 0x9F):
			score -= 10
		case gounicode.IsLetter(r):
			if cp.script != nil {
				if gounicode.Is(cp.script, r) {
					score += 3
				}
				if asciiLetter(runes, i-1) || asciiLetter(runes, i+1) {
					score -= 6 // another script's letter inside a Latin word
				}
				continue
			}
			letters = append(letters, gounicode.ToLower(r))
			if accentHeavyWord(runes, i) {
				score -= 4
			}
		case letter(i-1) && letter(i+1):
			score -= 6 // a symbol inside a word
		}
	}
	if len(letters) > 0 {
		best := 0
		for _, lang := range cp.languages {
			fit := 0
			for _, r := range letters {
				if strings.ContainsRune(lang, r) {
					fit += 3
				}
			}
			best = max(best, fit)
		}
		score += best
	}
	return score
}

func asciiLetter(runes []rune, i int) bool {
	if i < 0 || i >= len(runes) {
		return false
	}
	r := runes[i]
	return r < 0x80 && gounicode.IsLetter(r)
}

// accentHeavyWord reports whether the word around runes[i] has at least
// four letters, most of them not ASCII: rare in a language written in the
// Latin script, where accented letters sit among plain ones.
func accentHeavyWord(runes []rune, i int) bool {
	start, end := i, i+1
	for start > 0 && gounicode.IsLetter(runes[start-1]) {
		start--
	}
	for end < len(runes) && gounicode.IsLetter(runes[end]) {
		end++
	}
	if end-start < 4 {
		return false
	}
	wide := 0
	for _, r := range runes[start:end] {
		if r >= 0x80 {
			wide++
		}
	}
	return wide*2 > end-start
}
