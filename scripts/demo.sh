#!/usr/bin/env bash
#
# Boot a throwaway Imvault, seeded with a small but representative instance, so
# you can look at everything without registering by hand.
#
# Nothing here touches your real ./data directory: it wipes and uses
# ./demo-data instead (gitignored), which `make clean-demo` removes. Point it
# elsewhere inside the repository with IMVAULT_DEMO_DATA_DIR; a path outside the
# repository, or a directory this script did not create, is refused rather than
# wiped.
#
#   make demo
#   PORT=9000 make demo
#
# The administrator is provisioned with the local CLI. Members and content are
# seeded through the signup form, API, report form, and admin pages.
#
# Errors are handled where they happen rather than with `set -e`, which skips
# the checks inside functions and conditions that most of this script is made of.

say() { printf '\033[1;36m==>\033[0m %s\n' "$*"; }
warn() { printf '\033[1;33mwarning:\033[0m %s\n' "$*" >&2; }
die() { printf '\033[1;31merror:\033[0m %s\n' "$*" >&2; exit 1; }

REPO="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd -P)" || die "cannot find the repository"
cd "$REPO" || die "cannot enter $REPO"

PORT="${PORT:-8080}"
DATA_DIR="${IMVAULT_DEMO_DATA_DIR:-$REPO/demo-data}"
BASE="http://127.0.0.1:$PORT"
PASSWORD="${PASSWORD:-demo-password}"

ADMIN="demo"
MEMBER="freya"
MODERATOR="mod"

# A marker the script leaves in every directory it creates, so it only ever
# wipes one of its own.
MARKER=".imvault-demo"

# The data directory is deleted below, so it has to be one of ours: inside the
# repository, not the repository itself, and either new or made by this script.
resolved="$(realpath -m -- "$DATA_DIR")" || die "cannot resolve $DATA_DIR"
case "$resolved" in
  "$REPO"/?*) ;;
  *) die "refusing to use $DATA_DIR: the demo data directory must be inside $REPO" ;;
esac
if [[ -e "$resolved" && ! -e "$resolved/$MARKER" ]]; then
  die "refusing to wipe $resolved: it was not created by this script (no $MARKER inside)"
fi
DATA_DIR="$resolved"

JAR="$(mktemp)" || die "cannot create a cookie jar"
WORK="$(mktemp -d)" || die "cannot create a work directory"
BINARY="$WORK/imvault"
SERVER_PID=""

cleanup() {
  if [[ -n "$SERVER_PID" ]]; then
    kill "$SERVER_PID" 2>/dev/null
    wait "$SERVER_PID" 2>/dev/null
  fi
  rm -f "$JAR"
  rm -rf "$WORK"
}
trap cleanup EXIT
trap 'exit 130' INT TERM

command -v go >/dev/null 2>&1 || die "go is not on PATH"
command -v curl >/dev/null 2>&1 || die "curl is not on PATH"

# Do not stomp on something already listening.
if curl -sS --max-time 2 -o /dev/null "$BASE/healthz" 2>/dev/null; then
  die "something is already serving $BASE; try PORT=9000 make demo"
fi

say "Resetting the demo data directory ($DATA_DIR)"
rm -rf -- "$DATA_DIR" || die "cannot remove the old $DATA_DIR"
mkdir -p -- "$DATA_DIR" || die "cannot create $DATA_DIR"
: > "$DATA_DIR/$MARKER" || die "cannot mark $DATA_DIR as the demo's"

say "Building Imvault"
go build -o "$BINARY" ./cmd/imvault || die "the build failed"

say "Provisioning the demo administrator"
printf '%s\n' "$PASSWORD" | IMVAULT_DATA_DIR="$DATA_DIR" \
  "$BINARY" create-admin --username "$ADMIN" --password-stdin \
  || die "could not provision the demo administrator"

say "Starting the server on $BASE"
IMVAULT_SIGNUP_MODE=open IMVAULT_ADDR="127.0.0.1:$PORT" \
IMVAULT_DATA_DIR="$DATA_DIR" \
IMVAULT_BASE_URL="$BASE" \
IMVAULT_LOG_LEVEL=warn \
  "$BINARY" &
SERVER_PID=$!

for _ in $(seq 1 50); do
  kill -0 "$SERVER_PID" 2>/dev/null || die "the server stopped during startup"
  curl -fsS -o /dev/null "$BASE/healthz" 2>/dev/null && break
  sleep 0.2
