// SPDX-License-Identifier: AGPL-3.0-or-later

package web

import (
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/airencracken/comfylib/join"
	"github.com/airencracken/comfylib/sharelink"

	"imvault/internal/models"
	"imvault/internal/store"
)

const shareAskLine = "Want to share photos here too?"

// askFixture is the share fixture on an instance taking requests.
func askFixture(t *testing.T) shareFixture {
	t.Helper()
	f := newShareFixture(t)
	f.h.setPolicy(t, models.Settings{SignupMode: join.ModeRequests})
	if err := f.h.store.SetJoinLimits(t.Context(), join.Limits{Waiting: 50, PerHour: 60}); err != nil {
		t.Fatal(err)
	}
	return f
}

// askThrough sends the request form from a fresh browser that followed code.
func (h *harness) askThrough(t *testing.T, username, code string) string {
	t.Helper()
	s := h.newSession(t)
	resp, form := s.get("/join?link=" + url.QueryEscape(code))
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /join = %d", resp.StatusCode)
	}
	resp, body := s.post("/join", url.Values{join.CSRFField: {joinCSRF(t, form)}, "username": {username},
		"password": {joinPassword}, "confirm": {joinPassword}, "message": {"hello"}, "link": {code}})
	if resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("POST /join = %d: %s", resp.StatusCode, body)
	}
	request, err := h.srv.joinRequests.Lookup(t.Context(), h.pendingUser(t, username).ID)
	if err != nil {
		t.Fatal(err)
	}
	return request.Via
}

func TestSharedAlbumOffersToAskOnlyWhenBothAgree(t *testing.T) {
	f := askFixture(t)
	asking := f.makeLink(t, f.ownerS, url.Values{"lifetime": {"7"}, "join": {"ask"}, "allow_download": {"1"}})
	plain := f.makeLink(t, f.ownerS, url.Values{"lifetime": {"7"}, "allow_download": {"1"}})
	guest := f.h.newSession(t)
	resp, body := guest.get("/s/" + asking + "/")
	assertGuestHeaders(t, resp, "asking link")
	if !strings.Contains(body, shareAskLine+` <a href="/join?link=`+asking+`">Ask to join</a>`) || !strings.Contains(body, "Download all as zip") {
		t.Fatalf("the album lacks the line or the download:\n%s", body)
	}
	if _, body := guest.get("/s/" + plain + "/"); strings.Contains(body, shareAskLine) || strings.Contains(body, `href="/join`) {
		t.Fatal("a link whose maker did not choose it offers to ask")
	}
	for _, mode := range []join.Mode{join.ModeOpen, join.ModeInviteOnly, join.ModeClosed} {
		f.h.setPolicy(t, models.Settings{SignupMode: mode})
		if resp, body := guest.get("/s/" + asking + "/"); resp.StatusCode != http.StatusOK || strings.Contains(body, shareAskLine) {
			t.Errorf("%s: the album offers to ask, or is gone: %d", mode, resp.StatusCode)
		}
	}
}

func TestAlbumLinkFormOffersTheChoiceWhileRequestsAreOn(t *testing.T) {
	f := newShareFixture(t)
	const box = `name="join" value="ask"`
	post := func(form url.Values) string {
		_, body := f.ownerS.post("/a/"+f.album.Slug+"/links", form)
		return body
	}
	bad := url.Values{"lifetime": {"7"}, "label": {strings.Repeat("x", 81)}, "join": {"ask"}}
	if strings.Contains(post(bad), box) {
		t.Fatal("the choice shows while the instance takes no requests")
	}
	f.h.setPolicy(t, models.Settings{SignupMode: join.ModeRequests})
	if !strings.Contains(post(bad), box+" checked") {
		t.Fatal("a refused form loses the choice")
	}
	body := post(url.Values{"lifetime": {"7"}})
	if !strings.Contains(body, box) || strings.Contains(body, box+" checked") || strings.Contains(body, "visitors can ask to join") {
		t.Fatal("the choice must start off")
	}
	if !strings.Contains(post(url.Values{"lifetime": {"7"}, "join": {"ask"}}), "visitors can ask to join") {
		t.Fatal("the list does not mark the link")
	}
	links := f.links(t)
	if len(links) != 2 || !links[0].Asks() || links[1].Asks() || store.AlbumLinkAllowsDownload(links[0]) {
		t.Fatalf("stored links = %+v", links)
	}
}

