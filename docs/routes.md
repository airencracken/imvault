# Routes

Every URL the server answers. The API is listed in [API](api.md#endpoints).

Requests that change something and use a cookie need the CSRF token, as the
`X-CSRF-Token` header or a `csrf_token` form field (the first field of a
multipart form). `/api/v1/...` uses bearer keys and is exempt. Routes marked
*rate-limited* share the sign-in budget described in
[Security](security.md#rate-limiting).

## Public and sign-in

| Method | Path | Description |
| --- | --- | --- |
| `GET` | `/` | Landing page, or your gallery when signed in |
| `GET` | `/about` | House rules, contact details and site staff |
| `GET` `POST` | `/login` | Sign in (*rate-limited*) |
| `GET` `POST` | `/login/2fa` | The two-factor step (*rate-limited*) |
| `GET` `POST` | `/register` | Create an account (*rate-limited*). In `requests` mode, without an `invite` parameter it redirects to `/join` |
| `GET` `POST` | `/join` | Ask to join, in `requests` mode; `404` in the other modes. `POST` is *rate-limited* and carries join's own form token (`comfy_join_csrf`) instead of `csrf_token` |
| `GET` | `/join/waiting` | The waiting page for a request to join, opened by its signed ticket |
| `POST` | `/join/withdraw` | Withdraw the request on the waiting page; deletes the pending account |
| `POST` | `/join/leave` | Forget the waiting ticket in this browser |
| `POST` | `/logout` | Sign out |
| `GET` `POST` | `/forgot` | Request a password reset (*rate-limited*) |
| `GET` `POST` | `/reset/{token}` | Choose a new password (*rate-limited*) |
| `GET` | `/verify/{token}` | Confirm an email address |
| `GET` | `/auth/oidc/start` | Start provider sign-in |
| `GET` | `/auth/oidc/callback` | Provider return address |
| `GET` `POST` | `/auth/oidc/complete` | Choose a username after a first provider sign-in (*rate-limited* on `POST`) |
| `GET` | `/auth/shared/start`, `/auth/shared/callback`, `/auth/shared/manage` | Community sign-in, when configured; see [suite](suite.md) |
| `POST` | `/auth/shared/link`, `/auth/shared/unlink` | Connect or disconnect community sign-in |
| `GET` `POST` | `/setup` | First-owner setup. Until an owner exists, other pages redirect here; see [setup](setup.md) |
| `GET` | `/healthz` | Health check; `503` if the database does not answer |
| `GET` | `/static/...`, `/static/comfyware/...` | Stylesheets, scripts and images |
| `GET` | `/branding/{name}` | Custom `mascot` or `favicon` |

## Share links

Opened without an account. Every path answers `404` once the link stops working.

| Method | Path | Description |
| --- | --- | --- |
| `GET` | `/s/{code}` | The address a link is handed out as: `308` to `/s/{code}/`, keeping the query, or the neutral `404` page for a link that does not work |
| `GET` | `/s/{code}/` | The shared album (`page`); its addresses are relative, so the page repeats the code only in the line offering a way to join, when its maker chose one |
| `GET` | `/s/{code}/view` | The shared album with the full-screen viewer (`page`); `open` names a file on that page to open. The album page's tiles lead here, because that page runs no script |
| `GET` | `/s/{code}/summary` | The album as JSON: `title`, `description`, `url`, `file_count`, `tiles` (up to four absolute thumbnail URLs, newest first), `more` and `expires_at` (RFC 3339) |
| `GET` | `/s/{code}/f/{id}/thumb`, `/s/{code}/f/{id}/preview`, `/s/{code}/f/{id}/raw` | A file in the shared album, without camera details or location |
| `GET` | `/s/{code}/slideshow` | The shared album as a slideshow; `n` (slide, from 1), `every` (3, 5, 10 or 20 seconds) and `play=1` |
| `GET` | `/s/{code}/download` | The shared album as a zip, without camera details or location; `403` unless the link allows downloads; `422` over 1,000 files or 4 GiB; `503` when two downloads are already running |

## Library

| Method | Path | Description |
| --- | --- | --- |
| `GET` | `/gallery` | Your uploads (`q`, `page`, `sort`, `year`, `month`; `q` looks in names and in what photos show, `in=photo` only in the latter, `faces=1` keeps photos with a face) |
| `GET` | `/f/{id}/similar` | The photos you can see that are most like this one; `404` when photo search is off |
| `POST` | `/gallery/tags` | Add tags to selected files |
| `POST` | `/gallery/album`, `/gallery/visibility` | Add selected files to an album, or change their visibility |
| `GET` | `/duplicates` | Your identical uploads (`page`), and the start of the two lists below |
| `GET` | `/duplicates/{id}` | The identical copies of one file (`page`) |
| `GET` | `/duplicates/lookalikes` | Your photos that look alike, in sets (`page`) |
| `GET` | `/duplicates/blurry` | Your blurry photos (`page`) |
| `POST` | `/duplicates/different` | Remember that photo `file` is not a copy of any `with` (1 to 11 photos) |
| `POST` | `/duplicates/fine` | Remember not to list photo `file` as blurry |
| `POST` | `/duplicates/forget-different`, `/duplicates/forget-fine` | Take back all such answers |
| `GET` | `/trash` | Your Trash |
| `GET` | `/trash/{id}/thumb` | Thumbnail of a trashed file |
| `POST` | `/trash/{id}/restore`, `/trash/{id}/purge` | Restore within 30 days, or delete permanently |
| `GET` | `/favorites` | Your favorites (`q`, `page`) |
| `GET` | `/recent` | What members have shared and your own uploads (`page`, `q` for the search in names and in what photos show, `in=photo` for only the latter, `faces=1` for photos a face was found in) |
| `GET` `POST` | `/upload` | Upload page and form |
| `GET` | `/tags` | Tag index |
| `GET` | `/tags/{username}/{slug}` | Files with one account's tag |
| `GET` | `/p/{id}` | Short link; redirects to `/f/{id}` |

## Files

| Method | Path | Description |
| --- | --- | --- |
| `GET` | `/f/{id}` | File page |
| `GET` | `/f/{id}/raw` | Original file (supports range requests) |
| `GET` | `/f/{id}/thumb` | Thumbnail or clip poster |
| `GET` | `/f/{id}/preview` | Preview, or the original for animations and clips |
| `GET` | `/f/{id}/rotated` | Rotated full-resolution PNG |
| `GET` | `/f/{id}/map` | Location map, when `IMVAULT_MAP_URL` is set |
| `POST` | `/f/{id}/favorite` | Add (`favorite=1`) or remove (`favorite=0`) a favorite |
| `POST` | `/f/{id}/rotate` | Rotate left, right, or reset |
| `POST` | `/f/{id}/rename` | Rename (owner or administrator) |
| `POST` | `/f/{id}/description` | Set or clear the description (owner or administrator) |
| `POST` | `/f/{id}/visibility` | Set public, members or private |
| `POST` | `/f/{id}/metadata` | Set camera details sharing |
| `POST` | `/f/{id}/location` | Set location sharing |
| `POST` | `/f/{id}/delete` | Move your file to Trash; staff deletion of someone else's file is permanent |
| `POST` | `/f/{id}/tags`, `/f/{id}/tags/{tagID}/delete` | Attach or detach a tag |
| `POST` | `/reports` | Report a file or album |

## Albums

| Method | Path | Description |
| --- | --- | --- |
| `GET` `POST` | `/albums` | Your albums and albums shared with you; create one |
| `GET` | `/a/{slug}` | Album page |
| `GET` | `/a/{slug}/slideshow` | The album as a slideshow, for anyone who may see the album; `n`, `every` and `play=1` as for a share link |
| `GET` | `/a/{slug}/download` | Every file in the album you may open, as a zip (signed in); `422` over 1,000 files or 4 GiB; `503` when two downloads are already running |
| `POST` | `/a/{slug}/folkweave` | Make a share link with `lifetime` and redirect to Folkweave's `/share?url=…&text=…` (owner or administrator; `404` without Folkweave in `IMVAULT_APPS`) |
| `POST` | `/a/{slug}/settings` | Rename, or change visibility and access (owner) |
| `POST` | `/a/{slug}/delete` | Delete an album, keeping its files |
| `POST` | `/a/{slug}/files`, `/a/{slug}/files/{fileID}/delete` | Add or remove files |
| `POST` | `/a/{slug}/share` | Prepare a Witmoot draft with the album link |
| `POST` | `/a/{slug}/cover` | Pin a file as the album's cover, or clear the pin with an empty `file` (owner or administrator) |
| `POST` | `/a/{slug}/links`, `/a/{slug}/links/{id}/revoke` | Make or revoke a share link with `label` (at most 80 characters), `lifetime` (1, 7, 30, 90 or 365 days; blank for 7), `allow_download=1` and `join` (`ask`, or `invite` with `places`, 1 to 25; blank for neither) (owner or administrator). A form from 0.32.0 that posts `days` instead is still read |
| `GET` | `/share-links` | Your share links: the signed-in member's own links across albums |
| `POST` | `/share-links/revoke-all` | Revoke every working link the signed-in member made; needs `confirm=1`, and works while links are turned off |
| `POST` | `/share-links/{id}/revoke` | Revoke one of the signed-in member's own links; another member's answers `404` |
| `POST` | `/a/{slug}/discussion` | Save or remove a discussion link (owner) |
| `GET` | `/a/{slug}/discussion-return` | Return from Witmoot with a new discussion (owner) |

## Account

| Method | Path | Description |
| --- | --- | --- |
| `GET` | `/settings/account` | Account summary, timezone, export and deletion |
| `POST` | `/settings/account/timezone` | Save your display timezone |
| `POST` | `/settings/on-this-day` | Show or hide On this day (`on_this_day=1` to show) |
| `GET` | `/settings/account/export` | Download your export |
| `POST` | `/settings/account/delete` | Delete your account (*rate-limited*) |
| `POST` | `/settings/account/identities/{id}/delete` | Disconnect a provider |
| `POST` | `/settings/reauth` | Confirm with the provider, for accounts without a password |
| `GET` `POST` | `/settings/profile` | Edit your profile |
| `POST` | `/settings/avatar` | Upload or remove your avatar |
| `POST` | `/settings/avatar-preference` | Show animated or still avatars |
| `GET` | `/members/{id}` | Member profile (signed in) |
| `GET` | `/avatars/{id}` | Avatar image (signed in) |
| `GET` `POST` | `/settings/password` | Change your password (*rate-limited* on `POST`) |
| `POST` | `/settings/email` | Set or clear your email address (*rate-limited*) |
| `GET` | `/settings/2fa` | Two-factor status and setup |
| `GET` | `/settings/2fa/qr` | Setup QR code |
| `POST` | `/settings/2fa/begin`, `/settings/2fa/confirm` | Start and finish setup |
| `POST` | `/settings/2fa/disable`, `/settings/2fa/recovery` | Turn off, or issue new recovery codes (*rate-limited*) |
| `GET` `POST` | `/settings/api-keys` | List API keys, and create one with your current password (*rate-limited* on `POST`) |
| `POST` | `/settings/api-keys/{id}/delete` | Revoke a key |
| `GET` `POST` | `/connect` | Approve a read-only connection from Overlook. Signed out, it sends you to sign in first. **Allow** is *rate-limited* |
| `GET` | `/connect/about` | Names the app, so Overlook can check an address |
| `POST` | `/connect/token` | Overlook's server trades an approval for its key. JSON, no session or CSRF token |
| `POST` | `/connect/end` | Delete the key sent as `Authorization: Bearer` |
| `GET` `POST` | `/invites` | Your invitations, if you may invite (up to 25 uses and 30 days) |
| `POST` | `/invites/{id}/revoke` | Revoke one of your invitations |

## Moderation

Moderators and administrators.

| Method | Path | Description |
| --- | --- | --- |
| `GET` | `/moderation` | Report queue |
| `GET` | `/moderation/log` | Moderation log |
| `POST` | `/moderation/reports/{id}/resolve` | Remove reported content, or dismiss the report |
| `GET` | `/admin/files` | Every upload |
| `POST` | `/admin/files/{id}/delete` | Delete any file |

## Administration

Administrators only.

| Method | Path | Description |
| --- | --- | --- |
| `GET` | `/admin` | Overview |
| `GET` | `/admin/metrics` | Site usage and health dashboard |
| `GET` | `/admin/users` | Accounts and usage |
| `GET` | `/admin/requests` | Requests to join waiting for approval, and their limits |
| `POST` | `/admin/requests` | Approve or decline one request: `request=<id>.<nonce>` and `decision=approve` or `decline`; `409` when it is no longer waiting |
| `POST` | `/admin/requests/limits` | Set `waiting_limit` (1 to 1000) and `hourly_limit` (1 to 60) |
| `POST` | `/admin/users/{id}/limits` | Set storage quota and file size limit |
| `POST` | `/admin/users/{id}/role` | Set member, moderator or administrator |
| `POST` | `/admin/users/{id}/invites` | Allow or remove invitation access |
| `POST` | `/admin/users/{id}/disabled` | Disable or enable an account; disabling revokes its share links |
| `GET` | `/admin/share-links` | Every member's share links and the instance-wide switch |
| `POST` | `/admin/share-links` | Turn share links on (`enabled=1`) or off |
| `POST` | `/admin/share-links/joining` | Let share links admit people without approval (`enabled=1`) or stop them |
| `POST` | `/admin/share-links/{id}/revoke` | Revoke any member's share link |
| `POST` | `/admin/users/{id}/delete` | Delete an account and its files |
| `POST` | `/admin/users/{id}/reset` | Issue a one-time password reset link |
| `POST` | `/admin/users/{id}/2fa` | Clear a second factor |
| `POST` | `/admin/users/{id}/avatar/remove` | Remove a member's avatar |
| `GET` `POST` | `/admin/invites` | List (`page`) and create invitations |
| `POST` | `/admin/invites/{id}/revoke` | Revoke an invitation |
| `GET` | `/admin/mail` | Outbound mail queue |
| `POST` | `/admin/mail/{id}/retry`, `/admin/mail/{id}/delete` | Retry or discard a message |
| `GET` `POST` | `/admin/settings` | Instance settings |
| `POST` | `/admin/settings/branding-assets` | Upload or remove the mascot and favicon |
| `POST` | `/admin/settings/photo-search` | Turn photo search `on` or `off` (`photo_search`); off deletes what was learned |
| `POST` | `/admin/settings/clear` | Drop saved settings and use the configuration again |
| `POST` | `/admin/maintenance/storage` | Recalculate storage usage |
| `POST` | `/admin/maintenance/blobs` | Recalculate shared-content reference counts |
