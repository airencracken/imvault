# Imvault, unreleased

Unreleased changes, collected here until the next version is chosen. The file
is renamed to that version when it is released.

## Albums

- **Slideshow.** Choose **Play slideshow** on an album to see it one file at a
  time over the whole window, with Previous, Next, Pause and Play, a choice of
  3, 5, 10 or 20 seconds a slide, keys, swipes and full screen. It shows what
  the album page shows you, works without JavaScript, and opens paused if your
  device asks for reduced motion. Share links have one too.
- **Download an album as a zip.** Signed in, choose **Download all as zip** to
  save every file in an album that you can open. A download holds up to 1,000
  files and 4 GiB.
- **Let a share link download the album.** The share link form has a new box,
  off unless you tick it, that lets the link's guests download the whole album
  as a zip. Their copies leave out camera details and location, as everything
  through a link does. Existing links stay view only.
- **Share to Folkweave.** When the Apps menu includes Folkweave, an album's
  owner can make a view-only link and open Folkweave's composer with it ready
  to post. See [Comfyware connections](../suite.md#share-to-folkweave).

## Faster library pages

Large libraries open much faster: on a test instance with 50,000 files, the
gallery's first page went from about 160 to 30 milliseconds, the recent feed
from about 100 to 10, and the last page of an 8,000-file album from about 260
to 21. `make test-scale` repeats the measurement.

## Fixes

- The API's album `file_count` no longer counts other members' private files
  in a shared album, which revealed that they existed.
- Adding files to an album, on the album page or through the API, now takes at
  most 500 at a time and counts a repeated file once.
- The command tests pass when the test suite runs as root, as in some
  containers. Imvault itself still refuses to run maintenance commands as root.

## Upgrading

Back up your data directory before upgrading. Two migrations run on first
start: `042_library_indexes.sql` rebuilds the gallery and recent feed indexes
and adds two more, and `043_album_link_downloads.sql` adds the download option
to share links. Older binaries refuse a database with migrations they do not
know, so to go back, restore the pre-upgrade backup rather than starting the
older version on the upgraded database. On a large library the index rebuild
can take a few seconds.
