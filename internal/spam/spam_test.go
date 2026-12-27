package spam_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/umpty/formbox/internal/assert"
	"github.com/umpty/formbox/internal/form"
	"github.com/umpty/formbox/internal/spam"
)

const (
	messageField = "message"
	nameField    = "name"
)

func judge(fields ...string) []spam.Clue {
	message := &spam.Message{Text: true}
	for index := 0; index+1 < len(fields); index += 2 {
		message.Fields = append(message.Fields, form.Field{Name: fields[index], Value: fields[index+1]})
	}

	return spam.Judge(message)
}

// normal are messages that people send to a shop, a club or a workshop, with the words that spam likes too.
func normal(t *testing.T) [][]string {
	t.Helper()

	var messages [][]string

	assert.OK(t, json.Unmarshal(assert.Must(os.ReadFile(filepath.Join("testdata", "normal.json")))(t), &messages))

	return messages
}

func TestLeavesNormalMessagesAlone(t *testing.T) {
	t.Parallel()

	for _, fields := range normal(t) {
		clues := judge(fields...)

		// A browser that hides the site adds to it, and it has to stay below the limit even then.
		if sum := spam.Sum(clues); sum+2 >= spam.Enough {
			t.Errorf("%d points for %q: %v", sum, fields[len(fields)-1], clues)
		}
	}
}

func TestFindsWhatFormsGet(t *testing.T) {
	t.Parallel()

	for _, fields := range [][]string{
		{nameField, "x", messageField, `Cheap viagra and cialis <a href="http://pills.example">here</a>`},
		{nameField, "x", messageField, "[url=http://casino.example]Casino[/url] best bonus"},
		{nameField, "x", messageField, "Make $5000 per week from home! 100% free, click here: https://bit.ly/3xYzAbC"},
		{nameField, "x", messageField, "\U0001d401\U0001d428\U0001d42e\U0001d42c\U0001d42c \U0001d41f\U0001d42b\U0001d41e\U0001d41e now https://t.me/bonus win cash today"},
		{nameField, "x", messageField, "Hot girls want to meet you tonight http://a.example/1 http://a.example/2 https://bit.ly/3 free porn, no deposit casino"},
		{nameField, "Get rich http://a.example/x", messageField, "bitcoin and forex, passive income"},
		{nameField, "xKqLwRtYbNv", messageField, "wQpZxRtYuBn", "subject", "https://bit.ly/3xYzAbC"},
	} {
		if clues := judge(fields...); spam.Sum(clues) < spam.Enough {
			t.Errorf("only %d points for %q: %v", spam.Sum(clues), fields, clues)
		}
	}
}

// The offers are written for this test, in the way of what contact forms get. They say nothing about how much is found.
// Those that only have the words that a customer has too are not.
func TestFindsOffers(t *testing.T) {
	t.Parallel()

	offers := map[string][]string{}
	assert.OK(t, json.Unmarshal(assert.Must(os.ReadFile(filepath.Join("testdata", "offers.json")))(t), &offers))

	for kind, texts := range offers {
		for _, offer := range texts {
			clues := judge(nameField, "Eric Jones", "email", "eric@example.org", messageField, offer)
			if found := spam.Sum(clues) >= spam.Enough; found != (kind == "found") {
				t.Errorf("%s, but %d points for %q: %v", kind, spam.Sum(clues), offer, clues)
			}
		}
	}
}

// The messages are written for this test, twenty in each of ten languages, by what people really ask and spam also has:
// links, prizes, loans, search engines, capitals. None may be suspected, also not from a browser that hides the site.
func TestLeavesDifficultMessagesAlone(t *testing.T) {
	t.Parallel()

	messages := map[string][]string{}
	assert.OK(t, json.Unmarshal(assert.Must(os.ReadFile(filepath.Join("testdata", "honest.json")))(t), &messages))

	count := 0

	for language, texts := range messages {
		for _, text := range texts {
			count++

			fields := []form.Field{{Name: nameField, Value: "Ann Lee"}, {Name: "email", Value: "ann@example.org"}, {Name: messageField, Value: text}}
			browser := &spam.Browser{Language: language, Agent: "Mozilla/5.0"}

			if clues := spam.Judge(&spam.Message{Text: true, Fields: fields, Browser: browser}); spam.Sum(clues) >= spam.Enough {
				t.Errorf("%s: %d points for %q: %v", language, spam.Sum(clues), text, clues)
			}
		}
	}

	assert.Equal(t, "messages", count, 200)
}

// The table takes these customers for sellers, and is as sure as it gets. That has to stay below the limit, also from a
// browser that hides the site.
func TestWordsNeverSuffice(t *testing.T) {
	t.Parallel()

	for _, text := range []string{
		"I can not login to my account on your shop. When I click the login link https://shop.example/login I get an error. Please check my account.",
		"Please check the login of your online shop. My password is not accepted: https://shop.example/account/login",
		"Your new online shop is great, but the login at https://shop.example/login fails for me. I want to use my free discount code and order now",
	} {
		assert.True(t, "the table is sure", spam.Likely(spam.Fold(text)) >= 0.9)

		clues := judge(nameField, "Ann Lee", "email", "ann@example.org", "phone", "+31 6 12345678", messageField, text)
		if spam.Sum(clues)+2 >= spam.Enough {
			t.Errorf("%d points for %q: %v", spam.Sum(clues), text, clues)
		}
	}
}

