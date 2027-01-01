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

### Photos that look alike

Below them, **Photos that look alike** shows copies that were resized or saved
again, and shots taken moments apart, side by side. Imvault marks the largest
or the sharpest one when there is a clear difference. Move the ones you don't
want to Trash, or choose **These are different** to keep them from being
listed together again. Photos in the same photo stack are left out, since you
already chose to keep them together.

A photo that was cropped by more than a little, turned or mirrored is not
found. Neither are blank pictures.

### Blurry photos

**Blurry photos** lists photos without a sharp part, from a shaken camera or
missed focus. A soft background is fine as long as something is sharp, and fog
or dusk doesn't count as blur. Some photos are meant to be soft: choose **This
one is fine** and it stays off the list. Photos under 640 pixels, and pictures
with transparency, aren't judged.

Only you see these lists and your answers. **Show them again** takes your
answers back. Imvault never removes a photo by itself.

On 1,491 holiday photos, Imvault found 99% of the copies that were halved,
quartered or saved again at low quality, and put no two different scenes
together. It found 98% of the photos blurred on purpose for the test and 97%
of the ones shaken by 1% of their width, but only about half of those shaken
by half that. Between 1% and 5% of the untouched photos were listed as blurry,
and most of those really were soft.

## Searching what photos show

Imvault looks at each photo once, on your server, and can then find it by what
it shows. **Your gallery** searches your own photos. **Shared** searches what
that page lists: what everybody here has shared, and your own.

- Search for something like “dog on a beach”. One search looks at names,
  descriptions, tags and IDs, and at what photos show. If only photos match,
  they are the results, best guess first. If a name matches too, the best photos
  show in a row above, and **See all** lists the rest. A search for a file name
  such as “IMG_3027.jpg” looks at names only.
- Choose **Only with a face** beside the search to narrow any list with such
  photos in it. Imvault finds faces, not people, so it misses anyone turned
  away, far off or covered.
- Open a photo and choose **More like this** for the photos closest to it among
  all you can see, including what other members share with you.

These are guesses, and some are wrong. Imvault understands English best,
and plain words better than names, numbers or text in the picture. It looks at
the middle square of a photo, before any turning you did in Imvault. Clips and
animations are left out.

You only ever find photos you could open anyway. Visitors and people with a
share link can't search this way.

