package mailtext

import (
	"strings"
	"unicode/utf8"
)

// windows1252 are the characters Windows-1252 puts at 0x80 to 0x9F, where
// ISO-8859-1 has control characters. Its other bytes are the code points
// they name.
var windows1252 = [32]rune{
	'€', 0x81, '‚', 'ƒ', '„', '…', '†', '‡', 'ˆ', '‰', 'Š', '‹', 'Œ', 0x8d, 'Ž', 0x8f,
	0x90, '‘', '’', '“', '”', '•', '–', '—', '˜', '™', 'š', '›', 'œ', 0x9d, 'ž', 'Ÿ',
}

// Text reads a body's bytes as text. Mail from older systems often comes in
// ISO-8859-1 or Windows-1252, which are not UTF-8 and would show as �.
// Bytes that are not UTF-8 are read as Windows-1252, as browsers read both.
func Text(b []byte) string {
	if utf8.Valid(b) {
		return string(b)
	}
	var s strings.Builder
	s.Grow(len(b) + len(b)/4)
	for _, c := range b {
		if c >= 0x80 && c < 0xa0 {
			s.WriteRune(windows1252[c-0x80])
		} else {
			s.WriteRune(rune(c))
		}
	}
	return s.String()
}
