# Brief

| Field | Value |
|---|---|
| Size | application |
| Blueprint | [service.md](https://github.com/umpty/handbook/blob/main/blueprints/service.md) and [web-app.md](https://github.com/umpty/handbook/blob/main/blueprints/web-app.md) |
| Stack | go |
| Owner | ssl |

## Problem

A static site has no program behind it, so its contact form has to post to somebody else. A service does that by the entry or by the month, and keeps what the visitors of the site wrote. Software to host yourself exists, but an entry can still get lost on the way: the mail server is down for ten minutes and the notification never comes, or a filter throws a message away and tells the visitor that it was sent. Nobody notices, because the only one who knows is the visitor.

## Users

People who run one or some static sites and a small server: developers, clubs, small companies, agencies. They can start a binary or a container behind a reverse proxy. The visitors of their sites, who may have scripts off, use a screen reader, or write in any language.

## Prior art

The first three were run on the same day in a container with a small disk, a mail server that does not exist, and a form with a recipient. Then an entry was deleted, and its text was looked for in the files of the database.

| Tool | Used or read | Gets right | Gets wrong | We take |
|---|---|---|---|---|
| dsforms, December 2026 | Used | One Go binary with SQLite. Suspected entries go to a list with the reason, webhooks, export | A mail is tried once. When the mail server does not answer, it only writes a line in its log: nothing on the pages says that a mail did not go out. The network address of every visitor is stored. A deleted entry can still be read in the journal of the database until the server restarts. Starts with the password `admin`. On a full disk the visitor gets `internal error` and his text is gone | The list of suspected entries with a reason |
| Miniform 0.4 | Used | Stores before it sends, uploads, a queue with visible history, no address of the visitor | Mail and webhooks are tried again after 1, 5 and 15 seconds, and then given up. Only a hidden field against spam, or a script of a third party. A deleted entry can still be read in the journal. On a full disk an entry cannot be deleted either. The fields lose their order | The hidden field, the queue |
| formd 1 | Built, code and manual read | Mail in the same transaction as the entry, tries for about two days, retention for each form | Spam and repeated messages are thrown away, and the sender is told that they were sent. The strong part of the protection is a puzzle that needs its script | Mail in the same transaction |
| Formspree, Basin, Netlify Forms | Read | A form works in a minute, without scripts. `_gotcha`, `_next` | Entries are with the provider, limits by plan | The way a form is written |
| Formbricks | Read | Surveys with logic, analysis, many languages | Needs PostgreSQL, Redis and gigabytes of memory. Forms are made in it and shown by its script, a plain HTML form does not post to it | |
| Staticman | Read | Plain forms, entries become files in Git | For comments, not for messages: they are public or in a repository. No release since 2024 | |

The scorer of dsforms was also given the texts that the [filter](spam.md) was measured with, one by one and with its own threshold of 6. It found 12 of 352 pieces of spam from YouTube, 1 of 196 text messages, 46 of 1832 from Telegram and mail, and 365 of 6353 in Russian. Of the normal messages it suspected 234 of 12,365 in Russian and 21 of 4230 from Telegram and mail, and none of the others. It also counts how often an address posts and whether a hidden field is filled in, which this leaves out for both.

## What makes this one worth using

1. **An entry is on the disk before the visitor reads that it was sent**, also after `kill -9` and with a full disk, and both are shown by tests that anyone can run. When it cannot be stored the visitor gets his own text back, with a button to send it again.
2. **Mail that does not arrive is visible.** It is tried for three days, and every page of the interface says how much waits and why.
3. **Nothing is thrown away in silence.** What looks like spam is on a list of its own with the reason, and a mail says once a day that there is something on it. The filter asks nobody else, needs no script and no puzzle, and what it finds and what it gets wrong was [measured](spam.md).
4. **Deleting deletes.** The text is gone from every file of the database when the page comes back. How long entries stay is set for each form, and no address of a visitor is stored unless the form asks for it.
5. **It is small.** One binary of 15 MB and one process, which holds 7 MB of memory when nothing happens and about 32 MB with 50,000 entries and 50 visitors at once.

## Stack

Go: a network service that ships as one binary, with plain request and response work ([stack.md](https://github.com/umpty/handbook/blob/main/stack.md), step 3). SQLite without cgo as the store, because one file is what makes backup, deletion and moving simple. Rust was ruled out because nothing here is bound by latency or memory.

## Scope

- An address for each form that takes what a browser sends for a plain HTML form, with files when the form wants them.
- An answer in the language of the visitor, or a page of the owner.
- A list of entries to search, mark as done, export as CSV or JSON, and delete.
- Mail to several addresses, and a signed webhook, both with retries.
- A list of suspected entries, a filter for text, words of the owner, limits on floods.
- Retention, addresses of visitors and files, set for each form.
- Backup and a new password from the command line.

## Non goals

- A builder for forms, logic between questions, surveys and their analysis.
- A mail to the visitor. Anybody could enter the address of somebody else and make the server send mail to it.
- More than one user, roles, a cluster, a database server.
- TLS certificates. A reverse proxy does that.
- Messages in the format of a certain chat service. The webhook carries the entry, and what receives it can translate.
- Learning from what the owner marks. The counts of words would hold pieces of entries that were deleted.
- JSON as input. A script sends the same `FormData` as the form.

## Updates

The installer, Homebrew or the container image, from the table in [updates.md](https://github.com/umpty/handbook/blob/main/updates.md). One SQLite file holds everything, also the uploaded files. It records the version of its format. On start a newer program makes a copy, migrates and removes the copy, because it holds what is deleted later. When the migration fails, the copy stays and the message names it. An older program refuses a file that is newer than itself.

## Budgets

Measured by `make extra` on a Linux worker of GitHub, with the data on its disk. Every pull request that changes the program measures them again.

| Budget | Target | Measured by |
|---|---|---|
| Answer to an entry of 1 KB, 50 visitors at once, 99th percentile | under 100 ms | `make extra` |
| Entries of 1 KB stored per second, 50 visitors at once | at least 500 | `make extra` |
| Resident memory with 50,000 stored entries, under that load | under 150 MB | `make extra` |
| First page of the list with 50,000 stored entries, 99th percentile | under 100 ms | `make extra` |
| Start with 50,000 stored entries until ready | under 500 ms | `make extra` |
| Normal messages that are suspected, for each source | under 0.5 percent | `make spam` |

## Entry points

In [architecture.md](architecture.md#threats).

## Deviations

- **No OpenAPI document.** The interface for programs is an HTML form. The payload of the webhook is described in the README.
- **No idempotency key.** A form without scripts has none. The same content again from the same visitor counts as one entry for ten seconds, when his mail address or a file is in it. A page with a script can send one, `_once`.
- **No manual page and no metrics endpoint.** The help of each command is complete. One small server for one owner: the pages show what waits, what failed and what was refused.
- **Plain JavaScript in one file and HTML from the server**, no second stack. The script only shows times in the zone of the reader, copies text and ticks boxes, and every page works without it.
- **No rollback without a schema change.** The copy that is made before a migration is the way back, because one process owns the file and two versions never run side by side.

## Done

- A visitor who read that his message was sent finds it with the owner, after `kill -9` at any moment. A test kills the server again and again under load.
- With a full disk every entry is refused with 503 and given back, nothing that was stored is lost, and it goes on by itself when there is space.
- While `--min-free` keeps its part of the disk free, signing in and deleting still work. When something else fills the disk, the pages say so and nothing breaks.
- A mail server that is down shows on every page, and its mail arrives when it is back.
- The text of a deleted entry is in no file of the data directory, shown by a test that fails with a weaker setting of the database.
- No field of an entry can add a header or a recipient to a mail, run a formula in a spreadsheet, or run in the browser of the owner.
- No visitor is sent to a site that the owner did not name.
- The filter suspects fewer than one of 200 normal messages in each of the public sources.
- One visitor cannot use up a form, and a flood of one form does not stop another.
- Every page works in WebKit, Chromium and Firefox at 390, 1024 and 1440 px, light and dark, with the keyboard, with no finding of the accessibility check. The answers to visitors work without scripts.
- The container of the README starts with a read only file system and without rights, and keeps its data over an update.
