# Architecture

## Context

One process, one SQLite file. It talks to:

- Visitors of static sites, over HTTP, usually through a reverse proxy that does TLS. Their browser posts a plain HTML form.
- The owner, with a browser, behind a password.
- A mail server, by SMTP, and webhooks, by HTTP.

## Components

| Component | Responsible for | May depend on |
|---|---|---|
| `internal/form` | Taking the body of a request apart into fields and files, in their order | |
| `internal/spam` | Saying why an entry looks like spam | `form` |
| `internal/learn` | Making the table of words, and measuring the filter. Not in the program | `spam` |
| `internal/visible` | Showing text of strangers without letters that deceive | |
| `internal/visitor` | Telling who asks, behind a proxy or not | |
| `internal/share` | Dividing memory and places among bodies on their way | |
| `internal/door` | Limiting connections | |
| `internal/guard` | Deciding which addresses may be connected to | |
| `internal/store` | The file: schema, migrations, every query, the queue, retention, erasing | `form` and `spam` for their types |
| `internal/post` | Taking an entry: limits, storing, the answer to the visitor | `store`, `form`, `spam`, `share`, `door`, `visitor` |
| `internal/mail` | Writing a mail and handing it to a server | |
| `internal/send` | Emptying the queue: mail, webhooks, retries | `store`, `mail`, `guard`, `visible` |
| `internal/web` | Sign in, the pages, exports | `store`, `send` for the payload, `mail`, `visible` |
| `internal/server` | Settings, wiring, start and stop | all of them |
| `cmd/formbox` | Arguments and exit codes | `server`, `store`, `web` |

## Concurrency

Goroutines with an owner that waits for them, and one writer to the file.

- Every write to SQLite goes through one connection. Entries that arrive together are stored in one transaction, and each is answered after the commit.
- Reads use other connections and never wait for the writer.
- One goroutine sends mail and one calls webhooks. Each starts at most one attempt at a time for a form, four mails and eight webhooks in all.
- One goroutine keeps the time, deletes what is too old and plans summaries, every minute.

## Data

Everything is in `formbox.db` in the data directory, which only its owner can read. `PRAGMA user_version` is the version of the format.

| Table | Holds |
|---|---|
| `forms` | Name, key of the address, sites, recipients, webhook and its secret, retention |
| `entries` | One row per entry: fields as JSON in their order, the same text folded for the search, the reasons for a suspicion, a hash of the content to recognize a second copy |
| `files` | Uploaded files with their content |
| `deliveries` | One row per entry and recipient: state, attempts, last error. A row without an entry is a summary |
| `refusals` | How many entries a form refused, by reason |
| `holdings` | How many entries a form holds and how much room they take. Triggers keep it |
| `clock` | How long the data is in use, and the time on the wall at the latest look |
| `account`, `sessions` | Hash of the password, hashes of session identifiers |

A migration runs in one transaction, after a copy of the file was made next to it. The copy is removed when the migration is done, because it would keep what is deleted later. A file with a newer format is refused and left as it is.

Durability: write ahead log with `synchronous=FULL`, on macOS with `fullfsync`, so a commit returns when the disk has it. A second server on the same directory refuses to start.

## Flows

### An entry arrives

1. The key in the path is looked up. Unknown: 404, and nothing is kept.
2. The visitor gets one of his places at this form, and the body takes a place and memory from the share of the form while it arrives.
3. The body is taken apart. The fields that start with `_next`, `_lang` and `_website` are taken out.
4. The visitor pays from his own rate, then the form from its own. An entry beyond the usual rate of a form is suspected, and one far beyond it refused.
5. The filter gives the reasons for a suspicion.
6. Entry, files and deliveries are written in one transaction, if the storage has room for them. The same content within ten minutes only adds to the count of the first copy.
7. After the commit the visitor is sent on to the page of the owner or to a page that thanks him, so that a reload does not send the form again. Any fault before that answers with the text that he wrote, in a form that sends it again.

### A mail

1. A delivery that is due is taken, one for each form at a time.
2. The entry is read now, so that one that was deleted or marked as spam is not sent.
3. The mail is written: every header is made here, and what a visitor wrote is in the body, or in the subject as one encoded line. `Reply-To` is set when a field for mail addresses holds nothing but one plain address.
4. An error plans the next attempt: 11 in all, over about three days. Then it is given up, and stays on the pages until the owner tries again or deletes the entry.

A process that dies between the answer of the mail server and the note of it sends that mail again after the start. Its `Message-ID` is the same, and so is the `webhook-id` of a webhook.

After 30 mails about a form in an hour the next entries come in one summary an hour. Suspected entries are in a summary once a day.

### Deleting

`secure_delete` overwrites what a deleted row took in the file with zeros. The journal still has the pages as they were, so after every deletion it is written back and cut to nothing. A program that reads at that moment can be in the way, and then the cleaning of the next minute does it, and the first one after a start. Entries are deleted in portions of at most 16 MB, so that the journal does not need as much room as everything together. What is out of reach: copies that a file system or a disk made of the blocks, backups, and mail that was sent.

## Time

Clocks are set, jump and go back. So the age of an entry is not the difference of two times on the wall. The server counts how long the data is in use, in `clock`, and every entry notes that count. Between two runs at most one day is added. A clock that jumps ahead deletes nothing, and data that was switched off for long stays longer.

The next attempt of a delivery is a time on the wall. When the clock goes back, by more than a minute, all of them go back with it. One that is more than 24 hours away was planned by a clock that was wrong, and becomes due.

## Threats

