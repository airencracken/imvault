// SPDX-License-Identifier: AGPL-3.0-or-later

package web

import (
	"context"
	"errors"
	"net/url"
	"time"

	"github.com/airencracken/comfylib/join"
	"github.com/airencracken/comfylib/sharelink"

	"imvault/internal/models"
	"imvault/internal/store"
)

// A share link can also let its guests ask to join, or join straight away.
// Whoever makes the link chooses, each time.
//
// Asking needs an instance that takes requests, and an administrator still
// answers each one. The request keeps the link's public prefix, and the queue
// looks up whose link it was.
//
// Joining straight away is for accounts that may invite people. Such a link
// has an ordinary invitation tied to it, with a use for each place, and the
// link's code works wherever an invitation's does. An administrator has to
// allow it first, and turning it off stops links already out there.

// shareJoinLine is the line at the foot of a shared album, or nil when the
// link's maker chose neither or it would not work now.
func (s *Server) shareJoinLine(ctx context.Context, link *guestLink) (*sharelink.JoinLine, error) {
	const text = "Want to share photos here too?"
	switch {
	case link.Places() > 0:
		if !s.signupMode().AdmitsInvitations() {
			return nil, nil
		}
		open, err := s.store.AlbumLinkInviteUsable(ctx, link.ID, time.Now())
		if err != nil || !open {
			return nil, err
		}
		return &sharelink.JoinLine{Text: text, Label: "Join", URL: "/register?" + url.Values{"invite": {link.Code}}.Encode()}, nil
	case link.Asks():
		open, err := s.joinRequests.Open(ctx)
		if err != nil || !open {
			return nil, err
		}
		return &sharelink.JoinLine{Text: text, Label: "Ask to join", URL: joinPrefix + "?" + url.Values{join.FieldLink: {link.Code}}.Encode()}, nil
	}
	return nil, nil
}

// joinChoice is what the account may offer on a share link right now.
func (s *Server) joinChoice(ctx context.Context, user *models.User, chosen string) sharelink.JoinChoice {
	mode := s.signupMode()
	places, err := s.store.LinkPlacesEnabled(ctx)
	if err != nil {
		// Making the link checks again, so leaving the choice out is enough.
		s.log.Error("share link: read the joining setting", "error", err)
	}
	return sharelink.JoinChoice{
		Ask:    mode == join.ModeRequests,
		Invite: places && (user.IsAdmin() || user.CanInvite) && mode.AdmitsInvitations(),
		Chosen: chosen,
	}
}

// linkInvite returns the invitation a working share link's code stands for,
// or nil for anything else. The caller checks that it has a use left.
func (s *Server) linkInvite(ctx context.Context, code string) *models.Invite {
	link, err := s.shareLinks.Resolve(ctx, code)
	if err != nil {
		if !errors.Is(err, sharelink.ErrUnavailable) {
			s.log.Error("admit: look up share link", "error", err)
		}
		return nil
	}
	if on, err := s.store.LinkPlacesEnabled(ctx); err != nil || !on {
		if err != nil {
			s.log.Error("admit: read the joining setting", "error", err)
		}
		return nil
	}
	found, err := s.store.AlbumLinkInvite(ctx, link.ID)
	if err != nil {
		if !errors.Is(err, store.ErrNotFound) {
			s.log.Error("admit: look up a share link's invitation", "error", err)
		}
		return nil
	}
	return found
}

// shareLinkSource looks up the share link somebody asking to join came from.
// A link that no longer works, or never let guests ask, counts for nothing.
func (s *Server) shareLinkSource(ctx context.Context, code string) (join.Source, error) {
	link, err := s.shareLinks.Resolve(ctx, code)
	if errors.Is(err, sharelink.ErrUnavailable) || err == nil && !link.Asks() {
		return join.Source{}, join.ErrNotFound
	}
	if err != nil {
		return join.Source{}, err
	}
	via := join.LinkVia(link.Prefix)
	from, err := s.linkFrom(ctx, via)
	if err != nil {
		return join.Source{}, err
	}
	if from == "" {
		return join.Source{}, join.ErrNotFound
	}
	return join.Source{Via: via, Text: from}, nil
}

// linkFrom names the share link a request came from by its maker and album,
// or returns nothing for another source or a link that is gone. The title is
// quoted, so it cannot pass for Imvault's own words.
func (s *Server) linkFrom(ctx context.Context, via string) (string, error) {
	prefix, ok := join.ParseLinkVia(via)
	if !ok {
		return "", nil
	}
	link, err := s.store.AlbumLinkByPrefix(ctx, prefix)
	if errors.Is(err, store.ErrNotFound) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	extra, err := s.store.AlbumLinkContextFor(ctx, []sharelink.Link{link})
	if err != nil {
		return "", err
	}
	albumID, _ := store.AlbumLinkAlbum(link.Item)
	album, maker := extra.Albums[albumID], extra.Creators[link.Member]
	if album == nil || maker == "" {
		return "", nil
	}
	return maker + "’s link to “" + album.Title + "”", nil
}

// requestLabels names the share links waiting requests came from. A link
// that cannot be read is left to the queue's own wording.
func (s *Server) requestLabels(ctx context.Context, requests []join.Request) map[string]string {
	labels := map[string]string{}
	for _, r := range requests {
		from, err := s.linkFrom(ctx, r.Via)
		if err != nil {
			s.log.Error("admin: name a request's share link", "error", err)
		}
		if from != "" {
			labels[r.Via] = from
		}
	}
	return labels
}
