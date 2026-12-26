package learn_test

import (
	"bufio"
	"encoding/csv"
	"encoding/json"
	"hash/fnv"
	"html"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/umpty/formbox/internal/assert"
	"github.com/umpty/formbox/internal/form"
	"github.com/umpty/formbox/internal/learn"
	"github.com/umpty/formbox/internal/spam"
)

func TestLearnsTheSameEachTime(t *testing.T) {
	t.Parallel()

	examples := []learn.Example{
		{Text: "earn money with our casino", Spam: true},
		{Text: "casino bonus, earn now", Spam: true},
		{Text: "is the lamp still there"},
		{Text: "when are you open", Spam: false},
		{Text: "", Spam: true},
	}

	first, second := learn.Weights(examples), learn.Weights(examples)
	assert.Equal(t, "weights", first, second)

	weight := func(word string) int8 { return int8(first[spam.Tokens(word)[0]]) } //nolint:gosec // it was written as a signed number
	assert.True(t, "casino is bad and lamp is not", weight("casino") > 0 && weight("lamp") < 0)
}

// rows reads a table without its first line, which has the names.
func rows(t *testing.T, path string) [][]string {
	t.Helper()

	file := assert.Must(os.Open(path))(t) //nolint:gosec // whoever runs the test chooses the path
	defer assert.Close(t, file)

	reader := csv.NewReader(file)
	reader.LazyQuotes, reader.FieldsPerRecord = true, -1

	return assert.Must(reader.ReadAll())(t)[1:]
}

// samples are the messages of one source. A part of them is for learning and the rest for measuring.
type samples struct {
	learning  []learn.Example
	measuring map[string][]learn.Example
	seen      map[string]bool
}

func (s *samples) add(source, text string, isSpam, forLearning bool) { //nolint:revive // they are properties of the text
	key := spam.Fold(text)
	if s.seen[key] {
		return
	}

	s.seen[key] = true

	one := learn.Example{Text: text, Spam: isSpam}
	if forLearning {
		s.learning = append(s.learning, one)
	} else {
		s.measuring[source] = append(s.measuring[source], one)
	}
}

// most chooses seven of ten messages by their content.
func most(text string) bool {
	sum := fnv.New32a()
	_, _ = sum.Write([]byte(text))

	return sum.Sum32()%10 < 7
}

func collect(t *testing.T, directory string) *samples {
	t.Helper()

	all := &samples{measuring: map[string][]learn.Example{}, seen: map[string]bool{}}

	// The comments below three videos are for learning, and those below two others for measuring.
	for index, path := range assert.Must(filepath.Glob(filepath.Join(directory, "youtube", "*.csv")))(t) {
		for _, row := range rows(t, path) {
			all.add("youtube comments", html.UnescapeString(row[3]), row[4] == "1", index < 3)
		}
	}

	messages := string(assert.Must(os.ReadFile(filepath.Join(directory, "SMSSpamCollection")))(t)) //nolint:gosec // whoever runs the test chooses the path
	for line := range strings.Lines(messages) {
		label, text, _ := strings.Cut(strings.TrimSpace(line), "\t")
		all.add("text messages", html.UnescapeString(text), label == "spam", most(text))
	}

	for _, row := range rows(t, filepath.Join(directory, "telegram.csv")) {
		all.add("telegram", row[1], row[0] == "spam", most(row[1]))
	}

	for _, row := range rows(t, filepath.Join(directory, "russian.csv")) {
		all.add("russian", row[0], row[1] == "1", most(row[0]))
	}

	file := assert.Must(os.Open(filepath.Join(directory, "questions.jsonl")))(t) //nolint:gosec // whoever runs the test chooses the path
	defer assert.Close(t, file)

	for scanner := bufio.NewScanner(file); scanner.Scan(); {
		var question struct {
			Language string `json:"language"`
			Text     string `json:"text"`
		}

		assert.OK(t, json.Unmarshal(scanner.Bytes(), &question))
		all.add("questions "+question.Language, question.Text, false, false)
	}

	return all
}

// TestMeasuresTheFilter needs what scripts/spam-data.sh downloads, at the path in FORMBOX_SPAM_DATA. With
// FORMBOX_LEARN=1 it writes new weights first, and then has to run once more to measure them.
func TestMeasuresTheFilter(t *testing.T) { //nolint:paralleltest // it takes all there is
	directory := os.Getenv("FORMBOX_SPAM_DATA")
	if directory == "" {
		t.Skip("FORMBOX_SPAM_DATA is not set")
	}

	all := collect(t, directory)

	if os.Getenv("FORMBOX_LEARN") != "" {
		assert.OK(t, os.WriteFile(filepath.Join("..", "spam", "words.bin"), learn.Weights(all.learning), 0o600))
		t.Logf("learned from %d messages, run this again to measure", len(all.learning))

		return
	}

	for _, source := range slices.Sorted(maps.Keys(all.measuring)) {
		var found, spams, wrong, normal int

		for _, one := range all.measuring[source] {
			clues := spam.Judge(&spam.Message{Fields: []form.Field{{Name: "message", Value: one.Text}}, Text: true})
			suspected := 0

			if spam.Sum(clues) >= spam.Enough {
				suspected = 1
			}

			if one.Spam {
				spams++
				found += suspected
			} else {
				normal++
				wrong += suspected
			}
		}

		t.Logf("%-18s %5d of %5d spam found, %3d of %5d normal suspected", source, found, spams, wrong, normal)

		if wrong*200 > normal {
			t.Errorf("%s: more than one of 200 normal messages is suspected", source)
		}
	}
}
