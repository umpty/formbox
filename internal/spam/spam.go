// Package spam says why an entry looks like spam. It asks nobody else and looks at nothing but the entry itself.
//
// Every clue has points, and an entry with enough of them is suspected. A clue that also fits honest people never
// suffices alone, because a wrong suspicion costs more than a piece of spam in the inbox.
package spam

import (
	"slices"
	"strings"

	"github.com/umpty/formbox/internal/form"
)

// Enough is how many points make an entry suspected.
const Enough = 10

const (
	certain  = 10
	stronger = 7
	strong   = 6
	medium   = 4
	pushy    = 3
	weak     = 2

	manyLinks    = 5
	fewWords     = 12
	shortValue   = 100
	fewNames     = 2
	randomLength = 8
	randomTurns  = 3
	mixedLength  = 3
	manyStyled   = 5
	manyUnseen   = 3
	manyPictures = 4
	loudLetters  = 30
	loudShare    = 5
	loudSigns    = 2
	loudWords    = 2
	loudWord     = 3
	manyTopics   = 3
	reading      = 64 << 10

	surely   = 0.9
	probably = 0.75
	maybe    = 0.5
)

// Clue is one reason to suspect an entry.
type Clue struct {
	Kind   string `json:"kind"`
	Points int    `json:"points"`
}

// The clues that suffice alone.
const (
	Trap      = "hidden field filled in"
	Elsewhere = "sent from another site"
	Flood     = "too many at once"
	Word      = "word on your list"
	Markup    = "link markup"
)

// The clues that need others.
const (
	NoOrigin  = "no origin"
	NoSpeech  = "no language"
	Program   = "not a browser"
	Link      = "link"
	Links     = "many links"
	Anchor    = "link in HTML"
	NameLink  = "link in a short field"
	Bare      = "little else than a link"
	Shortened = "shortened link"
	Offer     = "reads like advertising"
	Half      = "reads a little like advertising"
	Pushy     = "amounts, handles or shouting"
	Topic     = "what forms are spammed with"
	Random    = "random letters"
	Mixed     = "mixed alphabets"
	Styled    = "styled letters"
	Unseen    = "invisible letters"
	Pictures  = "many pictograms"
	Loud      = "all capitals"
)

// Message is what there is to look at.
type Message struct {
	Fields []form.Field
	// Words are what the owner never wants to read.
	Words []string
	// Text says whether to look at the text. A site that deals in loans gets honest entries about loans.
	Text bool
	// Browser is what the browser said about itself. It is nil when nobody knows.
	Browser *Browser
}

// Browser holds the headers that every browser sends, with or without scripts.
type Browser struct {
	Origin   string
	Language string
	Agent    string
}

// Certain is a clue that suffices alone.
func Certain(kind string) Clue { return Clue{Kind: kind, Points: certain} }

// Sum adds up the points.
func Sum(clues []Clue) int {
	total := 0
	for _, clue := range clues {
		total += clue.Points
	}

	return total
}

// Judge returns what is suspicious.
func Judge(message *Message) []Clue {
	judge := judge{}

	if message.Browser != nil {
		judge.browser(message.Browser)
	}

	all := joined(message.Fields, func(string) bool { return true })
	folded := Fold(all)

	for _, word := range message.Words {
		judge.found(word != "" && strings.Contains(folded, Fold(word)), Word, certain)
	}

	if message.Text {
		for _, field := range message.Fields {
			judge.field(field, len(message.Fields))
		}

		judge.letters(all)
		judge.text(joined(message.Fields, func(name string) bool { return !asksForLink(name) }))
	}

	return judge.clues
}

type judge struct {
	clues []Clue
	// named is set when a link is where it has no place.
	named bool
}

// found notes a clue once, however often it occurs.
func (j *judge) found(holds bool, kind string, points int) { //nolint:revive // the condition is what it is about
	if holds && !slices.ContainsFunc(j.clues, func(clue Clue) bool { return clue.Kind == kind }) {
		j.clues = append(j.clues, Clue{Kind: kind, Points: points})
	}
}