Imvault doesn't recognize anybody. For each photo it stores 512 small numbers
that say roughly what it shows, and where faces are, but nothing that tells one
face from another. Deleting a photo for good deletes this too. An
administrator can [turn all of it off](operations.md#photo-search).

The net scores every photo, and a few plain rules decide the order and where to
stop. Common words need less than words Imvault doesn't know, which mostly find
nothing. For words about people, such as “man” or “family”, a found face raises
a photo's score, and a photo that looks more like a dog, a car, food or a toy
loses some. A search for “man” also puts photos that look more like a woman
further back. Someone turned away can still come up near the top. Man or woman
is a guess from the picture, made anew for each search and never stored. When no
photo clearly fits, you see up to four that come closest, and the page says so.
What you see never depends on photos you can't open.

We wrote down 50 things people look for in family photos, and looked ourselves
at the first 12 photos found for each among 380 that were not used to set the
rules. About 6 in 10 were right. Many of the wrong ones were for things with
only a few photos there. “Man”, “people”, “dog”, “car” and “flower” had 12 right
of 12; “family”, “girl”, “pizza” and “toy” were mostly wrong. Among 2,000 photos
with checked labels, Imvault found about 69% of the right ones. It found a face
in 85% of the photos with one, and in 5% of the photos without a person. For
photos of one place or thing, the closest photo was of the same one 89% of the
time.

## Moments

Choose **Moments** in your gallery to find groups of two or more of your
own photos and clips. Pick **Outings** to start a new group after a gap
longer than three hours, **Calendar days** to split at midnight or **Trips**
to keep consecutive days together through gaps of up to 36 hours. These
use the camera clock. **Uploads** uses gaps of up to 30 minutes in upload
times and includes undated files. The first visit shows upload batches if
no camera dates group together. **Outside my albums** filters out files
you already placed in one of your own albums.

Each group suggests up to eight highlights across the sequence, plus
additional favorites. Within each group, exact copies and stack members
get one pick, with favorites, stack covers and larger images preferred.
Open **Review all** to change the selection. Each group holds at most
500 files so you can select the whole group. Name the album and choose
**Create private album**. The files keep their own sharing settings.
Open **Play slideshow** on the new album to watch it.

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

A key with the Read permission can fetch the same photos from
`GET /api/v1/on-this-day`, for example for an Overlook dashboard. Turning On this
day off empties that too. See [API](api.md#on-this-day).

## Browse by date taken

Open **Your gallery** and choose **Date taken** under **Sort by**. Photos with
camera dates come first, newest at the top, then files without one. Pick a year,
and a month if you like, or **Unknown date** to find undated files. Search works
with these controls. **Date uploaded** is the default.

Date-taken results are grouped by month, with an **Unknown date taken**
section for the rest. Select a filename in **Your gallery** to browse with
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

## View photos full screen

Select a photo in your gallery, **Shared**, an album, a tag, your favorites or
search results to see it full screen. Its filename still opens the photo's own
page, where **View full screen** does the same. Clips play there too.

- **Move** with a swipe, the arrow keys, or the previous and next buttons. The
  viewer goes on through every page of the list, not only the one on screen.
- **Zoom** with a pinch, a double tap or the zoom button. The full-size photo
  loads when the preview has no more detail to give, except for photos over 26
  megapixels, photos you have rotated, and formats browsers can't show.
- **Hide the controls** and the caption with a tap, and bring them back with
  another.
- **Close** with a swipe down, Escape, Back or the close button. You return to
  the last photo you looked at in the list.

On a keyboard, `+`, `-` and `0` zoom, the arrow keys move around a zoomed photo,
Page Up and Page Down always change photos, and H hides the controls. With
reduced motion, photos change without sliding and animations wait for you to
play them.

Guests with an album link get the same viewer for that album, with **Download**
in place of the photo's page. Without JavaScript a photo opens its own page, or
is shown at the top of the album for a guest.

## Play a slideshow

From an album, choose **Play slideshow** to see it one file at a time over the
whole window. It shows the same files the album page shows you, in the same
order. **Previous** and **Next** step through it and wrap round at the ends,
**Pause** and **Play** stop and start it, and **Each slide** sets how long each
one stays up: 3, 5, 10 or 20 seconds. A clip plays to its end before the next
slide. **Full screen** fills the screen and **Close** returns to the album.

With JavaScript, the arrow keys and Page Up and Page Down step through it, the
Space bar pauses and plays, F toggles full screen, and a sideways swipe steps
on a touch screen. Without JavaScript the controls are ordinary links and a
playing slideshow moves on by reloading the page. If your device asks for
reduced motion, the slideshow opens paused and shows no countdown line; choose
**Play** to start it.

A share link has its own slideshow, which its guests open from the shared page.
It shows only what the link shows, without camera details or location.

## Download an album

Signed in, choose **Download all as zip** on an album to save every file in it
that you can open, as one zip. Your own files come with the camera details and
location their settings allow, and other members' files the way they would
reach you one at a time. A download holds at most 1,000 files and 4 GiB; for a
larger album, open the files you need from the album page. Only two downloads
run at once on an instance, and a third is asked to try again in a minute. If a
file can't be included, the zip has a **Not included.txt** naming it and saying
why.

File names in the zip are cleaned up: folders, characters that file systems
reject, and leading dots are removed, and repeated names get a number, such as
`photo (2).jpg`.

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

The link looks like `https://photos.example.org/s/shr_…`; opening it takes
the guest to the album at the same address with a `/` on the end.

Anyone with the link sees the album's title, description and files, can play
it as a slideshow and download the files one at a time, until it expires.
Tick **Let guests download the album as a zip** to also let them download the
whole album at once; it is off unless you tick it, and the links list says
**download allowed** or **view only** for each link. The link shows your own photos and clips in
the album and anything already public. Other members' files that are not public
stay hidden, even in a shared album. Downloads through a link never include
camera details or location.

A link can also let guests join, if you choose so when you make it. Every link
starts on **No, it only shows what you shared**.

- **They can ask, and an owner decides** is there while this Imvault takes
  requests to join. The album ends with "Want to share photos here too? Ask to
  join", which opens the usual request form. The administrators see whose link
  it was and which album, and nobody gets in until one of them says yes.
- **They can join straight away, without approval** is there for administrators
  and members who may invite people, once an administrator turns on **Let share
  links admit people without approval** under **Admin**, **Share links**. It is
  off at first, and turning it off again stops links already out there letting
  people in. They still show their albums. You choose how many people, from 1 to 25.
  Places go to whoever uses the link first, even if it was passed on to them,
  and then the link goes back to only showing the album. It is an ordinary
  invitation, listed under **Invitations** as "Share link to" and the album's
  title. Revoking the link ends the places nobody has taken; the people who
  joined stay. A member's link can do this for up to 1 month.

**Share by link** lists every link with its note, who made it and when it
expires. Choose **Revoke** to stop one working at once. An album can have up to
10 working links. Links stop working by themselves when they expire, when the
album is deleted, or when the account that made them is disabled or deleted.
Disabling an account revokes its links, so they stay stopped if the account is
enabled again. A link that does not work, for whatever reason, shows the same
page: "This link has expired or is no longer available".

To preview a link in a terminal, run this command.

```sh
curl -q -fsS --proto '=https' -H 'Accept: text/plain' --config -
```

At curl's input, type `url = "https://photos.example.org/s/CODE"` using the link
you received. Press Enter and then Ctrl+D. This keeps the link out of shell
history and command arguments. Treat it like a password.
The preview includes the album description, the number of files visible
to guests and the expiry. It skips thumbnails, download URLs and private labels.

### Your share links

**Your share links**, in the account menu and linked from each album's share
panel as **All your share links**, shows up to 200 links across your
albums, newest first. Working links take priority over expired or revoked
links. Each row shows the album, the note, when it expires or stopped, and a
**Revoke** button on each working one. A link on an album you no longer manage
stays listed as "A removed album", so you can still see that it was made.

**Revoke all my links** stops every working link you made at once, for example
if you think someone else used your account. Open it, tick the box to confirm
and choose **Revoke all my links**; the page then says how many links stopped.
It only ever reaches your own links, and it works while an administrator has
turned links off.

### Every member's links, and turning links off

Administrators find **Share links** in the admin menu. It shows up to 200 links
across all members, prioritizing working links, with the album, who made it, the note and when it expires
or stopped, and a **Revoke** button on each working one.

The same page has the instance-wide switch, **Let members share items by link
with people who have no account**, which is on unless an administrator turns
it off. While it is off, no link works and none can be made, and album pages
say so. Turning it back on brings back every link that has not expired or been
revoked meanwhile; links keep their own expiry dates throughout. The switch is
stored with the other instance settings, and **Clear stored settings** leaves
it as it is.

### Share to Folkweave

If your Imvault's Apps menu includes Folkweave, the album page offers **Share
to Folkweave** to the album's owner and administrators. Pick how long the link
works and choose **Share to Folkweave**: Imvault makes a share link and opens
Folkweave's composer with the link and the album's title filled in, ready to
post. The link is an ordinary one, listed under **Share by link** as "Shared to
Folkweave", counts towards the 10 working links, and can be revoked like any
other. It never allows the zip download. See
[Comfyware connections](suite.md#share-to-folkweave).

## Act on several photos

Choose **Select photos**, check the items you want, then open **Organize selected photos**:

- **Add tags** keeps existing tags.
- **Add to album** keeps other album memberships. You can pick your own albums
  and shared albums you contribute to. Adding never changes a file's visibility.
- **Change sharing** sets every selected file to public, members-only or private.
  Existing links follow the new setting. Making files public hides their camera
  details and location.

Selection covers the current page. In selection mode, tap a thumbnail to
toggle it or open the photo by its filename. Shift-click a second photo to
select or clear the range between them. **Invert selection** swaps checked
and unchecked photos. **Undo selection** restores the previous selection on
this page. It only affects checkboxes. **Done selecting** clears your selection.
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