done
curl -fsS -o /dev/null "$BASE/healthz" 2>/dev/null || die "the server did not start"

# --- the small helpers a person would be doing in a browser ------------------

csrf() { awk '/imvault_csrf/ {print $7}' "$1" | tail -1; }

# account_form signs in or registers and leaves the session in the named jar.
account_form() { # account_form <login|register> <username> <jar>
  local action="$1" user="$2" jar="$3"
  rm -f "$jar"
  curl -fsS -c "$jar" -b "$jar" -o /dev/null "$BASE/$action" || return 1
  printf '%s' "$PASSWORD" | curl -fsS -c "$jar" -b "$jar" -o /dev/null -X POST "$BASE/$action" \
    -d "csrf_token=$(csrf "$jar")" --data-urlencode "username=$user" --data-urlencode 'password@-'
}

# mint_key creates an API key through the settings page, the way a person does.
mint_key() { # mint_key <jar> <label> <scopes...>
  local jar="$1" label="$2" scope
  shift 2
  local grants=()
  for scope in "$@"; do grants+=(-d "scopes=$scope"); done
  printf '%s' "$PASSWORD" | curl -fsS -c "$jar" -b "$jar" -o "$WORK/panel.html" -X POST "$BASE/settings/api-keys" \
    -H 'HX-Request: true' -d "csrf_token=$(csrf "$jar")" --data-urlencode "name=$label" \
    --data-urlencode 'current_password@-' "${grants[@]}" || return 1
  grep -o 'value="imv_[A-Za-z0-9]*_[A-Za-z0-9]*"' "$WORK/panel.html" | head -1 \
    | sed 's/value="//;s/"//'
}

# me returns the id of whichever account owns a key.
me() { # me <api-key>
  curl -sS -H "Authorization: Bearer $1" "$BASE/api/v1/me" \
    | tr -d ' ' | grep -oE '"id":[0-9]+' | grep -oE '[0-9]+' | head -1
}

# upload posts one file and returns the response.
upload() { # upload <api-key> <file> <visibility> [extra form fields...]
  local key="$1" file="$2" visibility="$3"
  shift 3
  local extra=()
  for field in "$@"; do extra+=(-F "$field"); done
  curl -sS -X POST "$BASE/api/v1/upload" \
    -H "Authorization: Bearer $key" \
    -F "files=@$file" -F "visibility=$visibility" "${extra[@]}"
}

# id_of pulls the file or album id out of an API response. The encoder indents,
# so the space after the colon is real.
id_of() { printf '%s' "$1" | grep -o '"id": "[a-z0-9]*"' | head -1 | sed 's/.*: "//;s/"//'; }
slug_of() { printf '%s' "$1" | grep -o '"slug": "[a-z0-9-]*"' | head -1 | sed 's/.*: "//;s/"//'; }

add_to_album() { # add_to_album <api-key> <album-slug> <file-id>
  curl -fsS -o /dev/null -X POST "$BASE/api/v1/albums/$2/files" \
    -H "Authorization: Bearer $1" -H 'Content-Type: application/json' \
    -d "{\"files\":[\"$3\"]}"
}

web() { # web <jar> <path> [form fields...]
  local jar="$1" path="$2"
  shift 2
  local fields=(-d "csrf_token=$(csrf "$jar")")
  for field in "$@"; do fields+=(-d "$field"); done
  curl -sS -c "$jar" -b "$jar" -o /dev/null -X POST "$BASE$path" \
    -H 'HX-Request: true' "${fields[@]}"
}

# --- the instance -----------------------------------------------------------

say "Signing in as $ADMIN, the administrator"
account_form login "$ADMIN" "$JAR" || die "could not sign in as $ADMIN"
ADMIN_KEY="$(mint_key "$JAR" 'demo script' read upload write)"
[[ -n "$ADMIN_KEY" ]] || die "could not mint an API key for $ADMIN"

say "Creating $MEMBER, an ordinary member"
MEMBER_JAR="$WORK/member.jar"
account_form register "$MEMBER" "$MEMBER_JAR" || die "could not register $MEMBER"
MEMBER_KEY="$(mint_key "$MEMBER_JAR" 'demo script' upload write)"
[[ -n "$MEMBER_KEY" ]] || die "could not mint an API key for $MEMBER"