func TestARequestFromAnAlbumLinkNamesItToAdministrators(t *testing.T) {
	f := askFixture(t)
	code := f.makeLink(t, f.ownerS, url.Values{"lifetime": {"7"}, "join": {"ask"}})
	from := f.owner.Username + "’s link to “Family &lt;b&gt;reunion&lt;/b&gt;”"
	if _, form := f.h.newSession(t).get("/join?link=" + code); !strings.Contains(form, from) {
		t.Fatalf("the form does not say where the guest came from:\n%s", form)
	}
	via := f.h.askThrough(t, "newcomer", code)
	prefix, ok := join.ParseLinkVia(via)
	if !ok || prefix != f.links(t)[0].Prefix {
		t.Fatalf("the request is recorded as %q", via)
	}
	admin := f.h.sessionFor(t, f.h.provisionAdmin("boss").ID)
	if _, queue := admin.get("/admin/requests"); !strings.Contains(queue, from) {
		t.Fatalf("the queue does not name the link:\n%s", queue)
	}
	// The album can go before an administrator answers.
	if _, err := f.h.store.DB().ExecContext(t.Context(), "DELETE FROM album_links WHERE prefix = ?", prefix); err != nil {
		t.Fatal(err)
	}
	if _, queue := admin.get("/admin/requests"); !strings.Contains(queue, "newcomer") || !strings.Contains(queue, "Share link") || strings.Contains(queue, from) {
		t.Fatal("a request whose link is gone must still be answerable")
	}
}

func TestOwnerEmailNamesTheAlbumLink(t *testing.T) {
	h, admin := joinHarness(t, mailQueued)
	if _, err := h.store.DB().ExecContext(t.Context(), `UPDATE users SET email = 'boss@example.com', email_verified = 1 WHERE id = ?`, admin.ID); err != nil {
		t.Fatal(err)
	}
	album, err := h.store.CreateAlbum(t.Context(), admin.ID, store.AlbumInput{Title: "Lake trip", Visibility: models.VisibilityPrivate, Access: models.AlbumAccessMembers})
	if err != nil {
		t.Fatal(err)
	}
	created, err := h.srv.shareLinks.Create(t.Context(), sharelink.Request{Member: admin.ID, Item: store.AlbumLinkItem(album.ID), Lifetime: sharelink.DefaultLifetime(), Include: []string{sharelink.IncludeAsk}})
	if err != nil {
		t.Fatal(err)
	}
	h.askThrough(t, "newcomer", created.Token)
	h.srv.waitBackground()
	if sent := h.mailer.sent(); len(sent) != 1 || !strings.Contains(sent[0].Body, "They came from boss’s link to “Lake trip”.") || strings.Contains(sent[0].Body, created.Token) {
		t.Fatalf("the owner email = %+v", sent)
	}
}

