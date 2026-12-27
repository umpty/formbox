package spam

import (
	"regexp"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"
)

// Fold makes texts alike that look alike: lower case, plain letters instead of styled ones, one kind of space.
func Fold(text string) string {
	var folded strings.Builder

	folded.Grow(len(text))

	for _, letter := range text {
		letter = plain(letter)

		switch {
		case letter == '\n', letter == ' ':
			folded.WriteRune(letter)
		case unicode.IsSpace(letter):
			folded.WriteByte(' ')
		case unicode.Is(unicode.Cf, letter), unicode.Is(unicode.Mn, letter):
		default:
			folded.WriteRune(unicode.ToLower(letter))
		}
	}

	return folded.String()
}

const (
	alphabet    = 26
	bothCases   = 2
	firstStyled = 0x1d400
)

// plain turns the letters that exist in Unicode for formulas and in full width into those of a keyboard, and takes the
// accents off the common ones.
func plain(letter rune) rune {
	switch {
	case letter < utf8.RuneSelf:
		return letter
	case letter >= firstStyled && letter <= 0x1d6a3:
		position := (letter - firstStyled) % (bothCases * alphabet)

		return 'a' + position%alphabet
	case letter >= 0xff01 && letter <= 0xff5e:
		return letter - 0xff01 + '!'
	}

	const (
		accents = "\u00e0\u00e1\u00e2\u00e3\u00e4\u00e5\u0105\u00e7\u0107\u00e8\u00e9\u00ea\u00eb\u0119\u00ec\u00ed\u00ee\u00ef\u0142\u00f1\u0144" +
			"\u00f2\u00f3\u00f4\u00f5\u00f6\u00f8\u015b\u00f9\u00fa\u00fb\u00fc\u017c\u017a"
		without = "aaaaaaacceeeeeiiiilnnoooooosuuuuzz"
	)

	if position := strings.IndexRune(accents, unicode.ToLower(letter)); position >= 0 {
		return rune(without[utf8.RuneCountInString(accents[:position])])
	}

	return letter
}

func isStyled(letter rune) bool {
	return letter >= firstStyled && letter <= 0x1d7ff || letter >= 0x1f130 && letter <= 0x1f189 || letter >= 0x24b6 && letter <= 0x24e9
}

// countedLinks is more than any rule needs to know.
const countedLinks = 20

// links finds the addresses that somebody could follow, also those without http in front, each once. A mail address is none.
func links(text string) []string {
	var found []string

	note := func(link string) {
		if len(found) < countedLinks && !slices.Contains(found, link) {
			found = append(found, link)
		}
	}

	for word := range strings.FieldsFuncSeq(text, separates) {
		word = strings.TrimRight(word, ".,;:!?")

		if start := strings.Index(word, "://"); start > 0 {
			note(word[start+len("://"):])
		} else if !strings.Contains(word, "@") && looksLikeHost(word) {
			note(word)
		}
	}

	return found
}

func separates(letter rune) bool {
	return unicode.IsSpace(letter) || strings.ContainsRune(`<>"'()[]{}|,=`, letter)
}

func looksLikeHost(word string) bool {
	host, _, path := strings.Cut(word, "/")

	dot := strings.LastIndexByte(host, '.')
	if dot < 1 || strings.HasPrefix(host, ".") {
		return false
	}

	if strings.HasPrefix(host, "www.") {
		return true
	}

	ending := host[dot+1:]

	return isOneOf(ending, "com", "net", "org", "info", "biz", "ru", "xyz", "top", "tk", "cc", "icu") ||
		path && isOneOf(ending, "me", "co", "io", "ly", "gl", "gg", "to", "in", "site", "online", "shop", "club", "link", "live", "app", "id", "is", "at", "by", "ph")
}

func isOneOf(text string, choices ...string) bool {
	return slices.Contains(choices, text)
}

// markup finds the links of forums, which mean nothing in a contact form and only programs send.
func markup(text string) bool {
	return containsAny(text, "[url=http", "[url]http", "[link=http")
}

// anchored finds HTML that leads to another site. Whoever reports a fault on a page writes HTML too.
func anchored(text string) bool {
	for rest := text; ; {
		_, after, found := strings.Cut(rest, "<a ")
		if !found {
			return false
		}

		tag, _, _ := strings.Cut(after, ">")
		if containsAny(tag, "href=\"http", "href='http", "href=http") {
			return true
		}

		rest = after
	}
}

// isShortened finds links that hide where they go.
func isShortened(link string) bool {
	host, _, path := strings.Cut(link, "/")

	return path && isOneOf(host, "bit.ly", "t.me", "tinyurl.com", "goo.gl", "cutt.ly", "is.gd", "rebrand.ly", "t.co", "telegra.ph",
		"clck.ru", "ow.ly", "shorturl.at", "rb.gy", "s.id", "vk.cc")
}

var (
	amounts = regexp.MustCompile(`[$\x{20ac}\x{a3}\x{20bd}\x{20b9}] ?\d|\d[\d.,]* ?(?:[$\x{20ac}\x{a3}\x{20bd}\x{20b9}%]|\x{440}\x{443}\x{431}|\x{442}\x{44b}\x{441}|usd|eur|dollar|pound)`)
	handles = regexp.MustCompile(`(?:^|[^\w.])@[a-z]\w{3,}`)
)

// isPushy finds an amount of money or a percentage, a handle to write to, and shouting. Telephone numbers and links do
// not count, because customers leave them all the time.
func isPushy(text, folded string) bool {
	return amounts.MatchString(folded) || handles.MatchString(folded) || isShouting(text)
}

func isShouting(text string) bool {
	if strings.Count(text, "!") >= loudSigns {
		return true
	}

	loud := 0

	for word := range strings.FieldsFuncSeq(text, func(letter rune) bool { return !unicode.IsLetter(letter) }) {
		if utf8.RuneCountInString(word) >= loudWord && strings.ToUpper(word) == word && strings.ToLower(word) != word {
			loud++
		}
	}

	return loud >= loudWords
}

// isRandom finds names such as xKqLwRtYbNv, which programs fill in and no language has.
func isRandom(words []string) bool {
	for _, word := range words {
		turns, letters := 0, []rune(word)

		for index := 1; index < len(letters); index++ {
			if unicode.IsLower(letters[index-1]) && unicode.IsUpper(letters[index]) {
				turns++
			}
		}

		if len(letters) >= randomLength && turns >= randomTurns {
			return true
		}
	}

	return false
}

// isMixed finds words that borrow letters from another alphabet because they look the same.
func isMixed(text string) bool {
	for word := range strings.FieldsFuncSeq(text, func(letter rune) bool { return !unicode.IsLetter(letter) }) {
		latin, cyrillic := 0, 0

		for _, letter := range word {
			if unicode.Is(unicode.Latin, letter) {
				latin++
			}

			if unicode.Is(unicode.Cyrillic, letter) {
				cyrillic++
			}
		}

		if latin > 0 && cyrillic > 0 && latin+cyrillic > mixedLength {
			return true
		}
	}

	return false
}

type letters struct {
	all, upper, lower, styled, unseen, pictures int
}

func count(text string) letters {
	var counted letters

	for _, letter := range text {
		switch {
		case isStyled(letter):
			counted.styled++
		case letter == '\u200b', letter == '\u2060', letter == '\ufeff', letter == '\u00ad', letter == '\u202e':
			counted.unseen++
		case unicode.Is(unicode.So, letter):
			counted.pictures++
		case unicode.IsUpper(letter):
			counted.upper++
		case unicode.IsLower(letter):
			counted.lower++
		}

		counted.all++
	}

	return counted
}
