<img src=".github/logo.svg" width="72" height="72" alt="">

# formbox

Self hosted endpoint for the forms of static sites that stores every entry, sends it on and gives it back when it cannot.

Not released yet.

## Install and update

As a container, with this `compose.yaml`:

```yaml
services:
  formbox:
    image: ghcr.io/umpty/formbox:latest
    ports:
      - "127.0.0.1:8080:8080"
    environment:
      FORMBOX_URL: ${FORMBOX_URL:-http://127.0.0.1:8080}
      FORMBOX_SMTP: ${FORMBOX_SMTP:-}
      FORMBOX_SMTP_USER: ${FORMBOX_SMTP_USER:-}
      FORMBOX_SMTP_PASSWORD: ${FORMBOX_SMTP_PASSWORD:-}
      FORMBOX_MAIL_FROM: ${FORMBOX_MAIL_FROM:-}
    volumes:
      - data:/home/nonroot
    read_only: true
    cap_drop: [ALL]
    security_opt: [no-new-privileges:true]
    restart: unless-stopped
    healthcheck:
      test: [CMD, /usr/local/bin/formbox, health]
      interval: 30s
      start_interval: 1s
      start_period: 30s
volumes:
  data:
```

```sh
docker compose up --detach
docker compose logs
docker compose pull && docker compose up --detach
```

The last line updates it.

As one binary for Linux and macOS:

```sh
curl -fsSL https://raw.githubusercontent.com/umpty/install/main/install.sh | sh -s -- formbox
```

For Windows:

```powershell
& ([scriptblock]::Create((irm https://raw.githubusercontent.com/umpty/install/main/install.ps1))) -Name formbox
```

Run the same command again to update. With Homebrew: `brew install umpty/tap/formbox` and `brew upgrade`.

## Usage

```sh
formbox serve
```

```
Choose a password at http://127.0.0.1:8080/setup
Setup code: M6TXU6WWOR5I
```

Open the address, make a form, and copy the HTML from its page to your site. It is a plain form, and it works without scripts:

```html
<form action="http://127.0.0.1:8080/f/uqrsooea2psie6nvaldmecex2l" method="post" accept-charset="utf-8">
  <p><label for="name">Name</label> <input id="name" name="name" autocomplete="name" required></p>
  <p><label for="email">Email</label> <input id="email" name="email" type="email" autocomplete="email" required></p>
  <p><label for="message">Message</label> <textarea id="message" name="message" rows="6" required></textarea></p>
  <p hidden><label>Leave empty <input name="_website" autocomplete="off" tabindex="-1"></label></p>
  <p><button>Send</button></p>
</form>
```

Change the fields as you like. Every field is stored under its name, in the order of the form. Keep the hidden one: people do not see it, and programs fill it in.

### On the internet

Put a reverse proxy with a certificate in front, and tell formbox its public address and your mail server:

```sh
export FORMBOX_SMTP_PASSWORD_FILE=/etc/formbox/password
formbox serve --url https://forms.example.com --smtp mail.example.com:587 --smtp-user forms --mail-from forms@example.com
```

```
forms.example.com {
	reverse_proxy 127.0.0.1:8080
}
```

That is a complete Caddyfile. For nginx, inside the `server` block:

```nginx
location / {
	proxy_pass http://127.0.0.1:8080;
	proxy_http_version 1.1;
	proxy_set_header Connection "";
	proxy_set_header Host $host;
	proxy_set_header X-Forwarded-For $remote_addr;
	client_max_body_size 12m;
}
```

The line with `X-Forwarded-For` matters: formbox limits how much one visitor can send, and takes the last address there when the connection comes from this machine or a private network. Without the line a visitor could write any address there. When the public address has a port, write `$host:$server_port`.

`Send` on the settings page tries the mail server while you wait.

### What the visitor sees

After sending, the visitor goes to the page that you set for the form, or to a page of formbox that thanks him in Dutch, English, French, German, Italian, Polish, Portuguese or Spanish, as his browser asks for.

When an entry cannot be stored, because it is too large, the disk is full or too much comes in at once, the visitor gets a page with what he wrote and a button to send it again. Files have to be chosen again.

These fields are for formbox and not stored:

| Field | |
|---|---|
| `_next` | Where to go after sending, for this page only. An address on one of the sites of the form, or a path such as `/thanks` |
| `_lang` | The language of the answer, such as `nl` |
| `_once` | A value that is new each time the page opens. A second click with the same one is no second entry |

