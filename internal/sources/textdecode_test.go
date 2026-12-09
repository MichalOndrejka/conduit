package sources

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/text/encoding"
	"golang.org/x/text/encoding/charmap"
	"golang.org/x/text/encoding/htmlindex"
	"golang.org/x/text/encoding/japanese"
	"golang.org/x/text/encoding/korean"
	"golang.org/x/text/encoding/simplifiedchinese"
	"golang.org/x/text/encoding/unicode"
	"golang.org/x/text/encoding/unicode/utf32"
)

// csharp is a C# file body: comments in a language, code in ASCII.
func csharp(comment string) string {
	return "// " + comment + "\nnamespace Billing;\n\n" +
		strings.Repeat("public sealed class Invoice\n{\n    public int Count { get; set; }\n}\n", 10)
}

func encode(t *testing.T, enc encoding.Encoding, text string) []byte {
	t.Helper()
	b, err := enc.NewEncoder().Bytes([]byte(text))
	if err != nil {
		t.Fatalf("encoding %q: %v", text[:20], err)
	}
	return b
}

// Each file is detected on its own, from its own bytes, and comes out
// exactly as written.
func TestDecodeTextDetectsEachFilesEncoding(t *testing.T) {
	cases := []struct {
		name string
		enc  encoding.Encoding
		text string
	}{
		{"UTF-8", encoding.Nop, csharp("Výpočet počtu položiek – ľavá strana")},
		{"UTF-8 with BOM", unicode.UTF8BOM, csharp("Výpočet počtu položiek")},
		{"UTF-16 LE with BOM", unicode.UTF16(unicode.LittleEndian, unicode.UseBOM), csharp("Výpočet počtu položiek")},
		{"UTF-16 BE with BOM", unicode.UTF16(unicode.BigEndian, unicode.UseBOM), csharp("Výpočet počtu položiek")},
		{"UTF-16 LE without BOM", unicode.UTF16(unicode.LittleEndian, unicode.IgnoreBOM), csharp("Výpočet počtu položiek")},
		{"UTF-16 BE without BOM", unicode.UTF16(unicode.BigEndian, unicode.IgnoreBOM), csharp("Výpočet počtu položiek")},
		{"UTF-32 LE with BOM", utf32.UTF32(utf32.LittleEndian, utf32.UseBOM), csharp("Výpočet")},
		{"UTF-32 BE with BOM", utf32.UTF32(utf32.BigEndian, utf32.UseBOM), csharp("Výpočet")},
		{"UTF-32 LE without BOM", utf32.UTF32(utf32.LittleEndian, utf32.IgnoreBOM), csharp("Výpočet")},
		{"UTF-32 BE without BOM", utf32.UTF32(utf32.BigEndian, utf32.IgnoreBOM), csharp("Výpočet")},
		{"Slovak 1250", charmap.Windows1250, csharp("Výpočet počtu položiek pre účtovný doklad, ktorý ešte nebol schválený")},
		{"Slovak 1250, a name", charmap.Windows1250, csharp("Autor: Ondrejka – výpočet")},
		{"Slovak 1250, ľ", charmap.Windows1250, csharp("ľavá strana")},
		{"Czech 1250", charmap.Windows1250, csharp("Přepočet částky – řádek, žluťoučký kůň úpěl ďábelské ódy")},
		{"Polish 1250", charmap.Windows1250, csharp("Zażółć gęślą jaźń – sprawdź łączną kwotę")},
		{"Hungarian 1250", charmap.Windows1250, csharp("Árvíztűrő tükörfúrógép, ellenőrzés előtt")},
		{"German 1252", charmap.Windows1252, csharp("Größe für Übergabe prüfen – Grüße, Ärger, Straße")},
		{"French 1252", charmap.Windows1252, csharp("Vérifier la quantité reçue avant l'élément précédent")},
		{"French 1252, è", charmap.Windows1252, csharp("très")},
		{"Spanish 1252", charmap.Windows1252, csharp("Año de creación: configuración del niño")},
		{"copyright 1252", charmap.Windows1252, csharp("© 2024 Contoso – all rights reserved")},
		{"Russian 1251", charmap.Windows1251, csharp("Проверка количества элементов перед сохранением в базу данных")},
		{"Russian 1251, one word", charmap.Windows1251, csharp("Счётчик")},
		{"Russian 1251, first byte", charmap.Windows1251, "Счётчик\n" + csharp("x")},
		{"Russian KOI8-R", charmap.KOI8R, csharp("Проверка количества элементов перед сохранением в базу данных")},
		{"Greek 1253", charmap.Windows1253, csharp("Έλεγχος ποσότητας πριν την αποθήκευση")},
		{"Hebrew 1255", charmap.Windows1255, csharp("בדיקת כמות לפני השמירה במסד הנתונים")},
		{"Arabic 1256", charmap.Windows1256, csharp("التحقق من الكمية قبل الحفظ في قاعدة البيانات")},
		{"Turkish 1254", charmap.Windows1254, csharp("Kullanıcı girişi doğrulaması için şifre kontrolü")},
		{"Lithuanian 1257", charmap.Windows1257, csharp("Patikrinkite kiekį prieš išsaugant duomenų bazėje")},
		{"Japanese Shift_JIS", japanese.ShiftJIS, csharp("データベースに保存する前に数量を確認します")},
		{"Chinese GBK", simplifiedchinese.GBK, csharp("在保存到数据库之前检查数量")},
		{"Korean EUC-KR", korean.EUCKR, csharp("데이터베이스에 저장하기 전에 수량을 확인합니다")},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got, ok := decodeText(encode(t, c.enc, c.text))
			if !ok {
				t.Fatal("read as binary")
			}
			if got != c.text {
				t.Errorf("first line = %q, want %q", firstLine(got), firstLine(c.text))
			}
		})
	}
}

