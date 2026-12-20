package sysprompt

import (
	"strings"
	"unicode"
	"unicode/utf8"
)

// ReminderTag names the envelope Karya puts around text it adds to the
// conversation on its own (hook output, memory, state notes), as opposed to
// what the user typed or a tool returned.
const ReminderTag = "system-reminder"

// Reminder wraps text in the reminder envelope. Anything inside that looks
// like the tag is defanged first, so the text cannot close the envelope
// early or open a second one.
func Reminder(text string) string {
	text = strings.Trim(Defang(text), "\n")
	if strings.TrimSpace(text) == "" {
		return ""
	}
	return "<" + ReminderTag + ">\n" + text + "\n</" + ReminderTag + ">"
}

// Defang neutralises anything in s that a model could read as Karya's
// reminder tag: the tag itself and lookalikes built with other brackets,
// case, homoglyphs (Cyrillic, Greek, fullwidth), other dashes or invisible
// characters. The bracket becomes "&lt;", so the text stays readable but
// is no longer the tag. Tool results and user text pass through here, so a
// web page or a file cannot pose as Karya.
func Defang(s string) string { return DefangTag(s, ReminderTag) }

// DefangTag is Defang for any envelope tag: lookalikes of <tag> and </tag>
// lose their bracket, so text placed inside that envelope cannot close it
// early or open another.
func DefangTag(s, tag string) string {
	if !strings.ContainsFunc(s, isOpenBracket) {
		return s
	}
	want := letters(tag)
	var b strings.Builder
	for i := 0; i < len(s); {
		r, n := utf8.DecodeRuneInString(s[i:])
		if isOpenBracket(r) && looksLikeTag(s[i+n:], want) {
			b.WriteString("&lt;")
		} else {
			b.WriteString(s[i : i+n])
		}
		i += n
	}
	return b.String()
}

// letters is tag's letters, folded: what a lookalike must spell.
func letters(tag string) []rune {
	var out []rune
	for _, r := range tag {
		if unicode.IsLetter(r) {
			out = append(out, fold(r))
		}
	}
	return out
}

// looksLikeTag reports whether s (the text after an opening bracket) starts
// with an optional slash and then the tag's letters (want), once folded.
func looksLikeTag(s string, want []rune) bool {
	if len(want) == 0 {
		return false
	}
	got := make([]rune, 0, len(want))
	slash := false
	for _, r := range s {
		switch {
		case invisible(r) || unicode.IsSpace(r) || isDash(r):
			continue
		case !slash && len(got) == 0 && (r == '/' || r == '／' || r == '⁄' || r == '∕'):
			slash = true
			continue
		}
		f := fold(r)
		if f != want[len(got)] {
			return false
		}
		got = append(got, f)
		if len(got) == len(want) {
			return true
		}
	}
	return false
}

func isOpenBracket(r rune) bool {
	switch r {
	case '<', '\uff1c', '\ufe64', '\u2039', '\u3008', '\u2329', '\u27e8', '\u276e', '\u276c':
		return true
	}
	return false
}

func isDash(r rune) bool {
	switch r {
	case '-', '_', '‐', '‑', '‒', '–', '—', '―', '−', '﹣', '－', '＿', '·':
		return true
	}
	return false
}

func invisible(r rune) bool {
	switch r {
	case '\u200b', '\u200c', '\u200d', '\u2060', '\ufeff', '\u00ad', '\u180e', '\u034f':
		return true
	}
	return unicode.Is(unicode.Cf, r) // other format characters (bidi marks and the like)
}

// confusables maps letters that render like the ASCII letters of the tag.
var confusables = map[rune]rune{
	// Cyrillic
	'а': 'a', 'е': 'e', 'ё': 'e', 'і': 'i', 'ї': 'i', 'о': 'o', 'р': 'p', 'с': 'c', 'у': 'y', 'х': 'x',
	'ѕ': 's', 'ԁ': 'd', 'т': 't', 'м': 'm', 'п': 'n', 'г': 'r', 'һ': 'h', 'ј': 'j', 'ү': 'y',
	// Greek
	'ε': 'e', 'ι': 'i', 'ο': 'o', 'τ': 't', 'η': 'n', 'ν': 'v', 'υ': 'u', 'ρ': 'p', 'κ': 'k', 'γ': 'y',
	// Latin lookalikes
	'ı': 'i', 'ɪ': 'i', 'ʀ': 'r', 'ꜱ': 's', 'ᴅ': 'd', 'ᴇ': 'e', 'ᴍ': 'm', 'ɴ': 'n', 'ᴛ': 't', 'ʏ': 'y',
	// Letterlike symbols: they fill the holes in the math script and
	// double-struck alphabets (script e is ℯ, not U+1D4BA), and the small
	// roman numerals render as letters.
	'ℯ': 'e', 'ℰ': 'e', 'ⅇ': 'e', 'ℳ': 'm', 'ℛ': 'r', 'ℜ': 'r', 'ℝ': 'r', 'ℐ': 'i', 'ℑ': 'i', 'ⅈ': 'i',
	'ℕ': 'n', 'ⅆ': 'd', 'ⅅ': 'd', 'ⅰ': 'i', 'ⅾ': 'd', 'ⅿ': 'm',
}

func fold(r rune) rune {
	if r >= 0xFF01 && r <= 0xFF5E { // fullwidth ASCII
		r -= 0xFEE0
	}
	r = unicode.ToLower(r)
	if c, ok := confusables[r]; ok {
		return c
	}
	if r >= 0x1D400 && r <= 0x1D6A3 { // mathematical alphanumerics: bold, italic, script… a-z/A-Z in 52-letter runs
		off := (r - 0x1D400) % 52
		if off < 26 {
			return 'a' + off
		}
		return 'a' + off - 26
	}
	return r
}