say "Creating $MODERATOR, who will be given the moderator role"
MOD_JAR="$WORK/mod.jar"
account_form register "$MODERATOR" "$MOD_JAR" || die "could not register $MODERATOR"
MOD_KEY="$(mint_key "$MOD_JAR" 'demo script' read)"
[[ -n "$MOD_KEY" ]] || die "could not mint an API key for $MODERATOR"

MOD_ID="$(me "$MOD_KEY")"
[[ -n "$MOD_ID" ]] || die "could not look $MODERATOR up"
web "$JAR" "/admin/users/$MOD_ID/role" "role=moderator" || warn "could not make $MODERATOR a moderator"

say "Generating sample media"
mkdir -p "$WORK/media" || die "cannot create $WORK/media"
go run ./scripts/genmedia -dir "$WORK/media" || die "could not generate the sample media"

# A clip makes the video path visible, but it is entirely optional.
if command -v ffmpeg >/dev/null 2>&1; then
  if ffmpeg -hide_banner -loglevel error \
      -f lavfi -i "testsrc=size=480x360:rate=15" -t 3 \
      -c:v libvpx -pix_fmt yuv420p -y "$WORK/media/clip.webm" 2>/dev/null; then
    printf '  %s\n' "$WORK/media/clip.webm"
  else
    warn "ffmpeg could not encode a sample clip; skipping it"
  fi
else
  warn "ffmpeg not found; skipping the sample clip (clips would get a placeholder poster)"
fi

say "Uploading, as each account, at each visibility"

# The administrator's own, all public. holiday.jpg carries a location, so its
# details are worth opening on the file page and worth comparing with a
# stranger's view of the same page.
GRADIENT_ID=""
HOLIDAY_ID=""
for spec in "gradient.jpg:public" "holiday.jpg:public"; do
  file="${spec%%:*}"; visibility="${spec##*:}"
  response="$(upload "$ADMIN_KEY" "$WORK/media/$file" "$visibility")"
  id="$(id_of "$response")"
  [[ -n "$id" ]] || die "upload of $file failed: $(printf '%s' "$response" | head -c 200)"
  case "$file" in
    gradient.jpg) GRADIENT_ID="$id" ;;
    holiday.jpg) HOLIDAY_ID="$id" ;;
  esac
done

if [[ -f "$WORK/media/clip.webm" ]]; then
  upload "$ADMIN_KEY" "$WORK/media/clip.webm" public >/dev/null || warn "the clip did not upload"
fi

upload "$ADMIN_KEY" "$PWD/internal/web/static/img/mascot.png" public >/dev/null \
  || warn "the mascot upload did not take"

# The member's own, members-only, so the badges and the feed have something that
# is not public in them.
ANIMATION_ID=""
TRANSPARENT_ID=""
for spec in "transparent.png:members" "animation.gif:members"; do
  file="${spec%%:*}"; visibility="${spec##*:}"
  response="$(upload "$MEMBER_KEY" "$WORK/media/$file" "$visibility")"
  id="$(id_of "$response")"
  [[ -n "$id" ]] || die "upload of $file failed: $(printf '%s' "$response" | head -c 200)"
  case "$file" in
    transparent.png) TRANSPARENT_ID="$id" ;;
    animation.gif) ANIMATION_ID="$id" ;;
  esac
done

# One private upload of the same bytes as a public one, so the gallery shows the
# third level and the de-duplication behind it at the same time.
upload "$ADMIN_KEY" "$WORK/media/gradient.jpg" private >/dev/null \
  || warn "the private upload did not take"

say "Making an album two accounts contribute to"
SUMMER="$(slug_of "$(curl -sS -X POST "$BASE/api/v1/albums" \
  -H "Authorization: Bearer $ADMIN_KEY" -H 'Content-Type: application/json' \
  -d '{"title":"Summer","description":"Everybody who was there put something in","visibility":"members","access":"members"}')")"
[[ -n "$SUMMER" ]] || die "could not create the shared album"
# Each contributor adds their own: an album decides who may add, never whose
# files may be added.
add_to_album "$ADMIN_KEY" "$SUMMER" "$HOLIDAY_ID" || die "could not add the holiday photo"
add_to_album "$MEMBER_KEY" "$SUMMER" "$ANIMATION_ID" || die "could not add the animation"

