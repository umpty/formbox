# The filter

An entry gets points for what is odd about it, and with ten or more it is suspected. It is stored like any other, on a list of its own, with the reasons. No mail goes out for it, but a summary once a day says that there is something on the list. One click moves it to the others, and then it is sent.

## What gives points

| Reason | Points |
|---|---|
| The hidden field is filled in, sent from a site that is not in the settings, a word of your list, more than a few entries of a visitor while the form gets more than usual, links in the markup of forums such as `[url=` | 10 |
| The words read like advertising | 10, 6 or 2, by how sure the filter is. A customer who reports a problem with a sign-in or an order gets 6 at most |
| Links, all of them together: `<a href` to another site 7, five or more, or one in a name or another short field 6, a shortened one or little else than a link 4, any other 2. The last two do not count next to words that read like advertising | 7 to 2 |
| Phrases for what contact forms are spammed with: search engines, quick money, casinos, pills, dates | 6 for three, 4 for two, 2 for one |
| Random letters as a name, words of two alphabets, letters in the styles that Unicode has for formulas | 6 |
| Invisible letters, no language in the headers, a program that does not call itself a browser | 4 |
| No origin in the headers, four pictograms or more, only capitals | 2 |

Words that read like advertising can be [enough alone](#when-the-words-are-enough). Of everything else, what also fits honest people never suffices alone, and neither do the phrases together. A site is the same with and without `www` and encryption. `Text that reads like advertising` can be switched off for a form, for a site where people do write about loans or casinos. Then only the hidden field, the site, floods, your words and the headers count.

## The words

The text is judged by a table of 65,536 weights, 64 KB in the program. It was learned from messages that people had sorted into spam and normal, by logistic regression on words and pairs of words. Nothing is sent anywhere, and nothing is learned from your entries.

Besides, there is a [list of phrases](../internal/spam/topics.go) in nine languages for what forms are spammed with and comments are not. It was written by hand, so it is a guess and no measurement.

No public collection of spam from contact forms was found. So the table was learned from comments, text messages and chat messages:

| Source | License | Learned from | Measured with |
|---|---|---|---|
| [YouTube Spam Collection](https://archive.ics.uci.edu/dataset/380/youtube+spam+collection), T. C. Alberto, J. V. Lochter, T. A. Almeida | CC BY 4.0 | Comments below three videos | Comments below two others |
| [SMS Spam Collection](https://archive.ics.uci.edu/dataset/228/sms+spam+collection), T. A. Almeida, J. M. Gomez Hidalgo | CC BY 4.0 | 70 percent | 30 percent |
| [telegram-spam-ham](https://huggingface.co/datasets/thehamkercat/telegram-spam-ham), chat messages and mail, English and Hindi | WTFPL | 70 percent | 30 percent |
| [anti_spam_ru](https://huggingface.co/datasets/DmitryKRX/anti_spam_ru), chat messages, and mail that was translated to Russian | Apache 2.0 | 70 percent | 30 percent |
| [MInDS-14](https://huggingface.co/datasets/PolyAI/minds14), questions that people asked a bank in 14 languages and countries | CC BY 4.0 | Nothing | All |

## How well it works

Only the text was judged, as one field, without the hidden field and the headers. A message that occurs twice counts once, and no message that was learned from is measured.

| Source | Spam found | Normal messages suspected |
|---|---|---|
| Comments on YouTube, English | 147 of 346, 42 percent | 0 of 353 |
| Text messages, English | 143 of 196, 73 percent | 1 of 1317 |
| Telegram and mail, English and Hindi | 1016 of 1821, 56 percent | 6 of 4129 |
| Telegram and mail, Russian | 4560 of 6351, 72 percent | 26 of 12337 |
| Questions to a bank in Chinese, Czech, Dutch, English, French, German, Italian, Korean, Polish, Portuguese, Russian and Spanish | | 0 of 7812 |

The hard part is what customers write that spam has too. So 200 [messages](../internal/spam/testdata/honest.json) were written for this, twenty in each of ten languages: a shop that asks what help with search engines costs, a link to a chat, photos of a leak, a loan for a car, a prize for a raffle, a fault on a page with its HTML, a complaint in capitals. An earlier version suspected 21 of them. None is suspected now, also not when the browser hides the site, and a test keeps it so. Many are the same questions in another language, and whoever writes messages for his own filter knows what it looks at.

### When the words are enough

Most spam is nothing but its words. When the filter is sure of them, it suspects the entry without another reason, and now and then it takes a customer for a seller. The other way was measured too, where the words need a second clue, such as an amount of money, a handle or shouting:

| | Words can be enough | Words need a second clue |
|---|---|---|
| Spam found: YouTube, text messages, Telegram, Russian | 42, 73, 56 and 72 percent | 25, 54, 22 and 51 percent |
| Normal messages suspected | 33 of 18,136 | 24 of 18,136 |

A suspected entry is not lost. It is on its list with the reason, and the mail of the day says that there is one. So nine more in 18,136 cost less than the spam between the entries.

One case has a rule of its own: somebody who writes that he cannot sign in, or that his order did not come. The filter learned from messages where nobody has customers, and takes accounts and passwords for advertising. Such a [report](../internal/spam/testdata/reports.json) needs a second clue. Without the rule 3 of 24 were suspected, now none is. It and the rule about plain links cost 45 of the 5911 pieces of spam that were found without them.

What this means:

- It misses a lot of spam, and that is by choice. A wrong suspicion can cost a customer, and a piece of spam in the list costs a click.
- Somebody who offers help with search engines, without a link and in the words of a customer who asks for it, is not suspected. That is a frequent kind of spam.
- It knows advertising in English and Russian. In other languages it finds little by its words, but it does not suspect normal messages either. Links, markup, the hidden field and your own words work in every language.
- These are not messages from contact forms. How much spam of real forms it finds is not known, and depends most on the hidden field, which could not be measured.

`make spam` downloads the sources and measures again. `make learn` makes a new table.
