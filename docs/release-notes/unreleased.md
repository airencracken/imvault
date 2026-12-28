# Imvault, unreleased

Unreleased changes, collected here until the next version is chosen. The file
is renamed to that version when it is released.

You can now connect Imvault from Overlook without copying an API key. Press
**Connect** in Overlook, check what it will be able to read, enter your Imvault
password and choose **Allow**. An account that signs in only through a provider
confirms there instead.

The key Overlook gets can only read. It is listed under **API keys** as
`Overlook` with the address you connected from; revoke it there, or end the
connection in Overlook.

Overlook can also search Imvault along with your other apps. It finds your own
photos and clips as your gallery search does, and albums by title or
description, including ones other people share with you. Imvault keeps no record
of what you search for. Programs use [`GET /api/v1/search`](../api.md#search).

Overlook's Sunday paper can show the photos and clips people shared during the
week, with their descriptions, and one from the same week in an earlier year. A
photo whose camera details are hidden never appears by its date. Programs use
[`GET /api/v1/shared`](../api.md#shared-in-a-stretch-of-time).

A key made earlier was approved for your own photos and albums only, so it can
do neither and works as before otherwise. To allow both, connect again
from Overlook or create a new key.

This release upgrades the database, which now records what each API key was
approved for. Back it up first; older versions cannot open it afterward.

Connecting needs HTTPS, or both apps on the same machine. `IMVAULT_HOME_HTTP=true`
also allows plain HTTP at private IP addresses, unencrypted, and can list names
and other ranges; it is off by default. See [plain HTTP on a home network](../suite.md#plain-http-on-a-home-network).

Photos straight from current phones now upload. The limit was 24 megapixels,
just under what an iPhone calls 24 megapixels. It is now 51 for ordinary JPEG
photos, which covers 48 and 50 megapixel phones, and 25 for other formats.
Rotated photos are processed with less memory than before.

When the connection drops during an upload, sending the same files again no
longer saves them twice, whether the browser resends them on its own or you
press **Upload** again. The page now says that the connection dropped and what
to do. This lasts until Imvault restarts.

On a phone, galleries show two photos side by side instead of one. Choosing a
month without a year now finds that month in every year.

Photos now open full screen. Tap one in your gallery, **Shared**, an album, a
tag, your favorites or search results, then swipe or use the arrow keys to go
through the whole list. Pinch or double-tap to zoom, tap to hide the controls,
and swipe down, press Escape or go Back to return to your place. Clips play
there too. A photo's filename still opens its own page. Guests with an album
link get the same viewer for that album. See [View photos full
screen](../library.md#view-photos-full-screen).

Account exports now say when each photo was taken, if the camera recorded it.
