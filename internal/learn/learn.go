// Package learn finds the weights of words from examples of spam and of normal messages.
package learn

import (
	"math"
	"math/rand/v2"

	"github.com/umpty/formbox/internal/spam"
)

const (
	rounds  = 12
	speed   = 0.6
	decay   = 2e-6
	largest = 127
	penalty = 1e-5
)

// Example is a message that people looked at.
type Example struct {
	Text string
	Spam bool
}

// Weights learns by logistic regression. The same examples in the same order always give the same weights.
func Weights(examples []Example) []byte {
	weights := make([]float64, spam.Buckets)
	tokens := make([][]uint16, len(examples))

	for index, example := range examples {
		tokens[index] = spam.Tokens(spam.Fold(example.Text))
	}

	order := rand.New(rand.NewPCG(1, 1)) //nolint:gosec // the result has to be the same each time

	step := 0
	for range rounds {
		for _, index := range order.Perm(len(examples)) {
			learn(weights, tokens[index], examples[index].Spam, speed/(1+decay*float64(step)*rounds))
			step++
		}
	}

	written := make([]byte, len(weights))
	for index, weight := range weights {
		written[index] = byte(int8(max(-largest, min(largest, math.Round(weight*spam.Scale))))) //nolint:gosec // it is read as a signed number again
	}

	return written
}

func learn(weights []float64, tokens []uint16, isSpam bool, rate float64) { //nolint:revive // it is the answer to learn
	if len(tokens) == 0 {
		return
	}

	share := 1 / math.Sqrt(float64(len(tokens)))
	sum := weights[0]

	for _, token := range tokens {
		sum += weights[token] * share
	}

	wanted := 0.0
	if isSpam {
		wanted = 1
	}

	miss := wanted - 1/(1+math.Exp(-sum))
	weights[0] += rate * miss * share

	for _, token := range tokens {
		weights[token] += rate * (miss*share - penalty*weights[token])
	}
}