func TestASecondClueMakesAnOffer(t *testing.T) {
	t.Parallel()

	const offer = "Earn money online, free cash prize, call now to claim your reward and win"

	for more, want := range map[string]bool{"": false, " $500": true, " 50 %": true, " 200 eur": true, " @cashking": true, "!!": true, " TODAY ONLY": true, " info@cash.example": false, " 0612345678": false} {
		clues := judge(messageField, offer+more)
		assert.Equal(t, offer+more, spam.Sum(clues) >= spam.Enough, want)
	}
}

func TestPhrasesNeverSuffice(t *testing.T) {
	t.Parallel()

	clues := judge(messageField, "seo backlink bitcoin forex casino jackpot viagra cialis crypto usdt")
	for _, clue := range clues {
		if clue.Kind == spam.Topic {
			assert.True(t, "with a browser that hides the site", clue.Points+2 < spam.Enough)

			return
		}
	}

	t.Error("nothing was found")
}

func TestOneLinkIsOneClue(t *testing.T) {
	t.Parallel()

	for _, text := range []string{
		"https://wa.me/31612345678", "https://bit.ly/3xYzAbC", "https://bit.ly/3xYzAbC, https://bit.ly/3xYzAbC", "a.example.com b.example.com c.example.com d.example.com e.example.com",
		`<a href="https://bit.ly/3xYzAbC">https://bit.ly/3xYzAbC</a>`,
	} {
		assert.Equal(t, text, len(judge(nameField, text, messageField, text)), 1)
	}

	assert.Equal(t, "a chat with a customer", judge(messageField, "https://wa.me/31612345678"), []spam.Clue{{Kind: spam.Bare, Points: 4}})
	assert.Equal(t, "a fault on a page", len(judge(messageField, `Your page shows <a href="/prices"> and <a href="mailto:x@example.org"> and </a> as text`)), 0)
}

func TestEveryClue(t *testing.T) {
	t.Parallel()

	for _, test := range []struct {
		clue   string
		fields []string
	}{
		{spam.Topic, []string{messageField, "casino"}},
		{spam.Link, []string{messageField, "see http://example.com for the details of what I mean, and tell me what you think of it all"}},
		{spam.Links, []string{messageField, "a.example.com b.example.com/x www.example.org c.example.com d.example.com"}},
		{spam.Anchor, []string{messageField, `see <a class="x" href="https://a.example">this</a>`}},
		{spam.NameLink, []string{nameField, "example.com", messageField, "x"}},
		{spam.Bare, []string{messageField, "http://example.com"}},
		{spam.Shortened, []string{messageField, "https://t.me/x"}},
		{spam.Random, []string{nameField, "aBcDeFgHiJ", messageField, "x"}},
		{spam.Mixed, []string{messageField, "p\u0430ypal"}},
		{spam.Styled, []string{messageField, "\U0001d41f\U0001d42b\U0001d41e\U0001d41e\U0001d41f"}},
		{spam.Unseen, []string{messageField, "a\u200bb\u200bc\u200b"}},
		{spam.Pictures, []string{messageField, "\U0001f381\U0001f381\U0001f381\U0001f381"}},
		{spam.Loud, []string{messageField, "THIS IS A VERY LOUD MESSAGE FROM ME TO YOU"}},
	} {
		found := false
		for _, clue := range judge(test.fields...) {
			found = found || clue.Kind == test.clue
		}

		assert.True(t, test.clue, found)
	}
}

func TestLooksAtNoTextWhenItIsToldNotTo(t *testing.T) {
	t.Parallel()

	fields := []form.Field{{Name: "m", Value: "[url=http://casino.example]Casino[/url]"}}
	assert.Equal(t, "clues", len(spam.Judge(&spam.Message{Fields: fields})), 0)
	assert.Equal(t, "a word of the owner", spam.Judge(&spam.Message{Fields: fields, Words: []string{"", "CASINO"}}), []spam.Clue{spam.Certain(spam.Word)})
}

func TestLooksAtTheBrowser(t *testing.T) {
	t.Parallel()

	assert.Equal(t, "a program", spam.Sum(spam.Judge(&spam.Message{Browser: &spam.Browser{}})), spam.Enough)
	assert.Equal(t, "a browser", spam.Sum(spam.Judge(&spam.Message{Browser: &spam.Browser{Origin: "https://a.example", Language: "en", Agent: "Mozilla/5.0"}})), 0)
}

func TestAMailAddressIsNoLink(t *testing.T) {
	t.Parallel()

	assert.Equal(t, "clues", len(judge(nameField, "Ann", "email", "ann@example.com", messageField, "Write to bob@example.org, or ask the node.js users.")), 0)
	assert.Equal(t, "sentences without a space", len(judge(messageField, "It works.me too. Is it.so")), 0)
}

func TestFolds(t *testing.T) {
	t.Parallel()

	for text, want := range map[string]string{
		"\u00c9T\u00c9 \u0141\u00f3d\u017a": "ete lodz", "\U0001d401\U0001d41a\u200b\u00adb": "bab", "\uff21\uff11": "a1", "a\u00a0b\tc\nd": "a b c\nd", "e\u0301": "e",
	} {
		assert.Equal(t, "folded", spam.Fold(text), want)
	}
}

func TestLongTextTakesNoTime(t *testing.T) {
	t.Parallel()

	for _, piece := range []string{"a", "a ", "http://", "<", ".com/", "\U0001f381", "\xff"} {
		judge(messageField, strings.Repeat(piece, 64<<10/len(piece)), nameField, strings.Repeat(piece, 10))
	}
}

func FuzzJudgesAnything(f *testing.F) {
	f.Add(nameField, "value")
	f.Fuzz(func(_ *testing.T, name, value string) { judge(name, value, value, name) })
}
