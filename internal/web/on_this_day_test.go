// SPDX-License-Identifier: AGPL-3.0-or-later

package web

import (
	"fmt"
	"math/rand"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"testing/quick"
	"time"

	"imvault/internal/models"
)

// seedTakenFile stores a file with its own blob, so it can carry its own
// capture date.
func seedTakenFile(t *testing.T, h *harness, owner int64, id, takenAt string, visibility models.Visibility) {
	t.Helper()
	sha := "taken-" + id
	if err := h.store.EnsureBlob(t.Context(), sha, 64, "original-"+id, "thumb-"+id, "preview-"+id, ""); err != nil {
		t.Fatal(err)
	}
	if _, err := h.store.DB().ExecContext(t.Context(), `UPDATE blobs SET taken_at = ? WHERE sha256 = ?`, takenAt, sha); err != nil {
		t.Fatal(err)
	}
	file := &models.File{ID: id, UserID: &owner, OriginalName: id + ".jpg", Ext: "jpg", Mime: "image/jpeg",
		Kind: models.KindImage, Size: 64, SHA256: sha, Visibility: visibility, CreatedAt: time.Now()}
	if err := h.store.CreateFile(t.Context(), file); err != nil {
		t.Fatal(err)
	}
}

func fileIDs(files []*models.File) []string {
	out := make([]string, len(files))
	for i, f := range files {
		out[i] = f.ID
	}
	return out
}

func TestOnThisDayFindsOnlyTheOwnersEarlierYears(t *testing.T) {
	h := newHarness(t)
	owner := h.seedUser("memories")
	other := h.seedUser("someone-else")
	seedTakenFile(t, h, owner.ID, "one-year", "2025-03-09T10:00:00", models.VisibilityPrivate)
	seedTakenFile(t, h, owner.ID, "three-years", "2023-03-09T08:30:00", models.VisibilityPublic)
	seedTakenFile(t, h, owner.ID, "three-years-later", "2023-03-09T18:00:00", models.VisibilityMembers)
	seedTakenFile(t, h, owner.ID, "this-year", "2026-03-09T09:00:00", models.VisibilityPrivate)
	seedTakenFile(t, h, owner.ID, "next-year", "2027-03-09T09:00:00", models.VisibilityPrivate)
	seedTakenFile(t, h, owner.ID, "other-day", "2025-03-10T09:00:00", models.VisibilityPrivate)
	seedTakenFile(t, h, owner.ID, "other-month", "2025-04-09T09:00:00", models.VisibilityPrivate)
	seedTakenFile(t, h, owner.ID, "unknown", "", models.VisibilityPrivate)
	seedTakenFile(t, h, owner.ID, "garbage", "03-09", models.VisibilityPrivate)
	seedTakenFile(t, h, owner.ID, "trashed", "2024-03-09T09:00:00", models.VisibilityPrivate)
	if err := h.store.TrashFile(t.Context(), "trashed", owner.ID, time.Now()); err != nil {
		t.Fatal(err)
	}
	seedTakenFile(t, h, other.ID, "not-mine", "2024-03-09T09:00:00", models.VisibilityPublic)

	today := time.Date(2026, 3, 9, 23, 0, 0, 0, time.UTC)
	files, err := h.store.OnThisDay(t.Context(), owner.ID, today)
	if err != nil {
		t.Fatal(err)
	}
	if got, want := strings.Join(fileIDs(files), ","), "one-year,three-years-later,three-years"; got != want {
		t.Fatalf("got %s, want %s", got, want)
	}
	groups := groupOnThisDay(files, today.Year())
	if len(groups) != 2 || groups[0].Label() != "1 year ago" || groups[1].Label() != "3 years ago" || len(groups[1].Files) != 2 {
		t.Fatal("groups", groups)
	}
}