// Nothing but a working link whose maker chose it counts, and the request
// page never shows a visitor what a dead link led to.
func TestOnlyAWorkingAskingAlbumLinkCounts(t *testing.T) {
	f := askFixture(t)
	plain := f.makeLink(t, f.ownerS, url.Values{"lifetime": {"7"}})
	revoked := f.makeLink(t, f.ownerS, url.Values{"lifetime": {"7"}, "join": {"ask"}})
	id := f.links(t)[0].ID
	if resp, body := f.ownerS.post("/a/"+f.album.Slug+"/links/"+strconv.FormatInt(id, 10)+"/revoke", url.Values{}); resp.StatusCode != http.StatusOK {
		t.Fatalf("revoke = %d: %s", resp.StatusCode, body)
	}
	guest := f.h.newSession(t)
	for name, code := range map[string]string{"plain": plain, "revoked": revoked, "an id": join.LinkVia(f.links(t)[0].Prefix), "markup": `"><script>alert(1)</script>`,
		"sql": "' OR 1=1 --", "bidi": "shr_\u202e", "long": strings.Repeat("a", 5000)} {
		resp, body := guest.get("/join?link=" + url.QueryEscape(code))
		if resp.StatusCode != http.StatusOK || strings.Contains(body, "You came from") || strings.Contains(body, "reunion") || strings.Contains(body, "<script>alert") || strings.Contains(body, `name="link"`) {
			t.Errorf("%s: GET /join = %d and shows the link", name, resp.StatusCode)
		}
	}
	for i, code := range []string{plain, revoked, join.LinkVia(f.links(t)[0].Prefix)} {
		if via := f.h.askThrough(t, "asker"+strconv.Itoa(i), code); via != "form" {
			t.Errorf("request %d is recorded as %q", i, via)
		}
	}
}

func TestAlbumLinkStoreKeepsEachChoice(t *testing.T) {
	f := inviterFixture(t)
	links := f.h.srv.shareLinks
	request := sharelink.Request{Member: f.owner.ID, Item: store.AlbumLinkItem(f.album.ID), Lifetime: sharelink.DefaultLifetime()}
	for _, include := range [][]string{nil, {"download"}, {"ask"}, {"ask", "download"}, {"invite:1"}, {"download", "invite:25"}} {
		request.Include = include
		created, err := links.Create(t.Context(), request)
		if err != nil {
			t.Fatal(err)
		}
		stored, err := f.h.store.AlbumLinkByPrefix(t.Context(), created.Link.Prefix)
		if err != nil || stored.Asks() != created.Link.Asks() || stored.Places() != created.Link.Places() || store.AlbumLinkAllowsDownload(stored) != store.AlbumLinkAllowsDownload(created.Link) {
			t.Errorf("%v came back as %v, %v", include, stored.Include, err)
		}
	}
	for _, include := range [][]string{{"ask", "ask"}, {"asks"}, {"h:1"}, {"ask", "invite:1"}, {"invite:1", "invite:2"}, {"invite:26"}, {"invite:0"}, {"download", "download"}} {
		request.Include = include
		// Past comfylib's own checks, as a mistaken caller would.
		minted := store.AlbumLinkScheme.New()
		now := time.Now().UTC().Truncate(time.Second)
		link := sharelink.Link{Item: request.Item, Member: request.Member, Key: minted.Key, Include: include, Created: now, Expires: now.AddDate(0, 0, 7)}
		if _, err := f.h.store.AlbumLinks().Create(t.Context(), link, store.AlbumLinkLimits(request.Item)); !errors.Is(err, sharelink.ErrInclude) {
			t.Errorf("%v was stored", include)
		}
	}
	if _, err := f.h.store.AlbumLinkByPrefix(t.Context(), "nosuchprefix"); !errors.Is(err, store.ErrNotFound) {
		t.Error("an unknown prefix returned a link")
	}
}

// inviterFixture is the share fixture with the album's owner allowed to
// invite people, on an instance that is by invitation.
func inviterFixture(t *testing.T) shareFixture {
	t.Helper()
	f := newShareFixture(t)
	f.h.setPolicy(t, models.Settings{SignupMode: join.ModeInviteOnly})
	if err := f.h.store.SetLinkPlaces(t.Context(), true); err != nil {
		t.Fatal(err)
	}
	if err := f.h.store.SetUserInvitePermission(t.Context(), f.owner.ID, true); err != nil {
		t.Fatal(err)
	}
	return f
}

// registerByLink makes an account from a fresh browser with an invitation code.
func (h *harness) registerByLink(t *testing.T, username, code string) int {
	t.Helper()
	s := h.newSession(t)
	s.get("/register?invite=" + url.QueryEscape(code))
	resp, _ := s.post("/register", url.Values{"invite": {code}, "username": {username}, "password": {joinPassword}})
	return resp.StatusCode
}

