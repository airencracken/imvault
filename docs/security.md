# Security

What Imvault protects, and what it leaves to you. Read
[What is not defended against](#what-is-not-defended-against) first.

## Credentials are stored as digests

| Credential | Stored as |
| --- | --- |
| Passwords | bcrypt |
| Session tokens | SHA-256 digest of a 256-bit random token |
| API keys | SHA-256 digest, found by a public prefix |
| Album share links | SHA-256 digest, found by a public prefix |
| Password reset and email confirmation tokens | SHA-256 digest |
| Recovery codes | SHA-256 digest |
| **TOTP secrets** | **AES-GCM encrypted** |

Imvault must read a TOTP secret back to check a code, so it encrypts the secret
with a key in `secret.key` beside the database. A stolen database alone yields
no usable second factors. Back up the key with the database; without it, every
account with two-factor needs a recovery code or an administrator. Set
`IMVAULT_SECRET_KEY` to supply the key from your own secret store. See
[Operations](operations.md).

Account exports never include password hashes, TOTP secrets or API keys.

## API key permissions

Each API key holds one or more permissions, chosen when it is created:

| Permission | Scope | Allows |
| --- | --- | --- |
| Read | `read` | Every API read, fetching your thumbnails and downloads with the key, and searching the albums you can see |
| Upload | `upload` | `POST /api/v1/upload` only |
| Change | `write` | Every API call that changes or removes data |

- **Every API route names its permission.** Routes are registered on a router
  from Comfylib's `apiscope` package that will not accept a route without one,
  and answers 404 or 405 for any API path not registered on it. A route-table
  test sends every route a key holding every other permission and checks it is
  refused.
- **Refusals follow RFC 6750.** No key, or a key that is unknown, revoked,
  expired, malformed or sent twice, gets `401` with a `Bearer` challenge
  (`error="invalid_token"` when a key was sent). A valid key without the
  route's permission gets `403` with `error="insufficient_scope"` and the scope
  it needed. Responses never echo the key.
- **A key without Read cannot download.** An upload-only key does not
  authenticate `/f/{id}/raw`, `/thumb` or `/preview`; those are served only as
  they would be to anybody.
- **Stored permissions fail closed.** A key whose stored permissions name
  anything this release does not know is treated as invalid. The database also
  refuses a malformed permission list.
- **Keys issued before permissions existed keep all three**, so upgrading
  breaks nothing. Revoke and reissue them with less if they do not need it.
- **Creating a key asks for the current password.** A key outlives the session
  that made it, so a session left open is not enough to make one. An account
  with no password confirms with its sign-in provider instead. Wrong passwords
  share the sign-in rate limit.
- **Connecting Overlook follows the same rule.** The approval page asks for the
  password, or a provider confirmation, on the same rate limit. The key can only
  read, and goes from server to server, never through the browser. An approval
  works once, for two minutes, and only for the address you allowed. Anything
  that revokes the account's keys, such as a reset or disabling it, also ends an
  approval still waiting.
- **Plain HTTP to Overlook is off.** `IMVAULT_HOME_HTTP` allows it at
  private IP addresses, and at names and ranges it lists, where others on the network could read passwords
  and keys. The approval page then says the connection is not encrypted.
- **Resets revoke keys.** A reset link, whether the member asked for it or an
  administrator issued it, and `imvault set-password` revoke every key the
  account holds in the same transaction that changes the password and ends its
  sessions, so a failure changes none of them. Disabling an account revokes
  its keys too. A member's own password change keeps them.
- **Resets revoke share links.** The same transaction revokes every working
  album share link the account made, since whoever had the account before the
  reset may have published albums. A member's own password change keeps them.
- `GET /api/v1/me` reports a key's scopes, so a client that only reads, such as
  an Overlook widget, can refuse a key that could do more.

## Two-factor authentication

- **Codes cannot be replayed.** A code seen over a shoulder is useless for the
  rest of its window.
- **Removing two-factor takes both factors.** Turning it off, or reissuing
  recovery codes, asks for the password and a current code.
- **The code prompt lasts five minutes.** A correct password starts it, and a
  mistyped code can be retried within that time.
- **Every way in asks for the code.** Password resets and provider sign-ins
  reach the same prompt before a session starts.
- **Turning two-factor on signs out other sessions.**
- **Only administrators can clear a second factor**, from `/admin/users`.

A password change revokes older sessions, reset links and pending sign-ins. A
reset also revokes API keys and album share links.

## Cross-site request forgery

Every request that changes something and uses a cookie must carry a CSRF token,
in the `X-CSRF-Token` header (htmx sends it) or a `csrf_token` form field. In a
multipart form, the token must be the first field; Imvault reads no upload
without it. Signed-in tokens are tied to the session. Signed-out forms, such as
sign-in, use a double-submit cookie.

`/api/v1/...` endpoints are exempt. They accept only bearer keys, which a
browser never attaches on its own.

Status messages after a redirect ("Album saved.") are signed, so a crafted link
cannot put words in the site's mouth.

## Cookies and headers

Cookies are `HttpOnly` and `SameSite=Lax`. They are `Secure` when
`IMVAULT_SECURE_COOKIES` is set, or when a proxy listed in
`IMVAULT_TRUSTED_PROXIES` reports `X-Forwarded-Proto: https`. Turn this on
behind TLS.

Secure session and CSRF cookies use the `__Host-` prefix
(`__Host-imvault_session`, `__Host-imvault_csrf`), so a sibling subdomain or a
plain-HTTP page cannot set them. Over plain HTTP, as in local development, they
use bare names, and HTTPS requests ignore bare names.

Every response sends `X-Content-Type-Options: nosniff`, `X-Frame-Options: DENY`,
`Content-Security-Policy: frame-ancestors 'none'` and
`Referrer-Policy: same-origin`. Uploads are served as the type Imvault checked,
and no other site can frame a page.

Links in email use `IMVAULT_BASE_URL`, never the request's `Host` header.

## Who can see what

| Level | Who can see it |
| --- | --- |
| **Public** | Anybody, signed in or not |
| **Members** | Any signed-in account |
| **Private** | The owner, administrators and moderators |

Listings and file downloads use the same check. Anonymous uploads are always
public and expire after the retention window. Non-public files are sent with
`Cache-Control: private`, so shared caches do not keep them.

An album's `access` setting decides who can add files to it. Contributors can
add and remove only their own uploads. Only the album owner or an administrator
can remove someone else's file from an album.

Missing files, other people's private files and unknown IDs all return the same
`404`, in the web pages and the API. Tags appear only for files you can see.

### Album share links

A share link lets somebody without an account see one album until the link
expires. Every link expires, after at most a year, and the album's owner or an
administrator can revoke it at any time. A link shows only files that belong to
the account that made it, plus files that are public anyway, so a contributor's
members-only or private photo never reaches a stranger. Trashed and expired
files are never shown.

Links are Comfylib's share links (`sharelink`): codes look like
`shr_<12 base36>_<32 base36>`, about 165 bits of randomness in the secret
alone. Imvault stores the 12-character prefix in the clear, to find the row and
to tell links apart, and only the SHA-256 digest of the whole code, which is
compared in constant time. A code of the wrong shape, length or prefix,
another app's included, is refused before the database is asked.

A link stops working when it expires or is revoked, when its album is deleted,
when the account that made it is disabled or deleted, when that account can no
longer administer the album, or while an administrator has turned share links
off for the instance. Every one of those, and every malformed or guessed code,
returns the same `404` page, byte for byte. Disabling an account revokes its
working links in the same transaction; deleting it deletes them.

Files reached through a link always have camera details and location removed,
whatever the file's own setting. Every response under `/s/` is sent with
`Cache-Control: no-store`, `Referrer-Policy: no-referrer`,
`X-Robots-Tag: noindex, nofollow`, `X-Content-Type-Options: nosniff` and
Comfylib's share link Content Security Policy, which starts from
`default-src 'none'` and allows this origin's stylesheets, images and media.
The album page runs no script and carries no navigation, account menu or form
token, and its addresses are relative to `/s/<code>/`, so the page itself never
repeats the code. Two other guest pages run one script each: the slideshow adds
`script-src 'self'`, `connect-src 'self'` and `form-action 'self'`, and the
full-screen viewer at `/s/<code>/view` adds the first two. A link grants
nothing outside `/s/`: the signed-in album and file pages still need an
account.

A link lets its guests download the whole album as a zip only if whoever made
it ticked the option, which is off by default and for every link made before it
existed. The slideshow and the zip go through the same rules as the link's
pages: the same files, the copies without metadata, the same headers.

### Photo search

A search by what photos show, and **More like this**, choose among the files a
member may already see, with the same rule as every other list, and check it
again on each visit. A photo that turns private, moves to Trash or expires is
gone from results at once. Guests and share links have neither.

What was learned from a photo is stored with its content in the database: 512
numbers of one byte, and boxes around faces. The numbers could be compared with
those of another photo, so treat database copies with the same care as the
photos. Nothing that identifies a face is worked out or stored.

### Full-screen viewer

The viewer has no data of its own. It opens the photos a page already lists and,
to go further, fetches that listing's next page as the pager would, so each page
is authorized and filtered again: private, expired and trashed files stay out,
and a share link that stops working stops the viewer. It uses the resized
previews. Zooming in can fetch the original from the same address as **Open the
original**, or **Download** for a guest, under the same camera details and
location rules. It keeps no record of what was viewed; the browser's own history
entry names the open photo so that Back works.

### Album slideshows and downloads

The slideshow and the zip download show exactly the files the album page
lists for the viewer, and each file in a zip is the copy that viewer would get
opening it on its own. A zip download is capped at 1,000 files and 4 GiB,
checked before anything is sent, and at most two stream at once. Entry names
are reduced to one plain file name each, with no folders, no `..`, no
characters file systems reject and no repeats, so unpacking a download cannot
write outside the folder it is unpacked into. A file whose metadata can't be
removed is left out and named in `Not included.txt`, never sent as it is.

The slideshow page loads one script from `/static/` and uses no inline script,
style or event handler, so it works under the same Content Security Policy as
every other page, and under the share link policy above for guests. Without JavaScript a playing slideshow moves on with a
refresh placed inside `<noscript>`.

**Share to Folkweave** makes an ordinary, view-only share link and redirects to
the Folkweave address from `IMVAULT_APPS`, with the link and title encoded in
the query and `Referrer-Policy: no-referrer`. It needs the album administrator
and the form's CSRF token, and it is held to the same 10-link cap.

## Roles

| Role | Sees | Can remove | Can change visibility or sharing |
| --- | --- | --- | --- |
| Member | Their own, plus public and members-only content | Their own | Their own |
| Moderator | Everything | Anybody's | Nobody's |
| Administrator | Everything | Anybody's | Anybody's |

Moderators cannot reach accounts, instance settings, the mail queue or roles, so
a moderator cannot promote themselves. See [Accounts](accounts.md#roles).

## Reports and the audit trail

Only moderators and administrators see reports. A report keeps the reporter's
name after their account is deleted. Every removal of someone else's content is
logged with the actor, action, target and reason, using the names as they were
at the time. See [Accounts](accounts.md#reports-and-the-moderation-log).

## Signing in through a provider

Imvault trusts an OpenID Connect provider for one thing: that the person
controls an account there. The provider's subject identifies the link. An email
address links an existing account only once, on first sign-in, and only when
the provider reports it verified and exactly one local account has confirmed it.
A first sign-in still follows the registration policy, including invitation
codes.

Accounts created through a provider get a random password, never an empty one.

## Photograph metadata

Photos can carry camera details and GPS coordinates. Owners choose what other
people see; [Media handling](media.md#metadata) explains the settings.

When Imvault cannot strip metadata from a file, such as a clip on a server
without ffmpeg, it withholds the file from anyone who should not see that
metadata. It never serves the original while the page claims it is clean.

The owner and administrators always get the original: on the file page, in the
account export, and through the owner's API key.

## Rate limiting

Two in-memory budgets:

- **Sign-in**, per client address. It covers the password step, the two-factor
  prompt, registration, requests to join at `/join` (which also have their
  own hourly limit per address, set at `/admin/requests`), password resets,
  provider registration and the current-password checks in settings. A reset request answers before any mail
  is sent, so timing does not reveal whether the account exists.
- **Uploads**, per account, or per client address for anonymous uploads.

Behind a reverse proxy, list the proxy in `IMVAULT_TRUSTED_PROXIES` so Imvault
reads the real client address from `X-Forwarded-For`. Imvault reads the header
only on connections from listed proxies, walking from the right past other
trusted proxies to the first untrusted address. **List only proxies you
control**; anyone else can forge the header. `X-Real-IP` is ignored. IPv6
clients share one budget per /64.

Each server process has its own budgets.

## Service hardening

The systemd unit and OpenRC script run Imvault as an unprivileged account with no
shell. The systemd unit also makes everything except the data directory
read-only, gives the service a private `/tmp`, and blocks kernel module loading,
device access and clock changes.

The unit does not set `SystemCallFilter`, because Imvault runs ffmpeg for clip
posters and a tight filter breaks video without a clear error. Add one after
checking the journal for `EPERM` following an upload.

For further confinement, see [Bubblewrap](sandbox.md).

## Uploaded content

Imvault decodes every upload to check it, ignoring the extension and
`Content-Type`. Anything that is not a recognized image or clip is rejected.
Images over 25 megapixels, or 51 for baseline JPEG, are refused before decoding, which stops
decompression bombs. ffprobe measures clip duration; without it, only the size
limit applies.

## What is not defended against

- **No WebAuthn or hardware keys.** A phishing site that relays a TOTP code in
  time gets in.
- **No encryption at rest.** Anyone with filesystem access can read the
  database and uploads. Use full-disk encryption if that matters.
- **No malware scanning.** Uploads must decode as images or clips, but nothing
  inspects their content.
- **No isolation between accounts.** One instance is one trust domain, sharing
  one process and one database.
- **No tamper-proof audit trail.** The moderation log and request log record
  actions with the actor, but nothing makes them immutable.

## Reporting a problem

Open an issue at <https://github.com/airencracken/imvault/issues>. If the
details should stay private, say so in the issue without them, and we will
arrange a private channel.
