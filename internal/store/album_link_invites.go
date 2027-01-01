// SPDX-License-Identifier: AGPL-3.0-or-later

package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/airencracken/comfylib/sharelink"

	"imvault/internal/invites"
	"imvault/internal/models"
)

// Why a share link that lets people join was refused.
var (
	ErrLinkInviter     = errors.New("this account may not invite people")
	ErrLinkPlacesOff   = errors.New("links that let people join straight away are turned off")
	ErrLinkInviteTerms = errors.New("a link from a member can let people join for at most 30 days")
)

// inviteByLink makes the invitation of a link that lets people join straight
// away, in the transaction that stores the link. Nobody ever holds its code:
// the link stands in for it. The issuer's permission and limits are the ones
// CreateInvite applies.
func inviteByLink(ctx context.Context, tx *sql.Tx, link sharelink.Link, albumID int64) error {
	places := link.Places()
	if places == 0 {
		return nil
	}
	on, err := linkPlacesEnabled(ctx, tx)
	if err != nil {
		return err
	}
	if !on {
		return ErrLinkPlacesOff
	}
	role, err := inviteIssuerRole(ctx, tx, link.Member)
	if errors.Is(err, ErrNotFound) {
		return ErrLinkInviter
	}
	if err != nil {
		return err
	}
	if role != models.RoleAdmin && (places > MaxDelegatedInviteUses || link.Expires.Sub(link.Created) > MaxDelegatedInviteLifetime) {
		return ErrLinkInviteTerms
	}
	var title string
	if err := tx.QueryRowContext(ctx, `SELECT title FROM albums WHERE id = ?`, albumID).Scan(&title); err != nil {
		return mapErr(err)
	}
	code := invites.Generate()
	if _, err := tx.ExecContext(ctx, `
		INSERT INTO invites (prefix, code_hash, label, created_by, created_at, expires_at, max_uses, album_link_id)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
		code.Prefix, code.Hash, models.Truncate("Share link to "+title, 64), link.Member, link.Created.Unix(), link.Expires.Unix(), places, link.ID); err != nil {
		return fmt.Errorf("insert link invitation: %w", err)
	}
	return nil
}

// AlbumLinkInvite returns the invitation tied to a share link, in any state,
// or ErrNotFound for a link that lets nobody join.
func (s *Store) AlbumLinkInvite(ctx context.Context, linkID int64) (*models.Invite, error) {
	inv, err := scanInvite(s.db.QueryRowContext(ctx, `SELECT `+inviteColumns+`
		FROM invites i LEFT JOIN users u ON u.id = i.created_by
		WHERE i.album_link_id = ?`, linkID))
	if err != nil {
		return nil, mapErr(err)
	}
	return inv, nil
}

// AlbumLinkInviteUsable reports whether a link still has a place, and the
// administrators let links admit people.
func (s *Store) AlbumLinkInviteUsable(ctx context.Context, linkID int64, at time.Time) (bool, error) {
	if on, err := s.LinkPlacesEnabled(ctx); err != nil || !on {
		return false, err
	}
	inv, err := s.AlbumLinkInvite(ctx, linkID)
	if errors.Is(err, ErrNotFound) {
		return false, nil
	}
	return err == nil && inv.Usable(at), err
}
