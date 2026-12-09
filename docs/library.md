# Organizing your library

Open **Your gallery** from the main navigation. From there you can switch to
albums, favorites, tags or Trash. **Shared** opens recent uploads you can see
from across the site.

Open **Duplicates** to find files you uploaded more than once. Choose a set to
review the copies side by side. Imvault compares the original bytes, so an
edited or re-encoded photo forms a separate upload. Open a copy to check its
tags, album memberships and sharing before using **Move to Trash**. Imvault
already shares stored originals between identical uploads, so removing one
copy may leave disk usage unchanged.

## Photo stacks

From **Duplicates**, open **Photo stacks and similar photos**. **Find similar photos** compares thumbnails from your latest 96 unstacked still uploads. Review the suggestions side by side, use the shared zoom control, then select the photos and cover you want in the stack. Open each photo to use the usual tags, albums, or Trash controls. Unstacking only removes the grouping.

## On this day

Your gallery opens with **On this day**: photos and clips you took on today's
date in earlier years, grouped by how long ago, up to 12 of them. It uses the
camera's recorded date and your own calendar day, so it follows the timezone in
your account settings. Photos taken on 29 February come round on 28 February in
other years. Only you see it, and only on the first page of your unfiltered
gallery.

Choose **Hide** to turn it off, or use **Your library** on your account page to
turn it back on.

## Browse by date taken

Open **Your gallery** and choose **Date taken** under **Sort by**. Photos with
camera dates come first, newest at the top, then files without one. Pick a year,
and a month if you like, or **Unknown date** to find undated files. Search works
with these controls. **Date uploaded** is the default.

Date-taken results are grouped by month, with an **Unknown date taken**
section for the rest. Open a photo from **Your gallery** to browse with
**Previous photo** and **Next photo**. **Back to gallery** returns to the
same page and filters.

Albums also have **Previous photo** and **Next photo**. **Back to album** returns
to the same photo in the album. With JavaScript enabled, the left and right arrow
keys move between photos while you browse.

On the Albums page, each album card has a cover made from its most recently
added photos: the newest one large, with up to three more beside it. When the
album holds more than the cover shows, a small badge says how many more. An
album with nothing in it yet gets a plain cover that says so. A shared album’s
cover and its counts use only the files you have permission to open.

To choose the photo that leads an album's cover, open the album and choose
**Use as cover** under it; **Unpin** goes back to the newest. Only the album's
owner and administrators can pin a cover. A pinned photo that somebody may not
open is left off their cover, and the pin clears itself if the photo leaves the
album or is deleted.

From an album, open **Contact sheet** to print the visible thumbnails with
their filenames or save the sheet as a PDF using your browser. Large albums
have multiple sheets. The same album and file permissions apply.

Dates come from the camera's recorded local time. Imvault does not guess a
timezone or fill in the upload date. Screenshots, animations and clips often have
no capture date, and each gallery card shows which date it is using.

If an older photo is missing its date, [refresh its
details](media.md#refreshing-older-photo-details).

Date sorting and filtering cover only your own gallery and your own files in the
API. Nobody can search another person's hidden camera dates through shared
albums or the recent feed.

## Share an album by link

To show an album to somebody without an account, open the album and choose
**Share by link**. Add a note if you like, pick how long the link works (from a
day to a year; a week is the default) and choose **Make a link**. Copy the link
straight away: Imvault keeps only a digest of it and cannot show it again. If
you lose it, make another and revoke the old one.

Anyone with the link sees the album's title, description and files, and can
download them, until it expires. The link shows your own photos and clips in
the album and anything already public. Other members' files that are not public
stay hidden, even in a shared album. Downloads through a link never include
camera details or location.

**Share by link** lists every link with its note, who made it and when it
expires. Choose **Revoke** to stop one working at once. An album can have up to
10 working links. Links stop working by themselves when they expire, when the
album is deleted, or when the account that made them is disabled or deleted.

## Act on several photos

Choose **Select photos**, check the items you want, then open **Organize selected photos**:

- **Add tags** keeps existing tags.
- **Add to album** keeps other album memberships. You can pick your own albums
  and shared albums you contribute to. Adding never changes a file's visibility.
- **Change sharing** sets every selected file to public, members-only or private.
  Existing links follow the new setting. Making files public hides their camera
  details and location.

Selection covers the current page. **Done selecting** clears your selection.
Without JavaScript the checkboxes are always available on gallery cards.
If any file in the batch can't be changed, nothing changes. You can bulk-organize
only your own files, administrators included.

## Trash and restore

On a file you own, choose **Move to Trash**. Its page, downloads and shared links
stop working at once, and it leaves galleries, albums, favorites and the recent
feed. Copies people already downloaded are out of reach.

Choose **Trash** from the library navigation to see what you removed. **Restore**
works for 30 days and brings back the sharing setting, tags, favorites and
album memberships. Albums deleted in the meantime stay deleted. Nobody else,
staff included, can see your Trash or restore for you.

Trashed files still count toward your storage. **Permanently delete** frees
your quota at once, after a confirmation. After 30 days, files are purged
automatically.

Staff removals are permanent, and moving a reported file to Trash does not stop
staff from removing it. Anonymous uploads expire as before. Deleting your
account deletes your Trash too.

Account exports include trashed files, marked with `trashed_at`. Instance backups
include Trash, so a backup can hold a file after you permanently delete it. See
[backups](operations.md#backups-and-restore-drills).
