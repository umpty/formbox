# The filter

An entry gets points for what is odd about it, and with ten or more it is suspected. It is stored like any other, on a list of its own, with the reasons. No mail goes out for it, but a summary once a day says that there is something on the list. One click moves it to the others, and then it is sent.

## What gives points

| Reason | Points |
|---|---|
| The hidden field is filled in, sent from a site that is not in the settings, a word of your list, more entries than a form usually gets, link markup such as `<a href` | 10 |
| The text reads like advertising | 10, 6 or 2, by how sure the filter is |
| Phrases for what contact forms are spammed with: search engines, quick money, casinos, pills, dates | 10 for three, 8 for two, 4 for one |
| Three links or more, a link in a name or another short field, random letters as a name, words of two alphabets, letters in the styles that Unicode has for formulas | 6 |
| A shortened link, little else than a link, invisible letters | 4 |
| No language in the headers, a program that does not call itself a browser | 4 |
| One or two links, no origin in the headers, four pictograms or more, only capitals | 2 |

What also fits honest people never suffices alone. `Text that reads like advertising` can be switched off for a form, for a site where people do write about loans or casinos. Then only the hidden field, the site, floods, your words and the headers count.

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
| Comments on YouTube, English | 155 of 346, 45 percent | 0 of 353 |
| Text messages, English | 144 of 196, 73 percent | 1 of 1317 |
| Telegram and mail, English and Hindi | 1041 of 1821, 57 percent | 6 of 4129 |
| Telegram and mail, Russian | 4610 of 6351, 73 percent | 34 of 12337 |
| Questions to a bank in Chinese, Czech, Dutch, English, French, German, Italian, Korean, Polish, Portuguese, Russian and Spanish | | 0 of 7812 |

What this means:

- It misses a lot of spam, and that is by choice. A wrong suspicion can cost a customer, and a piece of spam in the list costs a click.
- It knows advertising in English and Russian. In other languages it finds little by its words, but it does not suspect normal messages either. Links, markup, the hidden field and your own words work in every language.
- These are not messages from contact forms. How much spam of real forms it finds is not known, and depends most on the hidden field, which could not be measured.

`make spam` downloads the sources and measures again. `make learn` makes a new table.
