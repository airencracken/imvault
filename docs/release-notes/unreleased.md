# Imvault, unreleased

Unreleased changes, collected here until the next version is chosen. The file
is renamed to that version when it is released.

## Requests to join

People without an invitation can now ask to join, and an administrator
approves or declines each request. It runs on Comfylib's shared requests to
join, the same code the other Comfyware apps use.

- **One sign-up mode replaces two switches.** Who can make an account is now
  one choice: **open**, **requests**, **invite-only** or **closed**. Set it
  with `IMVAULT_SIGNUP_MODE`, or choose it under **Admin → Settings**,
  which overrides the variable. The default is still invite-only. The profiles
  map onto modes: **Personal** is closed, **Group** invite-only and **Public**
  open.
- **Closed now refuses invitations too.** Before, a valid invitation admitted
  people even with registration switched off. In closed mode nobody makes an
  account on the web, with or without an invitation, through the form or a
  provider. Existing members sign in as usual.
- **Existing closed instances became invite-only.** So that no invitation
  that worked stops working, everything that meant closed before is now
  invite-only: `IMVAULT_ALLOW_SIGNUP=false`, and the same switch stored under
  instance settings. Choose closed afterwards if you want invitations refused.
  One rare setup also becomes invite-only rather than open: an instance that
  stored only the old sign-up switch as on (from before invite-only existed)
  while running with `IMVAULT_ALLOW_SIGNUP=false`. An upgrade never opens
  sign-up; choose **open** under **Admin → Settings** to restore it.
- **Requests mode.** `/join` asks for a username, a password and an optional
  message of up to 500 characters; `/register` without an invitation sends
  people there. The request makes a pending account that is not a member: it
  has no session, API key or one-time link, is left out of every member list
  and count, and signing in with its password shows a waiting page where the
  request can be withdrawn. With a provider configured, an unknown identity
  can ask to join too, and its pending account is linked to the identity.
- **The queue.** Administrators see a count beside the **Admin** link on every
  page, and an email per request through the outbound mail queue when mail is
  configured. **Admin → Requests** lists each request with its message, when
  it came and how, with **Approve** and **Decline**. Approving makes an
  ordinary member who signs in at once, and the member's entry under **Admin
  → Users** records that they joined by request, their message, who approved
  it and when. Declining deletes the account. Requests nobody answers are
  deleted after 30 days.
- **Limits.** The same page sets how many requests may wait at once (default
  50, 1 to 1000; the form pauses when full) and how many one address may send
  per hour (default 5, 1 to 60).
- **Invitations skip approval.** A valid invitation, from an administrator or
  a member who may invite, makes an account at once in every mode except
  closed.
- **Requests are off by default.** An upgraded instance takes no requests
  until an administrator chooses the requests mode.

## Fixes

- The accounts guide said passwords need eight characters. They need 12, up to
  72 bytes, as everywhere else in Imvault.

## For operators

- `IMVAULT_SIGNUP_MODE` is new. `IMVAULT_ALLOW_SIGNUP` and
  `IMVAULT_INVITE_ONLY` are **deprecated**: while `IMVAULT_SIGNUP_MODE` is
  unset they still work, with a warning in the log at startup.
  `IMVAULT_ALLOW_SIGNUP=true` with `IMVAULT_INVITE_ONLY=false` is open, and
  every other combination is invite-only. The systemd and OpenRC examples and
  `docker-compose.yml` now use `IMVAULT_SIGNUP_MODE`.
- This release uses Comfylib 0.18.0.

## Before upgrading

Back up your data directory before upgrading and keep that pre-upgrade
snapshot. One migration runs on first start:

- `044_join_requests.sql` adds the request columns to accounts, with a partial
  index for waiting requests, and database guards that keep a pending account
  an ordinary member without a session, API key or one-time token. It converts
  stored sign-up settings: open stays open, and closed or invite-only become
  invite-only. Stored settings that did not decide the mode on their own are
  removed, and the environment decides as before. Every existing account stays
  an ordinary member. The upgrade never opens an instance: in the rare case of
  an install that stored only `allow_signup=true` and runs with
  `IMVAULT_ALLOW_SIGNUP=false`, the instance becomes invite-only; choose
  **open** under **Admin → Settings** (`/admin/settings`) to restore it.