func TestOnThisDayBringsBackLeapDays(t *testing.T) {
	h := newHarness(t)
	owner := h.seedUser("leap")
	seedTakenFile(t, h, owner.ID, "leap-day", "2024-02-29T12:00:00", models.VisibilityPrivate)
	seedTakenFile(t, h, owner.ID, "feb-28", "2024-02-28T12:00:00", models.VisibilityPrivate)
	for _, c := range []struct {
		today time.Time
		want  string
	}{
		{time.Date(2027, 2, 28, 9, 0, 0, 0, time.UTC), "leap-day,feb-28"}, // no 29th this year
		{time.Date(2028, 2, 28, 9, 0, 0, 0, time.UTC), "feb-28"},          // the 29th comes tomorrow
		{time.Date(2028, 2, 29, 9, 0, 0, 0, time.UTC), "leap-day"},
		{time.Date(2100, 2, 28, 9, 0, 0, 0, time.UTC), "leap-day,feb-28"}, // 2100 is not a leap year
		{time.Date(2027, 3, 1, 9, 0, 0, 0, time.UTC), ""},
	} {
		files, err := h.store.OnThisDay(t.Context(), owner.ID, c.today)
		if err != nil {
			t.Fatal(err)
		}
		if got := strings.Join(fileIDs(files), ","); got != c.want {
			t.Errorf("%s: got %q, want %q", c.today.Format("2006-01-02"), got, c.want)
		}
	}
}

func TestOnThisDayIsCapped(t *testing.T) {
	h := newHarness(t)
	owner := h.seedUser("prolific")
	for i := range 20 {
		seedTakenFile(t, h, owner.ID, fmt.Sprintf("many-%02d", i), fmt.Sprintf("%04d-06-01T10:00:00", 2000+i), models.VisibilityPrivate)
	}
	files, err := h.store.OnThisDay(t.Context(), owner.ID, time.Date(2026, 6, 1, 0, 0, 0, 0, time.UTC))
	if err != nil || len(files) != 12 || files[0].ID != "many-19" {
		t.Fatal("cap or order", fileIDs(files), err)
	}
}

func TestOnThisDayInTheGallery(t *testing.T) {
	h := newHarness(t)
	owner := h.seedUser("gallery-memories")
	today := time.Now().UTC()
	seedTakenFile(t, h, owner.ID, "memory", fmt.Sprintf("%04d-%s", today.Year()-2, today.Format("01-02T15:04:05")), models.VisibilityPrivate)
	// Enough undated uploads for a second page, so ?page=2 is a real page.
	for i := range defaultPageSize {
		seedTakenFile(t, h, owner.ID, fmt.Sprintf("filler-%02d", i), "", models.VisibilityPrivate)
	}
	s := h.sessionFor(t, owner.ID)

	_, body := s.get("/gallery")
	if !strings.Contains(body, `id="on-this-day"`) || !strings.Contains(body, "2 years ago") || !strings.Contains(body, "/f/memory/thumb") {
		t.Fatal("the gallery does not open with On this day", body)
	}
	for _, path := range []string{"/gallery?q=memory", "/gallery?page=2", "/gallery?sort=taken", fmt.Sprintf("/gallery?year=%d", today.Year()-2)} {
		if _, body := s.get(path); strings.Contains(body, `id="on-this-day"`) {
			t.Errorf("%s shows On this day", path)
		}
	}
	// Another member never sees it, even on their own gallery.
	if _, body := h.sessionFor(t, h.seedUser("visitor").ID).get("/gallery"); strings.Contains(body, "memory") {
		t.Fatal("another member saw somebody's memories")
	}

	response, _ := s.post("/settings/on-this-day", url.Values{"from": {"gallery"}})
	if to, err := response.Location(); response.StatusCode != http.StatusSeeOther || err != nil || to.Path != "/gallery" {
		t.Fatal("hide", response.StatusCode, response.Header.Get("Location"))
	}
	if _, body := s.get("/gallery"); strings.Contains(body, `id="on-this-day"`) {
		t.Fatal("hidden On this day still shows")
	}
	if _, body := s.get("/settings/account"); !strings.Contains(body, `name="on_this_day" value="1" >`) {
		t.Fatal("the account page does not show the setting off")
	}
	if response, _ := s.post("/settings/on-this-day", url.Values{"on_this_day": {"1"}}); response.StatusCode != http.StatusSeeOther {
		t.Fatal("turn on", response.StatusCode)
	}
	if _, body := s.get("/gallery"); !strings.Contains(body, `id="on-this-day"`) {
		t.Fatal("On this day did not come back")
	}
}