func TestAnAlbumLinkLetsTheFirstPeopleJoin(t *testing.T) {
	f := inviterFixture(t)
	code := f.makeLink(t, f.ownerS, url.Values{"lifetime": {"7"}, "join": {"invite"}, "places": {"2"}})
	guest := f.h.newSession(t)
	page := func() string { _, body := guest.get("/s/" + code + "/"); return body }
	if !strings.Contains(page(), shareAskLine+` <a href="/register?invite=`+code+`">Join</a>`) {
		t.Fatalf("the album does not offer to join:\n%s", page())
	}
	if _, form := guest.get("/register?invite=" + code); !strings.Contains(form, `value="`+code+`"`) {
		t.Fatal("the register form does not carry the link")
	}
	if _, panel := f.ownerS.post("/a/"+f.album.Slug+"/links", url.Values{"lifetime": {"1"}}); !strings.Contains(panel, "lets 2 people join") {
		t.Fatal("the links list does not say how many can join")
	}
	if _, list := f.ownerS.get("/invites"); !strings.Contains(list, "Share link to Family") || !strings.Contains(list, "0 of 2") {
		t.Fatal("the places are not listed under Invitations")
	}
	// A taken name costs no place.
	if got := f.h.registerByLink(t, f.owner.Username, code); got != http.StatusConflict {
		t.Fatalf("a taken username = %d", got)
	}
	for _, name := range []string{"first", "second"} {
		if got := f.h.registerByLink(t, name, code); got != http.StatusSeeOther {
			t.Fatalf("%s = %d", name, got)
		}
		user, err := f.h.store.UserByUsername(t.Context(), name)
		if err != nil || user.Role != models.RoleMember || user.Pending || user.InvitedBy == nil || *user.InvitedBy != f.owner.ID {
			t.Fatalf("%s = %+v, %v", name, user, err)
		}
	}
	if got := f.h.registerByLink(t, "third", code); got != http.StatusForbidden {
		t.Fatalf("a third person = %d", got)
	}
	if body := page(); strings.Contains(body, shareAskLine) || !strings.Contains(body, "reunion") {
		t.Fatal("a full link must show the album and offer no place")
	}
}

func TestOnlyAnInviterCanOfferPlaces(t *testing.T) {
	f := newShareFixture(t)
	f.h.setPolicy(t, models.Settings{SignupMode: join.ModeInviteOnly})
	if err := f.h.store.SetLinkPlaces(t.Context(), true); err != nil {
		t.Fatal(err)
	}
	const box = `name="join" value="invite"`
	post := func(form url.Values) (int, string) {
		resp, body := f.ownerS.post("/a/"+f.album.Slug+"/links", form)
		return resp.StatusCode, body
	}
	if status, body := post(url.Values{"lifetime": {"7"}, "join": {"invite"}}); status != http.StatusForbidden || strings.Contains(body, box) || len(f.links(t)) != 0 {
		t.Fatalf("a member without permission = %d, %d links", status, len(f.links(t)))
	}
	if err := f.h.store.SetUserInvitePermission(t.Context(), f.owner.ID, true); err != nil {
		t.Fatal(err)
	}
	for name, form := range map[string]url.Values{
		"none": {"join": {"invite"}, "places": {"0"}}, "too many": {"join": {"invite"}, "places": {"26"}}, "twice": {"join": {"invite", "ask"}},
		"too long": {"join": {"invite"}, "lifetime": {"90"}},
	} {
		if !form.Has("lifetime") {
			form.Set("lifetime", "7")
		}
		if status, body := post(form); status != http.StatusUnprocessableEntity || !strings.Contains(body, box) {
			t.Errorf("%s = %d", name, status)
		}
	}
	var left int
	if err := f.h.store.DB().QueryRowContext(t.Context(), "SELECT COUNT(*) FROM invites").Scan(&left); err != nil || left != 0 || len(f.links(t)) != 0 {
		t.Fatalf("refused forms left %d invitations and %d links, %v", left, len(f.links(t)), err)
	}
	if status, _ := post(url.Values{"lifetime": {"30"}, "join": {"invite"}, "places": {"25"}}); status != http.StatusOK {
		t.Fatalf("the most a member may offer = %d", status)
	}
}

