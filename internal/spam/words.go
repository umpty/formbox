package spam

import (
	_ "embed" // the weights
	"math"
	"strings"
	"unicode"
)

const (
	// Buckets is how many weights there are. Every word and every pair of words has one, and some share one.
	Buckets = 1 << 16
	// Scale is what a weight of 1 is in the file.
	Scale = 16

	offsetBasis = 2166136261
	prime       = 16777619
	linkToken   = "<link>"
	textEnd     = "<>"
	manyWords   = 4000
	// toJudge is how many different words and pairs a text needs before they say anything.
	toJudge = 6
)

//go:embed words.bin
var weights string

// Tokens returns the buckets of the words of a folded text, each once.
func Tokens(text string) []uint16 {
	seen := map[uint16]struct{}{}
	tokens := []uint16{}
	before := textEnd

	note := func(token string) {
		bucket := hash(token)
		if _, found := seen[bucket]; !found {
			seen[bucket] = struct{}{}
			tokens = append(tokens, bucket)
		}
	}

	for _, word := range words(text) {
		note(word)
		note(before + " " + word)

		before = word
	}

	return tokens
}

func hash(text string) uint16 {
	sum := uint32(offsetBasis)

	for index := range len(text) {
		sum ^= uint32(text[index])
		sum *= prime
	}

	return uint16(sum>>16 ^ sum) //nolint:gosec // the upper half is folded in
}

// words cuts a text. Numbers become their length, links one word, and letters of languages without spaces stand alone.
func words(text string) []string {
	var found []string

	for part := range strings.FieldsSeq(text) {
		if len(found) >= manyWords {
			break
		}

		if len(links(part)) > 0 {
			found = append(found, linkToken)

			continue
		}

		found = append(found, split(part)...)
	}

	return found
}

func split(part string) []string {
	var (
		found []string
		word  strings.Builder
		digit bool
	)

	flush := func() {
		if word.Len() > 0 {
			found = append(found, word.String())
			word.Reset()
		}
	}

	for _, letter := range part {
		switch {
		case unicode.IsDigit(letter):
			if !digit {
				flush()
			}

			digit = true

			word.WriteByte('0')

			continue
		case standsAlone(letter):
			flush()
			found = append(found, string(letter))
		case unicode.IsLetter(letter):
			if digit {
				flush()
			}

			word.WriteRune(letter)
		case letter != '\'' && letter != '\u2019':
			flush()
		}

		digit = false
	}

	flush()

	return found
}

// standsAlone finds letters that are a word by themselves.
func standsAlone(letter rune) bool {
	return unicode.In(letter, unicode.Han, unicode.Hiragana, unicode.Katakana, unicode.So) || strings.ContainsRune("!?$\u20ac\u00a3%", letter)
}

// Likely returns how much the words of a folded text look like advertising, from 0 to 1.
func Likely(text string) float64 {
	weight := func(bucket uint16) float64 { return float64(int8(weights[bucket])) / Scale } //nolint:gosec // it was written as a signed number
	tokens := Tokens(text)
	if len(tokens) < toJudge {
		return 0
	}

	sum := weight(0)

	for _, token := range tokens {
		if token != 0 {
			sum += weight(token) / math.Sqrt(float64(len(tokens)))
		}
	}

	return 1 / (1 + math.Exp(-sum))
}