func (j *judge) browser(browser *Browser) {
	j.found(browser.Origin == "", NoOrigin, weak)
	j.found(browser.Language == "", NoSpeech, medium)
	j.found(!strings.HasPrefix(browser.Agent, "Mozilla/"), Program, medium)
}

// field looks at one field. A link has no place in a name or a subject, but it has in a field that asks for one.
func (j *judge) field(field form.Field, fields int) {
	if fields < fewNames || len(field.Value) > shortValue || strings.Contains(field.Value, "\n") || asksForLink(field.Name) {
		return
	}

	j.named = j.named || !isMessage(field.Name) && len(links(Fold(field.Value))) > 0

	if words := strings.Fields(field.Value); len(words) <= fewNames && !strings.ContainsAny(field.Value, "@:/.") {
		j.found(isRandom(words), Random, strong)
	}
}

func asksForLink(name string) bool {
	return containsAny(Fold(name), "url", "link", "web", "site", "page", "portfolio", "profil", "github")
}

func isMessage(name string) bool {
	return containsAny(Fold(name), "message", "bericht", "nachricht", "mensaje", "mensagem", "messaggio", "comment", "text", "body",
		"question", "description", "details", "remark", "note", "wiadomosc")
}

func containsAny(text string, parts ...string) bool {
	return slices.ContainsFunc(parts, func(part string) bool { return strings.Contains(text, part) })
}

// joined is the text of the chosen fields, up to a length that keeps every look at it short.
func joined(fields []form.Field, chosen func(name string) bool) string {
	var text strings.Builder

	for _, field := range fields {
		if chosen(field.Name) {
			text.WriteString(field.Value)
			text.WriteByte('\n')
		}
	}

	return text.String()[:min(text.Len(), reading)]
}

func (j *judge) letters(text string) {
	counted := count(text)

	j.found(isMixed(text), Mixed, strong)
	j.found(counted.styled >= manyStyled, Styled, strong)
	j.found(counted.unseen >= manyUnseen, Unseen, medium)
	j.found(counted.pictures >= manyPictures, Pictures, weak)
	j.found(counted.upper >= loudLetters && counted.upper > counted.lower*loudShare, Loud, weak)
}

func (j *judge) text(text string) {
	folded := Fold(text)

	j.found(markup(folded), Markup, certain)
	j.links(folded, j.offer(text, folded))
	j.phrases(folded)
}

// offer looks at the words. They never suffice, however sure the table is, because it also takes a customer for a seller
// now and then. It needs something else that sellers do, or another clue.
func (j *judge) offer(text, folded string) (found bool) {
	switch likely := Likely(folded); {
	case likely >= surely:
		j.found(true, Offer, stronger)
		j.found(isPushy(text, folded), Pushy, pushy)
	case likely >= probably:
		j.found(true, Offer, strong)
	case likely >= maybe:
		j.found(true, Half, weak)

		return false
	default:
		return false
	}

	return true
}

// links notes one clue about all links together, the worst one. A link is no more suspicious because there are many ways
// to describe it. The table of words knows that there is one, so next to an offer a plain link says nothing new.
func (j *judge) links(text string, offered bool) {
	found := links(text)

	switch {
	case j.named:
		j.found(true, NameLink, strong)
	case anchored(text):
		j.found(true, Anchor, stronger)
	case len(found) == 0:
	case len(found) >= manyLinks:
		j.found(true, Links, strong)
	case slices.ContainsFunc(found, isShortened):
		j.found(true, Shortened, medium)
	case offered:
	case len(strings.Fields(text)) <= fewWords:
		j.found(true, Bare, medium)
	default:
		j.found(true, Link, weak)
	}
}

// phrases looks for what forms are spammed with. Customers ask about the same things, so the phrases never suffice, not
// even with a browser that says little.
func (j *judge) phrases(text string) {
	switch count := topics(text); {
	case count >= manyTopics:
		j.found(true, Topic, strong)
	case count > 1:
		j.found(true, Topic, medium)
	case count > 0:
		j.found(true, Topic, weak)
	default:
	}
}
