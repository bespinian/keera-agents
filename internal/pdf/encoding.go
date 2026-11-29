package pdf

import (
	"maps"
	"strconv"
	"strings"
)

// The encodings a simple font may name, from code to text, and the glyph
// names a font's Differences may use. They cover the Latin scripts; other
// scripts' fonts carry ToUnicode maps.

// latin1Names are the glyph names of U+00A0 to U+00FF.
var latin1Names = strings.Fields(`space exclamdown cent sterling currency yen brokenbar section
	dieresis copyright ordfeminine guillemotleft logicalnot hyphen registered macron
	degree plusminus twosuperior threesuperior acute mu paragraph periodcentered
	cedilla onesuperior ordmasculine guillemotright onequarter onehalf threequarters questiondown
	Agrave Aacute Acircumflex Atilde Adieresis Aring AE Ccedilla
	Egrave Eacute Ecircumflex Edieresis Igrave Iacute Icircumflex Idieresis
	Eth Ntilde Ograve Oacute Ocircumflex Otilde Odieresis multiply
	Oslash Ugrave Uacute Ucircumflex Udieresis Yacute Thorn germandbls
	agrave aacute acircumflex atilde adieresis aring ae ccedilla
	egrave eacute ecircumflex edieresis igrave iacute icircumflex idieresis
	eth ntilde ograve oacute ocircumflex otilde odieresis divide
	oslash ugrave uacute ucircumflex udieresis yacute thorn ydieresis`)

// asciiNames are the glyph names of U+0020 to U+007E.
var asciiNames = strings.Fields(`space exclam quotedbl numbersign dollar percent ampersand quotesingle
	parenleft parenright asterisk plus comma hyphen period slash
	zero one two three four five six seven eight nine colon semicolon less equal greater question
	at A B C D E F G H I J K L M N O P Q R S T U V W X Y Z
	bracketleft backslash bracketright asciicircum underscore grave
	a b c d e f g h i j k l m n o p q r s t u v w x y z braceleft bar braceright asciitilde`)

var glyphs = func() map[string]string {
	m := map[string]string{}
	for i, n := range asciiNames {
		m[n] = string(rune(0x20 + i))
	}
	for i, n := range latin1Names {
		if i > 0 {
			m[n] = string(rune(0xA0 + i))
		}
	}
	maps.Copy(m, map[string]string{
		"nbspace": " ", "sfthyphen": "-", "minus": "-", "Euro": "€", "quotesinglbase": "‚", "florin": "ƒ",
		"quotedblbase": "„", "ellipsis": "…", "dagger": "†", "daggerdbl": "‡", "circumflex": "ˆ",
		"perthousand": "‰", "Scaron": "Š", "guilsinglleft": "‹", "OE": "Œ", "Zcaron": "Ž",
		"quoteleft": "‘", "quoteright": "’", "quotedblleft": "“", "quotedblright": "”", "bullet": "•",
		"endash": "–", "emdash": "—", "tilde": "˜", "trademark": "™", "scaron": "š",
		"guilsinglright": "›", "oe": "œ", "zcaron": "ž", "Ydieresis": "Ÿ", "fi": "fi", "fl": "fl",
		"ff": "ff", "ffi": "ffi", "ffl": "ffl", "dotlessi": "ı", "Lslash": "Ł", "lslash": "ł",
		"fraction": "⁄", "breve": "˘", "dotaccent": "˙", "ring": "˚", "ogonek": "˛", "caron": "ˇ",
		"hungarumlaut": "˝", "notequal": "≠", "infinity": "∞", "lessequal": "≤", "greaterequal": "≥",
		"partialdiff": "∂", "summation": "∑", "product": "∏", "pi": "π", "integral": "∫",
		"Omega": "Ω", "radical": "√", "approxequal": "≈", "Delta": "∆", "lozenge": "◊",
		"apple": "", "Cacute": "Ć", "cacute": "ć", "Ccaron": "Č", "ccaron": "č", "Dcroat": "Đ",
		"dcroat": "đ", "Ecaron": "Ě", "ecaron": "ě", "Rcaron": "Ř", "rcaron": "ř", "Sacute": "Ś",
		"sacute": "ś", "Zacute": "Ź", "zacute": "ź", "Zdotaccent": "Ż", "zdotaccent": "ż",
		"Nacute": "Ń", "nacute": "ń", "Aogonek": "Ą", "aogonek": "ą", "Eogonek": "Ę", "eogonek": "ę",
		"Uring": "Ů", "uring": "ů", "Tcaron": "Ť", "tcaron": "ť", "Ncaron": "Ň", "ncaron": "ň",
		"Gbreve": "Ğ", "gbreve": "ğ", "Idotaccent": "İ", "Scedilla": "Ş", "scedilla": "ş",
		"checkmark": "✓", "arrowright": "→", "arrowleft": "←",
	})
	return m
}()

