package spam_test

import (
	"strings"
	"testing"

	"github.com/umpty/formbox/internal/form"
	"github.com/umpty/formbox/internal/spam"
)

func BenchmarkJudge(b *testing.B) {
	for _, piece := range []string{"a", "a ", "http://", "<", ".com/", "\U0001f381", "\xff", "the lamp is 1.50 "} {
		text := strings.Repeat(piece, 256<<10/len(piece))
		b.Run(piece, func(b *testing.B) {
			for b.Loop() {
				spam.Judge(&spam.Message{Fields: []form.Field{{Name: "message", Value: text}}, Text: true})
			}
		})
	}
}
