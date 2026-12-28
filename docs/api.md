# API

Use the API to upload and organize your own files from scripts and tools such
as ShareX.

Create a key under **API keys** in your account settings; creating one asks for
your current password. It is shown once; if you lose it, revoke it and create
another. Choose its permissions there; see [Key permissions](#key-permissions).
A password reset revokes every key the account holds.

To use Overlook, connect Imvault from Overlook itself; you don't need to copy a
key.

```bash
export IMVAULT_KEY="imv_lxy8k3m9q0ab_2f8c1d9e4a7b6c0d3e5f8192a4b6c8d0"

# Who am I?
curl -H "Authorization: Bearer $IMVAULT_KEY" https://img.example.com/api/v1/me

# Upload
curl -H "Authorization: Bearer $IMVAULT_KEY" \
     -F "files=@photo.jpg" \
     -F "visibility=public" \
     https://img.example.com/api/v1/upload
```

`X-API-Key: <key>` works anywhere `Authorization: Bearer` does.

A key acts as its account. It works for `/api/v1/...` and for media downloads
(`GET` and `HEAD` on `/f/{id}/raw`, `/thumb` and `/preview`). Account settings
and administration need a browser session. Request bodies other than uploads
are limited to 1 MiB; uploads use the instance's upload limits.

Write endpoints accept JSON or ordinary form encoding.

**Upload options** (multipart form fields)

| Field | Meaning |
| --- | --- |
| `files` | One or more files. `file`, `image`, and `uploads` are accepted as aliases |
| `visibility` | `public`, `members`, or `private`. Defaults to the instance default |
| `metadata` | Camera details: `shown` or `hidden`. Defaults to hidden on public uploads and shown otherwise |
| `location` | GPS location: `shown` or `hidden`. Defaults to hidden on public uploads and shown otherwise |
| `public` | The older boolean. `1` means `visibility=public`, `0` means `private` |
| `album` | Album slug or id to add the uploads to |
| `tags` | Comma-separated tag names to apply to the uploads |
| `skip_duplicates` | Set to `1` to skip exact matches in your own active uploads |

The file response carries a `details` object with whatever the file said about
itself — `taken`, `camera`, `lens`, `exposure`, `aperture`, `iso`, `focal`,
`software`, and the identifying `artist`, `copyright`, `serial`, `latitude`,
`longitude`, and `altitude`. It is omitted when there is nothing to report. The
API is not masked: it returns an account's own files to that account.

Visibility is `public` (anyone with the link), `members` (any signed-in
account) or `private` (you, plus administrators and moderators). An upload
without a level gets the instance default. Anonymous uploads are always public.
Prefer `visibility` over the older `public` field.

**Response formats**

- Default: JSON with `files[]` (id, name, description, mime, kind, dimensions,
  tags, `page_url`, `raw_url`, `thumb_url`, `url`) and any per-file `errors[]`.
  If organizing a saved file failed, `warnings[]` contains its `file_id`,
  `name` and `message`. `skipped[]` lists the existing `file_id` and the
  submitted `name` for each duplicate. A request that only skips files returns
  HTTP 200 and an empty `files[]`.
- `?format=text` or `Accept: text/plain`: one URL per line, for ShareX-style
  uploaders.

A ShareX custom uploader:

| Setting | Value |
| --- | --- |
| Request URL | `https://img.example.com/api/v1/upload?format=text` |
| Request method | `POST` |
| Body | `Form data (multipart/form-data)` |
| File form name | `files` |
| Headers | `Authorization: Bearer <key>` |

## File descriptions

File JSON includes `description`, empty until set. Set or clear it with
`PATCH /api/v1/files/{id}`:

```bash
curl -X PATCH -H "Authorization: Bearer $IMVAULT_KEY" \
     -H 'Content-Type: application/json' \
     -d '{"description":"The summer picnic.\nSomebody brought three cakes."}' \
     https://img.example.com/api/v1/files/abc123
```

Descriptions are plain text, limited to 1,000 Unicode characters. Surrounding
whitespace is trimmed and CRLF line endings become LF. Send `"description":""`
to clear it; omitting the field preserves it. `null` and non-string values are
errors. Ordinary form encoding works too. Descriptions follow file visibility,
independently of the camera metadata policy.

You can send `description`, `visibility`, `metadata`, and `location` together. All supplied
fields are validated and saved together; an invalid value leaves the file
unchanged.

## Camera details and location

File JSON includes `metadata` (camera details) and `location` (GPS), each
`shown` or `hidden`. Set either on upload or with a file PATCH. Both accept
`shown`, `hidden`, `true` or `false`. Omitting a field keeps the current
choice. `inherit`, empty strings, `null` and other values are rejected before
anything is saved.

Changing `visibility` to `public` hides both unless the same request sets them.

For example, `{"metadata":"shown","location":"hidden"}` shares camera details
without GPS. Albums have no metadata settings; sending `metadata` or `location`
to an album endpoint is an error. See [media handling](media.md#metadata) for
pages, downloads and formats.

## Albums and tags

Address albums by slug or numeric ID. An album's `access` decides who can add
their own files to it:

| `access` | Who can add |
| --- | --- |
| `owner` | The creator and administrators (default) |
| `members` | Any signed-in account that can see the album |

Contributors add only their own files and can take them back out. Only the
owner can remove someone else's file. A shared album must be visible to
members.

```bash
# Create an album
curl -H "Authorization: Bearer $IMVAULT_KEY" -H 'Content-Type: application/json' \
     -d '{"title":"Summer 2026","description":"Warm ones","visibility":"public"}' \
     https://img.example.com/api/v1/albums

# One anybody on the instance may add their own images to
curl -H "Authorization: Bearer $IMVAULT_KEY" -H 'Content-Type: application/json' \
     -d '{"title":"Raid Night","visibility":"members","access":"members"}' \
     https://img.example.com/api/v1/albums

# Add uploads to it (or seed it at creation time with a "files" array)
curl -H "Authorization: Bearer $IMVAULT_KEY" -H 'Content-Type: application/json' \
     -d '{"files":["abc123","def456"]}' \
     https://img.example.com/api/v1/albums/summer-2026/files

# PATCH changes only the fields you send
curl -X PATCH -H "Authorization: Bearer $IMVAULT_KEY" \
     -H 'Content-Type: application/json' -d '{"visibility":"private"}' \
     https://img.example.com/api/v1/albums/summer-2026

# Tag a file; the response is the file's tag list
curl -H "Authorization: Bearer $IMVAULT_KEY" -H 'Content-Type: application/json' \
     -d '{"name":"beach"}' \
     https://img.example.com/api/v1/files/abc123/tags

# Detach by id, slug or name
curl -X DELETE -H "Authorization: Bearer $IMVAULT_KEY" \
     https://img.example.com/api/v1/files/abc123/tags/beach

# Add several tags to several files, keeping existing tags
curl -H "Authorization: Bearer $IMVAULT_KEY" -H 'Content-Type: application/json' \
     -d '{"files":["abc123","def456"],"tags":["Holiday","Family"]}' \
     https://img.example.com/api/v1/files/tags

# Find things
curl -H "Authorization: Bearer $IMVAULT_KEY" \
     'https://img.example.com/api/v1/files?tag=beach&kind=image&visibility=public'
```

Bulk tagging takes 1 to 500 file IDs and 1 to 50 tag names of up to 48
characters, as JSON arrays or repeated `files` and `tags` form fields. It
returns `{"tagged":2}`, counting each selected file once, and is safe to
repeat. Every file must be yours, even for administrators. Invalid input
returns 400; a missing, expired or unowned file returns 404 and nothing
changes.

Tags on anonymous uploads have an empty `username` in tag JSON, and live at
`/tags/~/<slug>` in the web pages.

## Listing files

`GET /api/v1/files` lists your uploads. It returns `files`, `total`, `limit` and
`offset`, and accepts:

| Parameter | Values |
| --- | --- |
| `q` | Search text |
| `tag`, `album` | Filter by tag or album |
| `visibility` | `public`, `members` or `private` |
| `public` | Older filter: `1` for public, `0` for anything not public |
| `kind` | `image`, `animated` or `video` |
| `sort` | `uploaded` (default) or `taken`; newest first, undated files last for `taken` |
| `year` | Camera year, `0001` to `9999`, or `unknown` |
| `month` | `01` to `12`; needs a numeric `year` |
| `limit`, `offset` | Paging; `limit` defaults to 50 |

Invalid combinations return 400. Camera dates are wall-clock times with no
assumed timezone, and missing dates are never filled with the upload time.

## Library actions

`POST /api/v1/library/album` adds `files` (an array of file IDs) to `album` (an
album ID). To create an album and add the files in one step, send
`"album":"new"` and an `album_title` of 1 to 120 characters. New albums are
private. If anything fails, no album is created.

`POST /api/v1/library/visibility` sets `visibility` (`public`, `members` or
`private`) on `files`.

Both return `{"updated": N}`, counting repeated IDs once. Every file must be
yours, even for administrators, with at most 500 per request, and you must be
allowed to add to the album. Adding to an album keeps each file's visibility
and other albums. Invalid values return 400; an unavailable file or album
returns 404. A failed request changes nothing.

## Photo rotation

File responses include `rotation` (clockwise degrees: 0, 90, 180 or 270) and
`preview_url`. Thumbnails and previews show the rotation; `raw_url` always
serves the original. When rotation is not 0, `/f/{id}/rotated` serves a
full-resolution rotated PNG without metadata, under the file's usual access
rules. Account exports keep the original and record its rotation.

## Trash

`DELETE /api/v1/files/{id}` moves your upload to Trash and returns
`{"status":"trashed","id":"..."}`. The file and its media URLs then return 404.
When staff delete someone else's upload, it is deleted permanently and the
status is `"deleted"`.

| Method | Path | Result |
| --- | --- | --- |
| `GET` | `/api/v1/trash` | Your trashed files; `limit` (1 to 200, default 50) and `offset` |
| `POST` | `/api/v1/trash/{id}/restore` | `{"status":"restored","id":"..."}` |
| `DELETE` | `/api/v1/trash/{id}` | Permanent deletion: `{"status":"deleted","id":"..."}` |

The list returns `files`, `total`, `limit` and `offset`. Each file has `id`,
`name`, `size`, `trashed_at` and `purge_after`, as UTC RFC 3339 strings. Only
the owner's key works here; administrators cannot restore someone else's files.

You can restore a file for 30 days. After that, restoring returns 404, but
permanent deletion still works until cleanup removes the file. A missing,
foreign or untrashed file returns 404. Restoring brings back the file's sharing
settings and any albums that still exist. Trashed files count toward your quota
until purged, and account exports include them with `trashed_at`. Backups may
still hold files after permanent deletion.

## Album previews

`GET /api/v1/albums/{ref}/preview` summarizes one of your public albums for
Witmoot. See [Album discussions](discussions.md).

## Album collages

`GET /api/v1/albums/{ref}/collage` returns the cover of one of your own albums,
the same one the albums page draws: up to four thumbnails, your pinned cover
first, then the newest additions.

```json
{
  "title": "Garden",
  "slug": "garden",
  "file_count": 6,
  "more": 2,
  "tiles": [{"thumb_url": "https://img.example.com/f/ab12cd34ef56/thumb?v=89a8fab7ce927c42"}]
}
```

`file_count` counts only what you can currently see in the album, and `more`
is how many of those the cover leaves out. An album that belongs to another
account returns 404, even to an administrator's key.

## Search

`GET /api/v1/search?q=TEXT` finds your own files the way your gallery search
does, and albums by title or description: yours, and other people's that your
albums page shows. Overlook uses it to search all your apps at once. `q` is 1 to
200 characters, matched as written; `limit` is 1 to 20, 10 without it.

```json
{
  "items": [
    {"kind": "album", "id": "lake-weekend", "from": "sam", "text": "The cabin again",
     "about": "Lake weekend", "at": "2026-08-03T09:00:00Z", "files": 41,
     "thumb_url": "https://img.example.com/f/ab12cd34ef56/thumb?v=89a8fab7ce927c42"},
    {"kind": "photo", "id": "cd34ef56ab12", "from": "alex", "text": "First swim",
     "about": "IMG_2041.jpg", "at": "2026-08-02T18:20:00Z", "taken": "2026-08-01",
     "thumb_url": "https://img.example.com/f/cd34ef56ab12/thumb?v=0b1c2d3e4f506172"}
  ],
  "more": false
}
```

- `kind` is `album`, at `/a/ID`, or `photo` or `clip`, at `/f/ID`. Albums come
  first, newest first, and take at most half the list while files match too.
- `from` made the album or uploaded the file, `about` is its title or file name
  and `text` its description. `files` counts what you can see in the album.
- Trashed and expired files are not found, nor other people's files.
- A key made by 0.36 or earlier was approved for your own photos and albums
  only. It gets 403 with `"error": "approval_needed"`, and your settings list it
  with **(no search)**. Connect again from Overlook, or create a new key.
- Imvault does not log or keep what you search for. A reverse proxy may write
  addresses, `q` included, to its access log; see that proxy's settings.

## Shared in a stretch of time

`GET /api/v1/shared` lists the photos and clips uploaded between two times that
their owners share with members or everyone. Overlook's Sunday paper asks for
one week. `from` and `until` are times with a UTC offset, such as
`2026-12-20T08:00:00Z`, at most 8 days apart; `until` itself is not included.
`limit` is 1 to 20, 20 without it. Anything else answers 400.

```json
{
  "items": [
    {"kind": "photo", "id": "ab12cd34ef56", "from": "sam", "text": "First swim",
     "group": "Lake weekend", "album_id": "lake-weekend", "width": 1600, "height": 1067,
     "thumb_url": "https://img.example.com/f/ab12cd34ef56/thumb?v=89a8fab7ce927c42",
     "at": "2026-08-02T18:20:00Z"}
  ],
  "more": false
}
```

- People take turns: everyone's newest comes first, then everyone's second
  newest. One person's two hundred photos do not hide another's three.
- `group` is the newest album shared with members or everyone that holds the
  file. A private album is never named.
- `width` and `height` are as shown, after any rotation. File names, private,
  trashed and expired files, and files without an owner are left out.
- With `by=taken`, the list goes by when the camera says each photo was taken,
  and each item also has that as `taken_at`. Cameras record no time zone, so
  only the date and time written in `from` and `until` count, not the offset.
  Photos without a camera date, and those whose **camera details** are hidden,
  are left out, your own included.
- An older key gets 403 with `"error": "approval_needed"`, as for search.

## Moments

`GET /api/v1/moments` requires Read. It returns the key owner's suggested
photo groups, eight per page, without creating albums. Use `mode=outing`
(the default), `day`, `trip` or `uploads`. Set `year=2025` for a camera year
(ignored in uploads mode), `unfiled=1` to exclude files in your albums,
and `page=2` for the next page. Use uploads mode explicitly for undated
files. Each group's `count` includes all candidates and `picks` contains
the suggested file IDs in chronological order.

```json
{"mode":"outing","page":1,"more":false,"moments":[{"title":"Saturday, 9 May 2026","count":2,"picks":["abc","def"]}]}
```

## On this day

`GET /api/v1/on-this-day` lists your own photos taken on today's date in
earlier years, as the top of your gallery shows them. "Today" is your calendar
date in your display timezone; `taken_at` is the camera's own wall time.

```json
{
  "enabled": true,
  "date": "2026-12-09",
  "items": [
    {"id": "ab12cd34ef56", "taken_at": "2023-12-09T14:03:00", "years_ago": 3,
     "thumb_url": "https://img.example.com/f/ab12cd34ef56/thumb?v=13a22da88ba2a2ff"}
  ]
}
```

At most 12 photos are listed, most recent year first. If you have turned On
this day off on your account page, `enabled` is `false` and `items` is empty.

## Thumbnails

Every `thumb_url` can be fetched with the same key, as
`Authorization: Bearer` or `X-API-Key`, while the key holds Read. Thumbnails
are re-encoded and carry no camera details or location, whatever the file's
own settings. Without the key, a private thumbnail is not served.

## Key permissions

Each key holds one or more permissions, chosen when it is created:

| Permission | Scope | Allows |
| --- | --- | --- |
| Read | `read` | Every `GET` below, plus fetching thumbnails and downloads with the key |
| Upload | `upload` | `POST /api/v1/upload` only |
| Change | `write` | Everything that changes or removes data |

Give a key only what its job needs: a dashboard widget needs Read alone and a
screenshot uploader needs Upload alone. Keys created before permissions
existed hold all three. `GET /api/v1/me` lists a key's scopes in `scopes`,
sorted, such as `["read"]`.

A call the key lacks the permission for is refused before anything changes:

```
HTTP/1.1 403 Forbidden
WWW-Authenticate: Bearer realm="imvault", error="insufficient_scope", scope="write"

{"error": "This API key does not allow that. It needs the \"Change\" permission (scope \"write\"); create a key that includes it."}
```

No key gets `401`; a key that is unknown, revoked, expired or malformed, or
sent in both headers at once, gets `401` with `error="invalid_token"`.

## Endpoints

| Method | Path | Purpose | Permission |
| --- | --- | --- | --- |
| `GET` | `/api/v1/me` | Identify the calling key and its scopes | Read |
| `GET` | `/api/v1/moments` | Suggested albums and highlight file IDs | Read |
| `GET` | `/api/v1/on-this-day` | Your photos from today's date in earlier years | Read |
| `POST` | `/api/v1/upload` | Upload one or more files | Upload |
| `GET` | `/api/v1/files` | List and filter your uploads | Read |
| `GET` | `/api/v1/files/{id}` | One file | Read |
| `PATCH` | `/api/v1/files/{id}` | Change `description`, `visibility`, `metadata`, `location`, or the older `public` | Change |
| `DELETE` | `/api/v1/files/{id}` | Move a file to Trash | Change |
| `POST` | `/api/v1/files/{id}/tags` | Attach a tag | Change |
| `POST` | `/api/v1/files/tags` | Add tags to several of your files at once | Change |
| `DELETE` | `/api/v1/files/{id}/tags/{ref}` | Detach a tag by id, slug or name | Change |
| `POST` | `/api/v1/library/album` | Add files to an album, or to a new one | Change |
| `POST` | `/api/v1/library/visibility` | Change visibility of several files | Change |
| `GET` | `/api/v1/trash` | List your Trash | Read |
| `POST` | `/api/v1/trash/{id}/restore` | Restore a file from Trash | Change |
| `DELETE` | `/api/v1/trash/{id}` | Delete a trashed file permanently | Change |
| `GET` | `/api/v1/tags` | List tags | Read |
| `GET` | `/api/v1/search` | Search your files and the albums you can see | Read |
| `GET` | `/api/v1/albums` | List your albums | Read |
| `POST` | `/api/v1/albums` | Create an album, optionally with `files` | Change |
| `GET` | `/api/v1/albums/{ref}/preview` | Summary of one of your public albums | Read |
| `GET` | `/api/v1/albums/{ref}/collage` | Cover thumbnails of one of your albums | Read |
| `GET` | `/api/v1/albums/{ref}` | An album with its files | Read |
| `PATCH` | `/api/v1/albums/{ref}` | Update title, description, visibility, `access`, `metadata`, or `location` | Change |
| `DELETE` | `/api/v1/albums/{ref}` | Delete an album, keeping its files | Change |
| `POST` | `/api/v1/albums/{ref}/files` | Add files to an album | Change |
| `DELETE` | `/api/v1/albums/{ref}/files/{id}` | Remove a file from an album | Change |

Another account's file or album returns 404, never 403. 403 means the key
lacks the permission.
