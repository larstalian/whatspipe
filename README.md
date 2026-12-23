# whatspipe

whatspipe turns a WhatsApp account into a stdin/stdout pipe for any program. It links to the
account as a linked device (as WhatsApp Web does), writes the text messages it gets from the
numbers you allow to stdout as JSON Lines, and sends the messages your program writes to its
stdin.

It does nothing else: no commands, no replies of its own, no bot logic. What to do with a
message is up to the program on the other end of the pipe.

It is built on [whatsmeow](https://github.com/tulir/whatsmeow).

## Caveats

Read these before you use it.

- **This is an unofficial WhatsApp client.** WhatsApp's terms of service don't allow
  unofficial clients, and WhatsApp can ban a number that uses one, without warning. Use a
  number dedicated to whatspipe, not your own.
- **The phone has to come online now and then.** A linked device keeps working while the
  phone is off, but WhatsApp unlinks it when the phone hasn't been online for about 14 days.
  `run` then says `{"type":"unlinked"}` and exits 3; run `whatspipe link` again.
- **The store folder holds the account's keys.** Anyone who can read it can read and send
  that account's messages. On Linux, macOS and other Unix systems whatspipe makes it private to
  your user (folder `0700`, its files `0600`); on Windows it sets no permissions, so put it
  somewhere only you can read. Keep it out of backups you share and don't copy it between
  machines.
- **The allowlist trusts numbers, and a number can change hands.** When an allowed number's
  WhatsApp identity changes, whatspipe stops trusting it until you say so: see
  [Identity changes](#identity-changes).
- WhatsApp shows the account as having received a message (the grey ticks) for every message,
  as any WhatsApp client does. The blue ticks (read) are only sent when your program asks for
  them.
- Messages sent while `run` wasn't running arrive when it next connects, with the time they
  were sent. Check `time` if your program shouldn't act on old messages.
- Only one `run` per store folder at a time: a second one connecting replaces the first,
  which exits.

## Install

```sh
go install github.com/larstalian/whatspipe@latest
```

It needs Go 1.26 or later and a C compiler (cgo, for SQLite).

## Use

```sh
whatspipe link                       # scan the QR code with the account's phone
whatspipe allow +4712345678          # who may message it, and be messaged through it
whatspipe run                        # the pipe
```

All commands take `--dir DIR` before the command: the folder for the device store and the
allowlist. The default is `$XDG_DATA_HOME/whatspipe`, or `~/.local/share/whatspipe`. It is created
if it doesn't exist; an existing folder must be empty or already whatspipe's (a folder of other
files is refused), and whatspipe only touches its own files in it.

| Command | What it does |
| --- | --- |
| `whatspipe link` | Prints a QR code in the terminal. On the phone: WhatsApp → Settings → Linked devices → Link a device, and scan it. Exits 0 once linked. |
| `whatspipe allow <number>` | Adds a number to the allowlist, or trusts a held number again. |
| `whatspipe disallow <number>` | Takes a number off the allowlist. |
| `whatspipe allowed` | Prints the allowlist, one number per line (nothing when it's empty). Held numbers are listed too, and named on stderr. |
| `whatspipe unlink` | Logs the device out of WhatsApp and deletes the device store (the allowlist stays). |
| `whatspipe run` | The pipe, described below. |

Numbers are in international (E.164) form with their country code: `+4712345678`. Spaces,
dashes, dots and brackets are dropped (`"+47 123 45 678"`), and a leading `00` counts as `+`.
A number without `+` or `00` in front is refused rather than guessed at.

**The allowlist decides everything.** Messages from numbers not on it are dropped, and whatspipe
refuses to send messages or read receipts to numbers not on it, so a bug in your program
can't message strangers. An empty allowlist means nobody. It is the file `allowlist.json` in
the store folder, read again on every message and every request, so `allow` and `disallow`
take effect while `run` is running. Changes to it are made under a lock (`allowlist.lock`, on
Unix and Windows), so `allow` and a running `run` can't undo each other's changes.

### Identity changes

A WhatsApp account has an identity key on each of its devices, and an account id of its own
(its LID). When an allowed number's key or account changes, the phone behind that number is no
longer the one you allowed, or at least not the same install: WhatsApp was reinstalled on it
(a new phone, a reset, or just deleting and installing the app again all do it), or the number
now belongs to someone else (a recycled number, a SIM swap, or someone who got the account's
registration code).

whatspipe can't tell those apart, so it holds the number: `run` writes

```json
{"type":"identity_changed","from":"+4712345678"}
```

and from then on drops that number's messages, refuses sends and read receipts to it, and
doesn't resend it earlier messages, as if it weren't on the allowlist. The hold is kept in
`allowlist.json`, so it survives a restart. Once you've made sure it's still the same person
(ask them, some other way than WhatsApp), lift it:

```sh
whatspipe allow +4712345678
```

Messages that number sent while it was held are not passed on later. If whatspipe can't save a
hold, it keeps it in memory and `run` exits 1, rather than carry on and forget it. A restart
forgets a hold kept only in memory, so a program that restarts `run` on its own should stop, or
`disallow` the number, when that happens.

What holds a number, each before the message that brought it is passed on:

- **WhatsApp's notice** that the number's identity changed.
- **A changed key on a device seen before**: one of the number's devices showing a key other
  than the one whatspipe stored for it.
- **Another account for the number**: whatspipe records the account (LID) each allowed number is
  first seen with, in `allowlist.json`. A message from that number by a different account holds
  it, whichever device or address it comes from. `whatspipe allow` forgets the recorded account,
  so the next one seen is recorded.

What doesn't:

- A new device of the same account, such as the contact linking WhatsApp on a computer: a
  new device has no key to compare with, and is trusted like the first message from anyone.
- A message whose sender's account WhatsApp didn't give and this device doesn't know: the
  account check needs it.
- Numbers not on the allowlist, which are dropped anyway. A number you add later is trusted as
  it is then.
- One message can still get out. If whatspipe first meets a new key while sending (the new phone
  asking again for a message whatspipe sent earlier, one the old phone never got), that message
  goes to the new phone before the hold starts. WhatsApp's notice usually comes first.

## The protocol

`whatspipe run` speaks JSON Lines: one JSON object per line, each with a `type`.

- **stdout** carries only these lines, each written whole and flushed as it happens.
- **stderr** carries logs, for people.
- **stdin** carries your program's requests, handled one at a time, in order.

Fields may be added to any line in later versions; ignore the ones you don't know.

### stdout

Once connected and logged in:

```json
{"type":"ready","me":"+4787654321"}
```

`me` is the linked account's number. `ready` comes once. After that, when the connection
drops and comes back (whatspipe reconnects by itself):

```json
{"type":"disconnected"}
{"type":"connected"}
```

`disconnected` can also come before `ready`, when WhatsApp can't be reached at the start.

A message:

```json
{"type":"message","id":"3EB0C431C26A1916E4A5","from":"+4712345678","text":"hello","time":"2026-12-22T13:30:00Z"}
```

- `id` is WhatsApp's message id; `from` is the sender's number; `time` is when it was sent,
  RFC 3339 in UTC.
- Only text is passed on: plain and extended text (with a link preview or a quote), and the
  captions of images, videos and documents. A caption's line also has `"media":"image"`,
  `"video"` or `"document"`; the media itself is not passed on.
- Only from numbers on the allowlist, and only in one-to-one chats. Group messages,
  broadcasts, status updates, channels, edits, reactions, voice messages, stickers, messages
  this account sent from its other devices, and messages from senders whose number WhatsApp
  hasn't told this device are all dropped: nothing on stdout, and no read receipt.

When an allowed number's identity changes (see [Identity changes](#identity-changes)):

```json
{"type":"identity_changed","from":"+4712345678"}
```

If WhatsApp unlinks the device (logged out on the phone, the phone offline for too long, the
number banned (406) or the account locked (403)):

```json
{"type":"unlinked"}
```

and `run` exits 3. WhatsApp has then ended the link and whatspipe has deleted the device store's
keys; `whatspipe link` makes a new one.

### stdin

Send a message:

```json
{"type":"send","to":"+4712345678","text":"hi there","ref":"42"}
```

`ref` is yours, any string; it comes back on the answer, which is one of:

```json
{"type":"sent","ref":"42","id":"3EB0A9F5B7D3E2C1"}
{"type":"error","ref":"42","message":"+4711111111 isn't on the allowlist"}
```

Sending fails, with an `error`, when `to` isn't a number, isn't on the allowlist (or is held), `text` is
empty, or WhatsApp doesn't take it (for one, while disconnected; nothing is queued or retried,
that's up to you). A send waits up to 30 seconds for WhatsApp.

Mark a message read (the blue ticks):

```json
{"type":"read","id":"3EB0C431C26A1916E4A5","from":"+4712345678"}
```

Use the `id` and `from` of a `message` line. This is best effort: nothing comes back when it
works, and a failure from WhatsApp is only logged on stderr. A `read` without an `id`, with a
`from` that isn't a number, or with a `from` that isn't allowed (or is held) gets an `error`
line (with your `ref`, if you gave one).

A line that isn't JSON, or has an unknown `type`, gets an error and whatspipe carries on:

```json
{"type":"error","message":"bad JSON: invalid character 'o' in literal null (expecting 'u')"}
```

Blank lines are ignored. Lines over 1 MiB are refused with an error.

When stdin ends (EOF), whatspipe finishes the requests before it, disconnects, and exits 0.

### Exit codes of `run`

| Code | Why |
| --- | --- |
| 0 | stdin ended, or SIGINT/SIGTERM |
| 1 | an error (on stderr), such as another client taking over the link, a temporary ban, WhatsApp refusing the connection for a reason whatspipe doesn't know, or WhatsApp saying this client is too old |
| 2 | not linked: run `whatspipe link` |
| 3 | WhatsApp unlinked the device (after `{"type":"unlinked"}`): logged out, the phone offline too long, a ban (406) or a locked account (403). The device store's keys are deleted. |

### Example

```sh
$ whatspipe run
{"type":"ready","me":"+4787654321"}
{"type":"message","id":"3EB0C431C26A1916E4A5","from":"+4712345678","text":"ping","time":"2026-12-22T13:30:00Z"}
{"type":"read","id":"3EB0C431C26A1916E4A5","from":"+4712345678"}
{"type":"send","to":"+4712345678","text":"pong","ref":"1"}
{"type":"sent","ref":"1","id":"3EB0A9F5B7D3E2C1"}
```

(The `read` and `send` lines are typed on stdin.) A program would start `whatspipe run` as a
child process, read its stdout line by line and write requests to its stdin.

## License

GPL-3.0 (see [LICENSE](LICENSE)), because whatspipe links
[go.mau.fi/libsignal](https://github.com/tulir/libsignal), which is GPL-3.0.
[whatsmeow](https://github.com/tulir/whatsmeow) is MPL-2.0; go-sqlite3 and qrterminal are MIT.