func TestAlbumLinkPlacesEnd(t *testing.T) {
	for name, end := range map[string]string{
		"revoked":    "UPDATE album_links SET revoked_at = created_at",
		"deleted":    "DELETE FROM album_links",
		"expired":    "UPDATE invites SET expires_at = 1",
		"invitation": "UPDATE invites SET revoked_at = 1",
		"disabled":   "UPDATE users SET disabled = 1 WHERE can_invite = 1",
	} {
		t.Run(name, func(t *testing.T) {
			f := inviterFixture(t)
			code := f.makeLink(t, f.ownerS, url.Values{"lifetime": {"7"}, "join": {"invite"}})
			if _, err := f.h.store.DB().ExecContext(t.Context(), end); err != nil {
				t.Fatal(err)
			}
			if got := f.h.registerByLink(t, "late", code); got != http.StatusForbidden {
				t.Errorf("joining = %d", got)
			}
			if _, body := f.h.newSession(t).get("/s/" + code + "/"); strings.Contains(body, shareAskLine) {
				t.Error("the page still offers a place")
			}
		})
	}
	t.Run("permission taken away", func(t *testing.T) {
		f := inviterFixture(t)
		code := f.makeLink(t, f.ownerS, url.Values{"lifetime": {"7"}, "join": {"invite"}})
		if err := f.h.store.SetUserInvitePermission(t.Context(), f.owner.ID, false); err != nil {
			t.Fatal(err)
		}
		if got := f.h.registerByLink(t, "late", code); got != http.StatusForbidden {
			t.Errorf("joining = %d", got)
		}
		if resp, body := f.h.newSession(t).get("/s/" + code + "/"); resp.StatusCode != http.StatusOK || strings.Contains(body, shareAskLine) {
			t.Error("the album must stay and offer no place")
		}
	})
	t.Run("sign-up closed", func(t *testing.T) {
		f := inviterFixture(t)
		code := f.makeLink(t, f.ownerS, url.Values{"lifetime": {"7"}, "join": {"invite"}})
		f.h.setPolicy(t, models.Settings{SignupMode: join.ModeClosed})
		if got := f.h.registerByLink(t, "late", code); got != http.StatusForbidden {
			t.Errorf("joining = %d", got)
		}
		if _, body := f.h.newSession(t).get("/s/" + code + "/"); strings.Contains(body, shareAskLine) {
			t.Error("the page offers a place while sign-up is closed")
		}
	})
}

// Links that only show an album, or only let people ask, are no invitation.
func TestOtherAlbumLinksAdmitNobody(t *testing.T) {
	f := inviterFixture(t)
	plain := f.makeLink(t, f.ownerS, url.Values{"lifetime": {"7"}})
	asking := f.makeLink(t, f.ownerS, url.Values{"lifetime": {"7"}, "join": {"ask"}})
	for _, code := range []string{plain, asking, asking[:20], "shr_", "' OR 1=1 --"} {
		if got := f.h.registerByLink(t, "sneaky", code); got != http.StatusForbidden {
			t.Errorf("code %q = %d", code, got)
		}
	}
}

func TestAlbumLinkPlacesHoldUnderARace(t *testing.T) {
	f := inviterFixture(t)
	f.makeLink(t, f.ownerS, url.Values{"lifetime": {"7"}, "join": {"invite"}, "places": {"3"}})
	invite, err := f.h.store.AlbumLinkInvite(t.Context(), f.links(t)[0].ID)
	if err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	var admitted atomic.Int32
	for i := range 12 {
		wg.Go(func() {
			if _, err := f.h.store.RegisterWithInvite(t.Context(), store.NewUser{Username: "racer" + strconv.Itoa(i), PasswordHash: "x", Role: models.RoleMember}, invite.ID); err == nil {
				admitted.Add(1)
			}
		})
	}
	wg.Wait()
	if admitted.Load() != 3 {
		t.Fatalf("%d people got in on 3 places", admitted.Load())
	}
}

