# Imvault, unreleased

Unreleased changes, collected here until the next version is chosen. The file
is renamed to that version when it is released.

## Album share links

Album share links now run on Comfylib's shared share links, the same code the
other Comfyware apps use. Making, copying, opening and revoking a link works as
before: the same lifetimes, up to 10 working links an album, a guest sees only
the maker's own files and public ones, never camera details or location, and
the zip download and slideshow work as they did.

- **Links already handed out keep working.** Comfylib's links have exactly the
  shape and digest Imvault 0.32.0 used, so nothing is migrated and every link
  still opens until its own expiry.
- **Administrators can see and revoke every member's links.** **Share links**
  in the admin menu lists them all, newest first, with the album, who made it
  and when it expires, and a **Revoke** button.
- **Administrators can turn links off.** The same page has a switch for the
  whole instance. While it is off no link works and none can be made, and album
  pages say so; turning it back on brings back every link that has not expired
  or been revoked. Clearing the stored settings leaves it as it is.
- **Disabling an account revokes its links.** Before, they came back if the
  account was enabled again; now they stay stopped. Deleting an account still
  deletes them.
- **Account recovery revokes links too.** A password reset, by emailed link
  or `imvault set-password`, revokes every working link the account made in the
  same transaction as the new password, since whoever had the account may have
  published albums. A member changing their own password keeps their links.
- **One page for a link that does not work.** Expired, revoked, turned off or
  mistyped, a guest sees "This link has expired or is no longer available" and
  nothing else.
- **Guest pages run no script.** The album page a guest sees has no menu,
  sign-in links or script, and sends a stricter Content Security Policy. The
  slideshow keeps its keys, swipes and full screen. A link handed out as
  `/s/shr_…` now opens the album at the same address with a `/` on the end.
- The lifetime choices read 1 day, 1 week, 1 month, 3 months and 1 year (30
  and 90 days, as before). The form field is now `lifetime`; a form left open
  from 0.32.0 that posts `days` still keeps the chosen lifetime.