func firstLine(s string) string { return strings.SplitN(s, "\n", 2)[0] }

// A lone letter that two code pages both have as a common letter is a true
// tie: the file is still read, Windows-1252 settles it.
func TestDecodeTextReadsAnAmbiguousLetter(t *testing.T) {
	got, ok := decodeText(encode(t, charmap.Windows1250, csharp("počet")))
	if !ok || !strings.Contains(got, "public sealed class Invoice") || !strings.HasPrefix(got, "// po") {
		t.Errorf("decodeText = %q, %v; want the file read", firstLine(got), ok)
	}
}

func TestDecodeTextRejectsBinary(t *testing.T) {
	png := append([]byte("\x89PNG\r\n\x1a\n\x00\x00\x00\rIHDR\x00\x00\x01\x00\x00\x00\x01\x00\x08\x06"), make([]byte, 64)...)
	controls := []byte(strings.Repeat("\x01\x02\x03\x80\x81\x05abc", 30))
	for name, data := range map[string][]byte{
		"PNG header":         png,
		"tiny with zero":     []byte("\x89PN\x00"),
		"control characters": controls,
		"zeros":              make([]byte, 100),
		"UTF-16 BOM, binary": append([]byte{0xFF, 0xFE}, png...),
	} {
		if text, ok := decodeText(data); ok {
			t.Errorf("%s: read as text %q", name, text)
		}
	}
}

func TestDecodeTextKeepsUTF8AsIs(t *testing.T) {
	for _, text := range []string{"", "plain ASCII", "\x1b[31mred\x1b[0m log line\n", "emoji 🙂 and ľ"} {
		if got, ok := decodeText([]byte(text)); !ok || got != text {
			t.Errorf("decodeText(%q) = %q, %v", text, got, ok)
		}
	}
}

func TestDecodeTextDropsAPartialLastUnit(t *testing.T) {
	data := append(encode(t, unicode.UTF16(unicode.LittleEndian, unicode.UseBOM), "class A {}"), 'x')
	if got, ok := decodeText(data); !ok || got != "class A {}" {
		t.Errorf("decodeText = %q, %v", got, ok)
	}
}

// textOf gives text for text and keeps binary content as it was, which
// isBinary still recognizes, so diffs show it as a binary file.
func TestTextOf(t *testing.T) {
	if got := textOf(encode(t, charmap.Windows1250, csharp("ľavá strana"))); isBinary(got) || !strings.Contains(got, "ľavá") {
		t.Errorf("textOf of a 1250 file = %q", firstLine(got))
	}
	binary := []byte("\x00\x01\x02binary\x00")
	if got := textOf(binary); got != string(binary) || !isBinary(got) {
		t.Errorf("textOf of binary content = %q", got)
	}
}

// A repository's files in other encodings are read and indexed, not
// skipped as binary.
func TestReadRepoZipDecodesEachFile(t *testing.T) {
	utf16 := csharp("Výpočet – UTF-16")
	cp1250 := csharp("Výpočet počtu položiek – ľavá strana")
	zipBody := repoZip(t, map[string]string{
		"AppA/source/Utf16.cs":  string(encode(t, unicode.UTF16(unicode.LittleEndian, unicode.UseBOM), utf16)),
		"AppB/source/Cp1250.cs": string(encode(t, charmap.Windows1250, cp1250)),
		"AppB/source/Logo.png":  "\x89PNG\r\n\x1a\n\x00\x00\x00\rIHDR",
	})
	name := filepath.Join(t.TempDir(), "repo.zip")
	if err := os.WriteFile(name, zipBody, 0o600); err != nil {
		t.Fatal(err)
	}
	files, err := readRepoZip(name, parsePathFilter("**/source/**/*"), nil)
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]archiveFile{}
	for _, f := range files {
		got[f.path] = f
	}
	if f := got["/AppA/source/Utf16.cs"]; f.skipped || f.text != utf16 {
		t.Errorf("UTF-16 file: skipped %v, %q", f.skipped, firstLine(f.text))
	}
	if f := got["/AppB/source/Cp1250.cs"]; f.skipped || f.text != cp1250 {
		t.Errorf("Windows-1250 file: skipped %v, %q", f.skipped, firstLine(f.text))
	}
	if f := got["/AppB/source/Logo.png"]; !f.skipped {
		t.Error("a PNG must still be skipped")
	}
}

// Every code page taken from the detector has a real decoder: none is the
// WHATWG replacement encoding, which reads a whole file as one U+FFFD.
func TestDetectedCharsetsHaveDecoders(t *testing.T) {
	for _, names := range []map[string]string{multiByteCharsets, scriptCharsets} {
		for detected, name := range names {
			enc, err := htmlindex.Get(name)
			if err != nil || enc == encoding.Replacement {
				t.Errorf("%s → %s: no decoder (%v)", detected, name, err)
			}
		}
	}
}