func TestOnThisDayPreferenceRejectsAdversarialInput(t *testing.T) {
	h := newHarness(t)
	owner := h.seedUser("pref-owner")
	s := h.sessionFor(t, owner.ID)
	for _, form := range []url.Values{{"on_this_day": {"yes"}}, {"on_this_day": {"1", "1"}}, {"on_this_day": {"0"}}, {"on_this_day": {"<script>"}}} {
		if response, _ := s.post("/settings/on-this-day", form); response.StatusCode != http.StatusUnprocessableEntity {
			t.Errorf("%v: %d", form, response.StatusCode)
		}
	}
	request, err := http.NewRequest(http.MethodPost, h.server.URL+"/settings/on-this-day", strings.NewReader(""))
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	response, err := s.client.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	mustClose(t, response.Body)
	if response.StatusCode != http.StatusForbidden {
		t.Fatal("the preference changed without a CSRF token", response.StatusCode)
	}
	if on, err := h.store.OnThisDayEnabled(t.Context(), owner.ID); err != nil || !on {
		t.Fatal("refused requests changed the preference", on, err)
	}
	if _, err := h.store.DB().ExecContext(t.Context(), `INSERT INTO library_preferences (user_id, on_this_day) VALUES (?, 2)`, owner.ID); err == nil {
		t.Fatal("the schema accepted a preference that is neither on nor off")
	}
	if err := h.store.DeleteUser(t.Context(), owner.ID); err != nil {
		t.Fatal(err)
	}
	var left int
	if err := h.store.DB().QueryRowContext(t.Context(), `SELECT COUNT(*) FROM library_preferences WHERE user_id = ?`, owner.ID).Scan(&left); err != nil || left != 0 {
		t.Fatal("a deleted account kept its preference", left, err)
	}
}

func TestOnThisDayGroupingInvariants(t *testing.T) {
	property := func(years []uint16, thisYear uint16) bool {
		now := int(thisYear%300) + 1900
		var files []*models.File
		for i, y := range years {
			files = append(files, &models.File{ID: fmt.Sprint(i), TakenAt: fmt.Sprintf("%04d-01-01T00:00:00", int(y)%400+1800)})
		}
		// The store hands them over newest year first.
		for i := 1; i < len(files); i++ {
			for j := i; j > 0 && files[j].TakenAt > files[j-1].TakenAt; j-- {
				files[j], files[j-1] = files[j-1], files[j]
			}
		}
		groups := groupOnThisDay(files, now)
		kept, total := 0, 0
		for _, f := range files {
			if f.TakenAt[:4] < fmt.Sprintf("%04d", now) {
				kept++
			}
		}
		for i, g := range groups {
			if g.Year >= now || g.YearsAgo != now-g.Year || g.YearsAgo < 1 || len(g.Files) == 0 {
				return false
			}
			if i > 0 && g.Year >= groups[i-1].Year {
				return false
			}
			for _, f := range g.Files {
				if f.TakenAt[:4] != fmt.Sprintf("%04d", g.Year) {
					return false
				}
			}
			total += len(g.Files)
		}
		return total == kept
	}
	if err := quick.Check(property, &quick.Config{MaxCount: 1000, Rand: rand.New(rand.NewSource(3))}); err != nil {
		t.Fatal(err)
	}
	if groups := groupOnThisDay([]*models.File{{TakenAt: ""}, {TakenAt: "abcd-01-01"}, {TakenAt: "0000-01-01"}}, 2026); len(groups) != 0 {
		t.Fatal("unreadable dates were grouped", groups)
	}
}