An address elsewhere in `_next` is ignored, so that nobody can use your server to send people somewhere.

A script can send the same form with `fetch`, and gets JSON:

```js
const answer = await fetch(form.action, { method: "POST", body: new FormData(form), headers: { Accept: "application/json" } });
```

The answer is `{"ok":true}`, or a [problem](https://www.rfc-editor.org/rfc/rfc9457) with `status` and a `title` for the visitor. When your site has a Content Security Policy, its `form-action` needs the address of formbox, and that of the page after sending.

### Mail and webhooks

Each address in the settings of the form gets a mail of its own in plain text, with a link to the entry. When a field named `email` holds a mail address, a reply goes there.

A mail that the server does not take is tried 11 times over about three days. As long as something does not arrive, every page says so, with the last error and a button to try again now, and also when the mail server has not answered for five seconds. What a mail server accepts and loses later, formbox cannot know.

- After 30 mails about a form in an hour, the next entries come in one summary an hour.
- Visitors never get mail. Otherwise anybody could make your server send mail to any address.

A webhook gets a `POST` with this JSON, and is tried as often as a mail. Any status from 200 to 299 is a success:

```json
{
  "id": "pak27k3qf4syuyln26ybskcsvz",
  "form": "5ml6r2hrkyule4yffx72d554nf",
  "form_name": "Contact",
  "received_at": "2026-12-26T21:20:31.088Z",
  "times": 1,
  "url": "https://forms.example.com/entries/pak27k3qf4syuyln26ybskcsvz",
  "fields": [{ "name": "name", "value": "Ann" }],
  "files": [{ "field": "cv", "name": "cv.pdf", "type": "application/pdf", "size": 51200, "url": "https://forms.example.com/entries/pak27k3qf4syuyln26ybskcsvz/files/1" }]
}
```

It is signed as [Standard Webhooks](https://www.standardwebhooks.com) says, with the headers `webhook-id`, `webhook-timestamp` and `webhook-signature`. The page of the form makes a new secret and shows it once. Addresses in internal networks are refused unless the form allows them, and redirects are not followed.

### Spam

What looks like spam is stored on a list of its own, with the reasons, and nothing is thrown away. No mail goes out for each of these entries, but a mail once a day says how many there are. `No spam` moves one to the others and sends it.

An entry is suspected when the hidden field is filled in, when it comes from a site that is not in the settings of the form, when it has a word of your list, when somebody sends many while the form gets more than usual, or when its text and its headers have enough of what spam has. Nobody else is asked, and the visitor has nothing to solve.

On public collections of messages the filter found between 42 and 73 percent of the spam by the text alone, and suspected 33 of 18,136 normal messages, and none of 7,812 questions in 12 languages. Words that read like advertising can be enough, so now and then an honest entry is on that list. An offer in the words of a customer, such as one for search engines without a link, gets through. It knows advertising in English and Russian, and little in other languages. [How it works and how it was measured](docs/spam.md).

### What is kept

- Entries stay as long as you set for the form, 90 days unless you change it. The age is measured by the time that passes and not by the clock, so a clock that is set wrong deletes nothing. While the server is switched off, at most one day counts, and that is taken back when the clock turns out to have been wrong.
- An entry that reaches its age before it was sent or marked as done is counted on the page of its form and named in the log.
- When you delete an entry, or its time is over, its text is overwritten in the database and gone from its journal. Backups and mail that was sent still have it, and so may the disk below, as with any file.
- The network address of a visitor is not stored, not even in the log, unless you tick it for a form. To limit how much one visitor sends, it is held in memory for a while. The networks that you sign in from are stored for 90 days, so that nobody who guesses passwords keeps you out.
- A second click is one entry that says how often it was sent, in the list and in both exports. A webhook goes out at once, so its `times` is the count at that moment. A second click is when the same visitor sends exactly the same within ten seconds, with his mail address or a file in it, or within an hour with the same value in `_once`. Everything else is an entry of its own, so two people who give the same answer in a poll are two.
- A form takes files when you tick it. The whole entry with its files is in the database, so one backup has everything.
- What was refused is counted on the page of the form, with the reason. [The table of shares](docs/architecture.md#shares) has every limit.

`Export as CSV` and `Export as JSON` are below a list that shows one form. In the CSV a quote is in front of every value that a spreadsheet would take for a formula, also in front of a telephone number such as `+31 20 1234567`. The first 200 names of fields have a column each, and the rest share one. The JSON has the values as they are, one entry per line, like a webhook.

### When the storage fills up

One form takes half of the storage at most, and a quarter of the storage is reserved in equal parts for all forms, so that nobody who floods one form stops the others. What has files stops a little before what has none. You are told when a fifth is left, or when the largest files no longer fit.

One network address can store as much in a day as ten of the largest entries, which is 108 MB with the defaults. With a `--max-storage` below 3.4G it is less: a 32nd of it, but at least one of the largest entries. Whoever has used it up gets his text back, and reads in how many hours and minutes there is room again. When you delete his entries, he has their room back at once. A school or a company behind one address may need more than that: `--visitor-storage` sets it.

## Configuration

Every option of `formbox serve` is also a variable. An option wins.

| Variable | Option | Default | |
|---|---|---|---|
| `FORMBOX_LISTEN` | `--listen` | `127.0.0.1:8080` | Address and port. The container listens on `:8080` |
| `FORMBOX_URL` | `--url` | `http://127.0.0.1:8080` | Public address. The pages answer only under this name |
| `FORMBOX_DATA` | `--data` | `~/.local/share/formbox` | Directory of the data. On macOS `~/Library/Application Support/formbox`, on Windows `%LOCALAPPDATA%\formbox` |
| `FORMBOX_SMTP` | `--smtp` | | Mail server, with its port |
| `FORMBOX_SMTP_SECURITY` | `--smtp-security` | `tls` on port 465, otherwise `starttls` | `starttls` refuses a server that does not offer it. `none` sends in the open |
| `FORMBOX_SMTP_USER` | `--smtp-user` | | Name to sign in with |
| `FORMBOX_SMTP_PASSWORD` | | | Password to sign in with |
| `FORMBOX_SMTP_PASSWORD_FILE` | | | File that holds the password, instead |
| `FORMBOX_MAIL_FROM` | `--mail-from` | | Address that mail comes from |
| `FORMBOX_RATE` | `--rate` | `10` | Entries per minute for each form in the long run, six minutes of it at once. What comes beyond that is suspected, but never the first three entries of a visitor in an hour |
| `FORMBOX_MAX_UPLOAD` | `--max-upload` | `10M` | Largest size of all files of an entry, up to 100M. With 10M a crowd of uploads took the program to 250 MB of memory, and with 100M to 850 MB |
| `FORMBOX_MAX_STORAGE` | `--max-storage` | `10G` | Refuse entries when the data is this large, 0 for no limit |
| `FORMBOX_VISITOR_STORAGE` | `--visitor-storage` | [see above](#when-the-storage-fills-up) | What one network address can store in a day, 0 for no limit. At least one of the largest entries always fits. An IPv6 network of 64 bits is one address |
| `FORMBOX_MIN_FREE` | `--min-free` | `256M` | Refuse entries when the disk has less free than this. The rest is what deleting needs, which on a full disk fails and says so |
| `FORMBOX_INSECURE_HTTP` | `--insecure-http` | `false` | Allow a public address without https |

### Backup and password

Both work while the server runs:

```sh
formbox backup /srv/backup/formbox.db
formbox password
```

`formbox password` ends every session. With another data directory than the usual one, both need `--data` or `FORMBOX_DATA`.

In the container the variable is set, and the file system is read only, so the backup goes through the standard output:

```sh
(umask 077 && docker compose exec -T formbox /usr/local/bin/formbox backup - > formbox.db)
docker compose exec formbox /usr/local/bin/formbox password
```

A backup holds everything, also the signing secrets. `umask 077` keeps the file from other users of the machine. Check the exit code: when it is not 0, the backup is not complete.

To restore, stop the server, remove `formbox.db`, `formbox.db-wal` and `formbox.db-shm` from the data directory, and put the backup there as `formbox.db`. The user that runs the server has to own it. In the container:

```sh
docker compose stop
docker run --rm --interactive --user 65532 --volumes-from "$(docker compose ps --all --quiet formbox)" busybox \
	sh -c 'cd /home/nonroot && rm -f formbox.db formbox.db-wal formbox.db-shm && umask 077 && cat > formbox.db' < formbox.db
docker compose start
```

`formbox help <command>` describes every option and the exit codes. `formbox completion <shell>` prints a completion script.

`/healthz` says that the server runs, `/readyz` that it can store entries. When the storage, or the part of it for one form, is nearly full, `/readyz` still answers 200 and says so after `ok`. So does every page, and once a day a mail.

## Development

```sh
make check
```

See [CONTRIBUTING.md](CONTRIBUTING.md).

## License

[MIT](LICENSE)