// glyphText is the text of a glyph name: a known name, uniXXXX, uXXXX, or
// a ligature such as f_f_i.
func glyphText(n string) string {
	if s, ok := glyphs[n]; ok {
		return s
	}
	if base, _, ok := strings.Cut(n, "."); ok && base != "" {
		return glyphText(base)
	}
	if strings.Contains(n, "_") {
		var b strings.Builder
		for part := range strings.SplitSeq(n, "_") {
			b.WriteString(glyphText(part))
		}
		return b.String()
	}
	if hex, ok := strings.CutPrefix(n, "uni"); ok && len(hex)%4 == 0 && hex != "" {
		var b strings.Builder
		for i := 0; i < len(hex); i += 4 {
			v, err := strconv.ParseUint(hex[i:i+4], 16, 16)
			if err != nil {
				return ""
			}
			b.WriteRune(rune(v))
		}
		return b.String()
	}
	if hex, ok := strings.CutPrefix(n, "u"); ok && len(hex) >= 4 && len(hex) <= 6 {
		if v, err := strconv.ParseUint(hex, 16, 32); err == nil {
			return string(rune(v))
		}
	}
	return ""
}

type encoding [256]string

// ascii has the printable ASCII characters at their codes, as every
// encoding here has.
func ascii() encoding {
	var e encoding
	for c := 0x20; c < 0x7F; c++ {
		e[c] = string(rune(c))
	}
	return e
}

// winAnsi has Latin-1 at its codes too.
var winAnsi = func() encoding {
	e := ascii()
	for c := 0xA0; c <= 0xFF; c++ {
		e[c] = string(rune(c))
	}
	for i, s := range []rune("€\x00‚ƒ„…†‡ˆ‰Š‹Œ\x00Ž\x00\x00‘’“”•–—˜™š›œ\x00žŸ") {
		if s != 0 {
			e[0x80+i] = string(s)
		}
	}
	e[0xA0] = " "
	e[0xAD] = "-"
	return e
}()

var macRoman = func() encoding {
	e := ascii()
	for i, s := range []rune("ÄÅÇÉÑÖÜáàâäãåçéèêëíìîïñóòôöõúùûü†°¢£§•¶ß®©™´¨≠ÆØ∞±≤≥¥µ∂∑∏π∫ªºΩæø" +
		"¿¡¬√ƒ≈∆«»… ÀÃÕŒœ–—“”‘’÷◊ÿŸ⁄¤‹›ﬁﬂ‡·‚„‰ÂÊÁËÈÍÎÏÌÓÔ\x00ÒÚÛÙıˆ˜¯˘˙˚¸˝˛ˇ") {
		if s != 0 {
			e[0x80+i] = string(s)
		}
	}
	return e
}()

var standard = func() encoding {
	e := ascii()
	e['\''] = "’"
	e['`'] = "‘"
	for code, n := range map[int]string{
		0o241: "exclamdown", 0o242: "cent", 0o243: "sterling", 0o244: "fraction", 0o245: "yen", 0o246: "florin",
		0o247: "section", 0o250: "currency", 0o251: "quotesingle", 0o252: "quotedblleft", 0o253: "guillemotleft",
		0o254: "guilsinglleft", 0o255: "guilsinglright", 0o256: "fi", 0o257: "fl", 0o261: "endash", 0o262: "dagger",
		0o263: "daggerdbl", 0o264: "periodcentered", 0o266: "paragraph", 0o267: "bullet", 0o270: "quotesinglbase",
		0o271: "quotedblbase", 0o272: "quotedblright", 0o273: "guillemotright", 0o274: "ellipsis",
		0o275: "perthousand", 0o277: "questiondown", 0o301: "grave", 0o302: "acute", 0o303: "circumflex",
		0o304: "tilde", 0o305: "macron", 0o306: "breve", 0o307: "dotaccent", 0o310: "dieresis", 0o312: "ring",
		0o313: "cedilla", 0o315: "hungarumlaut", 0o316: "ogonek", 0o317: "caron", 0o320: "emdash", 0o341: "AE",
		0o343: "ordfeminine", 0o350: "Lslash", 0o351: "Oslash", 0o352: "OE", 0o353: "ordmasculine", 0o361: "ae",
		0o365: "dotlessi", 0o370: "lslash", 0o371: "oslash", 0o372: "oe", 0o373: "germandbls",
	} {
		e[code] = glyphText(n)
	}
	return e
}()

func namedEncoding(n name) (encoding, bool) {
	switch n {
	case "WinAnsiEncoding":
		return winAnsi, true
	case "MacRomanEncoding":
		return macRoman, true
	case "StandardEncoding", "MacExpertEncoding":
		return standard, true
	}
	return encoding{}, false
}