say "Tagging a few uploads"
if [[ -n "$HOLIDAY_ID" ]]; then
  for tag in "holiday" "sunset"; do
    curl -sS -o /dev/null -X POST "$BASE/api/v1/files/$HOLIDAY_ID/tags" \
      -H "Authorization: Bearer $ADMIN_KEY" -H 'Content-Type: application/json' \
      -d "{\"name\":\"$tag\"}"
  done
fi
if [[ -n "$TRANSPARENT_ID" ]]; then
  curl -sS -o /dev/null -X POST "$BASE/api/v1/files/$TRANSPARENT_ID/tags" \
    -H "Authorization: Bearer $MEMBER_KEY" -H 'Content-Type: application/json' \
    -d '{"name":"graphic"}'
fi

if [[ -n "$HOLIDAY_ID" ]]; then
  web "$JAR" "/f/$HOLIDAY_ID/favorite" "favorite=1"
fi

say "Issuing an invitation"
curl -sS -c "$JAR" -b "$JAR" -o "$WORK/invite.html" -X POST "$BASE/admin/invites" \
  -H 'HX-Request: true' -d "csrf_token=$(csrf "$JAR")" \
  -d "label=for a friend" -d "max_uses=1" -d "expires_days=14"
INVITE="$(grep -o 'value="inv_[A-Za-z0-9]*_[A-Za-z0-9]*"' "$WORK/invite.html" | head -1 \
  | sed 's/value="//;s/"//')"

[[ -n "$INVITE" ]] || die "could not create the sample invitation"

say "Filing a report, and dealing with another"
# The one the moderator deals with, filed first so it is the oldest in the
# queue and therefore the one "the first open report" refers to.
if [[ -n "$HOLIDAY_ID" ]]; then
  web "$MEMBER_JAR" "/reports" "target_kind=file" "target_id=$HOLIDAY_ID" \
    "reason=copyright" "note=pretty sure I took this one"

  REPORT_ID="$(curl -sS -b "$MOD_JAR" "$BASE/moderation" \
    | grep -o '/moderation/reports/[0-9]*/resolve' | head -1 | sed 's|.*/reports/||;s|/resolve||')"
  if [[ -n "$REPORT_ID" ]]; then
    web "$MOD_JAR" "/moderation/reports/$REPORT_ID/resolve" \
      "action=dismiss" "resolution=checked with both of them; it is fine"
  else
    warn "no report was waiting to resolve"
  fi
fi

# And one left waiting, so the queue has something in it.
if [[ -n "$GRADIENT_ID" ]]; then
  web "$MEMBER_JAR" "/reports" "target_kind=file" "target_id=$GRADIENT_ID" \
    "reason=spam" "note=this looks like an advert"
fi

# --- what to look at --------------------------------------------------------

bold() { printf '\033[1m%s\033[0m' "$*"; }

printf '\n  %s\n\n' "$(bold 'Imvault is running')"
printf '    %-14s %s\n' \
  'Open'     "$BASE" \
  'Sign in'  "$ADMIN / $PASSWORD  (administrator)" \
  ''         "$MEMBER / $PASSWORD  (member)" \
  ''         "$MODERATOR / $PASSWORD  (moderator)"

printf '\n  %s\n\n' "$(bold 'Worth looking at')"
cat <<EOF
    /recent           what everybody shared, newest first
    /gallery          your own uploads
    /moments?mode=uploads   turn a batch of uploads into an album
    /favorites        your private collection of keepers
    /albums           yours, and the ones shared with you
    /a/summer         an album two accounts have put things into
    /tags             a per-account tag index

    /admin            accounts, roles, invitations, settings
    /admin/users      the role picker, and who is what
    /admin/settings   the three instance profiles
    /moderation       one report still waiting
    /moderation/log   a dismissal the moderator recorded

EOF
if [[ -n "$HOLIDAY_ID" ]]; then
cat <<EOF
    /f/$HOLIDAY_ID
                      open "Photo details": you see the location, and a
                      logged-out visitor sees the same photograph without it

EOF
fi
if [[ -n "$INVITE" ]]; then
  printf '    Invitation        %s\n' "$INVITE"
  printf '                      register with it at %s/register\n\n' "$BASE"
fi
printf '    API key           %s\n' "$ADMIN_KEY"
printf '\n  The admin was provisioned locally; members and content used HTTP.\n'
printf '  Data lives in %s; "make clean-demo" removes it.\n' "$DATA_DIR"
printf '\n  Press Ctrl-C to stop.\n\n'

wait "$SERVER_PID"
