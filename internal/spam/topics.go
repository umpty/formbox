package spam

import (
	"strings"
	"unicode"
	"unicode/utf8"
)

const wholeWord = 6

// topics counts how many different phrases a folded text has of what is advertised in contact forms.
func topics(text string) int {
	count := 0

	for _, phrase := range phrases() {
		if contains(text, phrase) {
			count++
		}
	}

	return count
}

// contains finds a phrase at the start of a word. A short one has to be the whole word.
func contains(text, phrase string) bool {
	for offset := 0; ; {
		index := strings.Index(text[offset:], phrase)
		if index < 0 {
			return false
		}

		start := offset + index
		end := start + len(phrase)
		before, _ := utf8.DecodeLastRuneInString(text[:start])
		after, _ := utf8.DecodeRuneInString(text[end:])

		if !unicode.IsLetter(before) && (len(phrase) > wholeWord || !unicode.IsLetter(after)) {
			return true
		}

		offset = end
	}
}

// phrases are folded. The public collections have little of this, because nobody posts it below a video or in a chat.
// Words that people also use when they ask something are left out, however often spam has them: free, money, credit.
func phrases() []string {
	return []string{
		"seo", "backlink", "guest post", "domain authority", "page of google", "top of google", "rank on google", "google ranking", "rank your",
		"your website traffic", "traffic to your", "increase your traffic", "visitors to your", "more leads", "lead generation", "generate leads",
		"redesign your", "email list", "digital marketing", "increase your sales", "boost your", "explainer video", "white label",
		"suchmaschinenoptimierung", "bei google auf", "zoekmachineoptimalisatie", "hoger in google", "referencement", "premiere page de google",
		"posicionamiento web", "posicionamiento seo", "primera pagina de google", "posizionamento", "prima pagina di google", "primeira pagina do google",
		"pozycjonowan", "раскрутк", "продвижение сайт",
		"crypto", "bitcoin", "forex", "usdt", "passive income", "make money", "earn money", "extra income", "trading bot", "investment opportunity",
		"business proposal", "loan up to", "get a loan", "fast funding", "no credit check", "payday loan", "geld verdienen", "nebenverdienst",
		"kredit ohne", "gagner de l'argent", "ganar dinero", "guadagnare", "ganhar dinheiro", "zarabia", "pozyczk", "заработок", "заработка", "криптовалют",
		"casino", "free spins", "no deposit", "jackpot", "lottery", "sports betting", "казино",
		"viagra", "cialis", "without prescription", "male enhancement", "weight loss pill", "onlyfans", "escort", "porn", "sex tonight", "hot girls",
		"girls in your", "dating site",
	}
}
