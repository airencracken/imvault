// SPDX-License-Identifier: AGPL-3.0-or-later

package store

import (
	"testing"
	"time"

	"github.com/airencracken/comfylib/sharelink"

	"imvault/internal/models"
)

// The invitation list must not go on showing a dead link's places as open.
func TestRevokingALinkEndsItsInvitation(t *testing.T) {
	s, _ := newTestStore(t)
	admin, err := s.CreateUser(t.Context(), NewUser{Username: "admin", PasswordHash: "x", Role: models.RoleAdmin})
	if err != nil {
		t.Fatal(err)
	}
	album, err := s.CreateAlbum(t.Context(), admin.ID, AlbumInput{Title: "Trip", Visibility: models.VisibilityPrivate, Access: models.AlbumAccessOwner})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.SetLinkPlaces(t.Context(), true); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC().Truncate(time.Second)
	link, err := s.AlbumLinks().Create(t.Context(), sharelink.Link{Item: AlbumLinkItem(album.ID), Member: admin.ID, Key: AlbumLinkScheme.New().Key,
		Include: []string{sharelink.IncludeInvite(4)}, Created: now, Expires: now.AddDate(0, 3, 0)}, sharelink.DefaultLimits())
	if err != nil {
		t.Fatal(err)
	}
	invite, err := s.AlbumLinkInvite(t.Context(), link.ID)
	if err != nil || invite.MaxUses != 4 || invite.Label != "Share link to Trip" || !invite.Usable(now) || !invite.ExpiresAt.Equal(link.Expires) {
		t.Fatalf("invitation = %+v, %v", invite, err)
	}
	if ok, err := s.AlbumLinks().Revoke(t.Context(), link.ID, admin.ID, now); !ok || err != nil {
		t.Fatal(ok, err)
	}
	if invite, err = s.AlbumLinkInvite(t.Context(), link.ID); err != nil || !invite.Revoked() {
		t.Fatalf("after revoking the link: %+v, %v", invite, err)
	}
}
