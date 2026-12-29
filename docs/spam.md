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

Besides, there is a [list of phrases](../internal/spam/topics.go) in nine languages for what forms are spammed with and comments are not. It was written by hand.

No public collection of spam from contact forms was found. So the table was learned from comments, text messages and chat messages:

| Source | License | Learned from |
|---|---|---|
| [YouTube Spam Collection](https://archive.ics.uci.edu/dataset/380/youtube+spam+collection), T. C. Alberto, J. V. Lochter, T. A. Almeida | CC BY 4.0 | Comments below three videos |
| [SMS Spam Collection](https://archive.ics.uci.edu/dataset/228/sms+spam+collection), T. A. Almeida, J. M. Gomez Hidalgo | CC BY 4.0 | 70 percent |
| [telegram-spam-ham](https://huggingface.co/datasets/thehamkercat/telegram-spam-ham), chat messages and mail, English and Hindi | WTFPL | 70 percent |
| [anti_spam_ru](https://huggingface.co/datasets/DmitryKRX/anti_spam_ru), chat messages, and mail that was translated to Russian | Apache 2.0 | 70 percent |

### When the words are enough

Most spam is nothing but its words. When the filter is sure of them, it suspects the entry without another reason, and now and then it takes a customer for a seller. A suspected entry is not lost. It is on its list with the reason, and the mail of the day says that there is one.

One case has a rule of its own: somebody who writes that he cannot sign in, or that his order did not come. Such a report needs a second clue.

What this means:

- It misses a lot of spam, and that is by choice. A wrong suspicion can cost a customer, and a piece of spam in the list costs a click.
- Somebody who offers help with search engines, without a link and in the words of a customer who asks for it, is not suspected. That is a frequent kind of spam.
- It knows advertising in English and Russian. In other languages it finds little by its words. Links, markup, the hidden field and your own words work in every language.

`make learn` makes a new table from the sources.