| Asset | Entry point | Trust boundary | Threat | Defence |
|---|---|---|---|---|
| Entries | Any fault of process, disk or power | | A visitor read that his message was sent, and it is gone | Answer after the commit, one writer, tests that kill the process and fill the disk |
| Entries | The filter | | A message is held back and nobody knows | It is stored, listed with the reason and named in a mail |
| Disk and memory | `/f/<key>` | Internet | Floods, large and many files, slow senders | Limits on size, rate, storage, memory, connections and time, with a [share](#shares) for each form and visitor. formbox leaves a part of the disk free, which deleting needs |
| The mailbox of the owner | Everything in an entry | Internet to mail | More headers, more recipients, text that looks like another field, a flood of mail | Headers are made of checked values, and nothing of a visitor is one by itself. Values are indented below their names. Plain text only. Summaries after 30 mails in an hour |
| Other people | The mail server | Internet to mail | The server sends mail to an address that a visitor chose | It never does. Recipients are in the settings of the form |
| The browser of the owner | Everything in an entry | Internet to browser | Text that runs as HTML or script, or that deceives the eye | Pages come from templates that escape. No inline script, `default-src 'none'`. Files are downloads with a neutral type. Control and direction characters are shown as escapes |
| The spreadsheet of the owner | The export | Internet to desktop | A value that is a formula | A quote in front of everything that a spreadsheet would run |
| Visitors | `_next`, the answer | Internet | A link that starts at this server and ends somewhere else, or an answer that runs what was sent | Only to sites in the settings of the form. The answers have no scripts, and what they show is escaped. The names of sites are checked before they go into a header |
| The internal network | The address of a webhook, its DNS, its answers | Owner to network | A webhook that points to, resolves to or redirects to an internal address | The check is on the address of the socket, after resolution, for every attempt. Redirects are not followed, no proxy of the environment is used. Internal addresses need a switch, and link local and metadata addresses stay refused with it |
| The pages | HTTP | Internet | Guessing the password, foreign sites that post forms, foreign names that point here | Argon2id, limit on attempts for each visitor, sessions on the server, cookies that scripts cannot read, check of the origin, only the configured host name is served |
| Secrets | Pages, logs | | The password of the mail server or a signing secret is seen | The password is only read from the environment or a file. A signing secret is shown once. Logs hold no text of entries, no secrets and no addresses of visitors |
| The privacy of visitors | The files, the logs | | Addresses and old entries that nobody needs | No address is stored unless the form asks for it. Rates are kept in memory only. Retention for each form, and deleting that reaches the files |

Out of scope: an attacker who can read the files of the user that runs the server; a program that fills in a form like a person, from many addresses, with text that looks normal; and a sender on this side of the reverse proxy, who can lie about his address.

## Shares

Nobody knows who fills in a form, so every visitor is a stranger. Nothing that is shared is taken by a request before it is known which form it belongs to, and what one form or one visitor can take leaves room for others.

| Shared | All of it | What one form can take | What one visitor can take | What is kept apart |
|---|---|---|---|---|
| Connections | 2000 | 500, one for each body | 4 for each form, and any that nobody needs: when all are taken, the one goes that nobody has claimed for the longest time, after a second | 250 for signed-in browsers |
| Heads of requests | 16 KB for each connection, 10 seconds | | | |
| Places for bodies | 1000 | 500. When they are taken, the slowest body older than a second goes | 4 for each form | The other half |
| Memory for bodies | 128 MB, or four of the largest | A half, by the same rule. It is taken as the body arrives | | The other half |
| Time for a body | | | 10 seconds, and one more for each 32 KB that came, up to 60 | |
| Size of an entry | 256 KB of text, 200 fields, 20 files, `--max-upload` for all files | | | |
| What comes after an entry got too large | | | 256 MB, in its place and at the same speed. It is thrown away, but some browsers show no answer before they have sent everything | |
| Rate | | `--rate` a minute, six minutes of it at once. Up to ten times as much is stored as suspected | 10 at once, then one every 10 seconds, for each form | What a form gets is its own |
| Storage | `--max-storage` | A half. An eighth for what is suspected | What the rates let through | An eighth for suspected entries of others: all of them get a quarter |
| Free space between two looks at the disk, a second | A half of what is free above `--min-free`, because the journal needs as much again | What is stored counts, what is refused does not | | |
| Writing to the disk | One writer | As much as the rates let through, and refusals as one row for each reason every five seconds | | |
| Mail | 4 on their way | One at a time, 30 an hour, then summaries | | |
| Webhooks | 8 on their way, 15 seconds each | One at a time | | |
| Places for visitors of the pages without a session | 250 | | All of them, for 10 seconds. The slowest goes | |
| Checking a password | One at a time | | 10 tries a minute. An IPv6 network of 64 bits is one visitor | A turn and tries for the signed-in |

A visitor is told apart by his address. Behind a proxy that is the last address in `X-Forwarded-For`. When the proxy sends none, all visitors look like one: then the limits for one visitor are off, those of the form stay, and the settings page says so.

What stays with strangers: many addresses together can use up the rate of one form. Its honest visitors are then on the list of suspected entries, or get their text back. And somebody who opens thousands of new connections each second, from many machines, needs a proxy or a firewall in front.

## Constraints

Linux, macOS and Windows, on x86-64 and ARM64. The budgets are in [brief.md](brief.md#budgets), measured on a Linux worker of GitHub. Thirty visitors who send 9 MB of files each at the same moment took it to 340 MB of memory.

## Design tokens

`internal/web/static/tokens.css`.