func TestLinkPlacesSwitch(t *testing.T) {
	f := newShareFixture(t)
	f.h.setPolicy(t, models.Settings{SignupMode: join.ModeInviteOnly})
	if err := f.h.store.SetUserInvitePermission(t.Context(), f.owner.ID, true); err != nil {
		t.Fatal(err)
	}
	const route, box = "/admin/share-links/joining", `name="join" value="invite"`
	offer := url.Values{"lifetime": {"7"}, "join": {"invite"}}
	// Off on a new instance: not offered, and refused if asked for anyway.
	resp, body := f.ownerS.post("/a/"+f.album.Slug+"/links", offer)
	if resp.StatusCode != http.StatusConflict || strings.Contains(body, box) || len(f.links(t)) != 0 {
		t.Fatalf("offered places while off: %d", resp.StatusCode)
	}
	if resp, _ := f.ownerS.post(route, url.Values{"enabled": {"1"}}); resp.StatusCode != http.StatusForbidden {
		t.Fatalf("a member turned it on: %d", resp.StatusCode)
	}
	if err := f.h.store.SetUserRole(t.Context(), f.owner.ID, models.RoleAdmin); err != nil {
		t.Fatal(err)
	}
	flip := func(form url.Values) {
		t.Helper()
		if resp, _ := f.ownerS.post(route, form); resp.StatusCode != http.StatusSeeOther {
			t.Fatalf("saving the switch = %d", resp.StatusCode)
		}
	}
	flip(url.Values{"enabled": {"1"}})
	if _, page := f.ownerS.get("/admin/share-links"); strings.Count(page, `value="1" checked`) != 2 || !strings.Contains(page, `action="`+route+`"`) {
		t.Fatal("the admin page does not show both switches on")
	}
	resp, _ = f.ownerS.post(route, url.Values{"enabled": {"1"}})
	_, page := f.ownerS.get(resp.Header.Get("Location"))
	if notice := strings.Index(page, "can now make links that let people join"); notice < 0 || notice > strings.Index(page, `id="share-links-switch"`) || strings.Count(page, "can now make links") != 1 {
		t.Fatal("the saved message must show once, above both switches")
	}
	code := f.makeLink(t, f.ownerS, offer)
	flip(url.Values{})
	if _, body := f.h.newSession(t).get("/s/" + code + "/"); !strings.Contains(body, "reunion") || strings.Contains(body, shareAskLine) {
		t.Fatal("the link must show the album and offer no place")
	}
	if got := f.h.registerByLink(t, "early", code); got != http.StatusForbidden {
		t.Fatalf("joined while off: %d", got)
	}
	// Going back to the configured settings must not turn it on or off.
	flip(url.Values{"enabled": {"1"}})
	if _, err := f.h.store.ClearSettings(t.Context()); err != nil {
		t.Fatal(err)
	}
	if on, err := f.h.store.LinkPlacesEnabled(t.Context()); !on || err != nil {
		t.Fatalf("after clearing settings: %v, %v", on, err)
	}
	f.h.setPolicy(t, models.Settings{SignupMode: join.ModeInviteOnly})
	if got := f.h.registerByLink(t, "later", code); got != http.StatusSeeOther {
		t.Fatalf("joining after it came back = %d", got)
	}
}

func TestMemberShareLinkMessagesShowOnce(t *testing.T) {
	f := newShareFixture(t)
	f.makeLink(t, f.ownerS, url.Values{"lifetime": {"7"}})
	resp, _ := f.ownerS.post(fmt.Sprintf("/share-links/%d/revoke", f.links(t)[0].ID), url.Values{})
	if _, page := f.ownerS.get(resp.Header.Get("Location")); strings.Count(page, "Link revoked.") != 1 {
		t.Fatalf("the message shows %d times", strings.Count(page, "Link revoked."))
	}
}
