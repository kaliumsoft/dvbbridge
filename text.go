package main

// DVB text decoding (ETSI EN 300 468 annex A). Spanish broadcasters use the
// default ISO 6937 table, ISO 8859-15 (0x0B) or UTF-8 (0x15).

import (
	"strings"
	"unicode/utf16"
	"unicode/utf8"
)

func dvbString(b []byte) string {
	if len(b) == 0 {
		return ""
	}
	var s string
	switch c := b[0]; {
	case c >= 0x20:
		s = iso6937(b)
	case c == 0x15:
		s = strings.Map(func(r rune) rune {
			switch {
			case r == 0xE08A:
				return '\n'
			case r >= 0xE080 && r <= 0xE09F:
				return -1
			}
			return r
		}, strings.ToValidUTF8(string(b[1:]), ""))
	case c >= 0x01 && c <= 0x0B:
		s = iso8859(b[1:], int(c)+4)
	case c == 0x10 && len(b) >= 3:
		s = iso8859(b[3:], int(b[2]))
	case c == 0x11:
		u := make([]uint16, 0, len(b)/2)
		for i := 1; i+1 < len(b); i += 2 {
			u = append(u, uint16(b[i])<<8|uint16(b[i+1]))
		}
		s = string(utf16.Decode(u))
	default:
		s = iso8859(b[1:], 1)
	}
	return strings.TrimSpace(strings.ReplaceAll(s, "\x00", ""))
}

var latin9 = map[byte]rune{0xA4: '€', 0xA6: 'Š', 0xA8: 'š', 0xB4: 'Ž', 0xB8: 'ž', 0xBC: 'Œ', 0xBD: 'œ', 0xBE: 'Ÿ'}

// iso8859 handles the Latin parts used in Western Europe; other parts fall
// back to Latin-1, which keeps ASCII intact.
func iso8859(b []byte, part int) string {
	var sb strings.Builder
	for _, c := range b {
		switch {
		case c == 0x8A:
			sb.WriteByte('\n')
		case c >= 0x80 && c <= 0x9F:
		default:
			if r, ok := latin9[c]; ok && part == 15 {
				sb.WriteRune(r)
			} else {
				sb.WriteRune(rune(c))
			}
		}
	}
	return sb.String()
}

var iso6937Chars = map[byte]rune{
	0xA1: '¡', 0xA2: '¢', 0xA3: '£', 0xA5: '¥', 0xA7: '§', 0xA8: '¤', 0xA9: '‘', 0xAA: '“', 0xAB: '«',
	0xB0: '°', 0xB1: '±', 0xB2: '²', 0xB3: '³', 0xB4: '×', 0xB5: 'µ', 0xB6: '¶', 0xB7: '·', 0xB8: '÷',
	0xB9: '’', 0xBA: '”', 0xBB: '»', 0xBC: '¼', 0xBD: '½', 0xBE: '¾', 0xBF: '¿',
	0xD0: '―', 0xD1: '¹', 0xD2: '®', 0xD3: '©', 0xD4: '™', 0xD5: '♪',
	0xE1: 'Æ', 0xE2: 'Đ', 0xE3: 'ª', 0xE8: 'Ł', 0xE9: 'Ø', 0xEA: 'Œ', 0xEB: 'º', 0xEC: 'Þ',
	0xF1: 'æ', 0xF2: 'đ', 0xF3: 'ð', 0xF8: 'ł', 0xF9: 'ø', 0xFA: 'œ', 0xFB: 'ß', 0xFC: 'þ',
}

// Precomposed letters for each ISO 6937 non-spacing diacritic (0xC1..0xCF).
var iso6937Compose = map[byte]string{
	0xC1: "AÀEÈIÌOÒUÙaàeèiìoòuù",
	0xC2: "AÁEÉIÍOÓUÚYÝaáeéiíoóuúyý",
	0xC3: "AÂEÊIÎOÔUÛaâeêiîoôuû",
	0xC4: "AÃNÑOÕaãnñoõ",
	0xC8: "AÄEËIÏOÖUÜaäeëiïoöuüyÿ",
	0xCA: "AÅaå",
	0xCB: "CÇcç",
}

var iso6937Combining = map[byte]rune{0xC1: 0x300, 0xC2: 0x301, 0xC3: 0x302, 0xC4: 0x303, 0xC5: 0x304, 0xC6: 0x306,
	0xC7: 0x307, 0xC8: 0x308, 0xCA: 0x30A, 0xCB: 0x327, 0xCD: 0x30B, 0xCE: 0x328, 0xCF: 0x30C}

func iso6937(b []byte) string {
	var sb strings.Builder
	for i := 0; i < len(b); i++ {
		c := b[i]
		switch {
		case c == 0x8A:
			sb.WriteByte('\n')
		case c < 0x80:
			sb.WriteByte(c)
		case c >= 0xC1 && c <= 0xCF:
			if i+1 >= len(b) {
				continue
			}
			i++
			if r, ok := compose(c, b[i]); ok {
				sb.WriteRune(r)
			} else if b[i] < 0x80 {
				sb.WriteByte(b[i])
				if m, ok := iso6937Combining[c]; ok {
					sb.WriteRune(m)
				}
			}
		default:
			if r, ok := iso6937Chars[c]; ok {
				sb.WriteRune(r)
			} else if c == 0xA0 {
				sb.WriteByte(' ')
			}
		}
	}
	return sb.String()
}

func compose(diacritic, base byte) (rune, bool) {
	s := iso6937Compose[diacritic]
	for i := 0; i < len(s); {
		if s[i] == base {
			r, _ := utf8.DecodeRuneInString(s[i+1:])
			return r, true
		}
		_, n := utf8.DecodeRuneInString(s[i+1:])
		i += 1 + n
	}
	return 0, false
}
