// SPDX-License-Identifier: AGPL-3.0-or-later

// Package scaleseed fills a migrated database with a library the size of a
// busy instance: tens of thousands of files across several members, with
// albums, tags, capture dates, duplicates, trash and share links. The scale
// tests use it to check query plans and page timings. It writes rows directly,
// because going through uploads would take minutes, and it is deterministic
// for a given seed so two runs can be compared.
package scaleseed

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"fmt"
	"math/rand/v2"
	"strings"
	"time"

	"imvault/internal/photolook"
	"imvault/internal/picturenet"
	"imvault/internal/pictures"
	"imvault/internal/store"
)

// Options sizes the library.
type Options struct {
	Members         int
	Files           int
	AlbumsPerMember int
	TagsPerMember   int
	Seed            uint64
	// Now anchors upload times and the share link's lifetime.
	Now time.Time
}

// Defaults is the library the scale tests use: 50,000 files over eight
// members, one of whom holds 40% of them.
func Defaults() Options {
	return Options{Members: 8, Files: 50_000, AlbumsPerMember: 50, TagsPerMember: 40, Seed: 1, Now: time.Now().UTC()}
}

// Member is a seeded account.
type Member struct {
	ID       int64
	Username string
}

// Album is a seeded album.
type Album struct {
	ID    int64
	Slug  string
	Owner int64
	Files int
}

// Fixture names the seeded things a test wants to visit.
type Fixture struct {
	Members []Member
	// Heavy owns the largest share of the library.
	Heavy Member
	// Light is a member with an ordinary library who did not make Shared.
	Light Member
	// BigAlbum is Heavy's largest album, with a share link.
	BigAlbum Album
	// SmallAlbum is one of Heavy's albums with a handful of files.
	SmallAlbum Album
	// SharedAlbum is visible to members and holds files from several
	// accounts; Heavy owns it.
	SharedAlbum Album
	// LinkCode opens BigAlbum without an account.
	LinkCode string
	// DuplicateFile is one of Heavy's files that has copies.
	DuplicateFile string
	// TagSlug is one of Heavy's tags.
	TagSlug  string
	Files    int
	Albums   int
	FileTags int
	Links    int
}

// Seed writes the library. The database must already be migrated and empty
// of members.
func Seed(ctx context.Context, db *sql.DB, opt Options) (*Fixture, error) {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	s := &seeder{ctx: ctx, tx: tx, opt: opt, rng: rand.New(rand.NewPCG(opt.Seed, opt.Seed^0x9e3779b97f4a7c15)), fx: &Fixture{}}
	if err := s.run(); err != nil {
		_ = tx.Rollback()
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return s.fx, nil
}

type seeder struct {
	ctx context.Context
	tx  *sql.Tx
	opt Options
	rng *rand.Rand
	fx  *Fixture
	// owned lists each member's live file ids in upload order.
	owned map[int64][]string
}

func (s *seeder) exec(query string, args ...any) (sql.Result, error) {
	return s.tx.ExecContext(s.ctx, query, args...)
}

func (s *seeder) run() error {
	steps := []func() error{s.members, s.files, s.looks, s.tags, s.albums, s.links, s.favorites}
	for _, step := range steps {
		if err := step(); err != nil {
			return err
		}
	}
	return nil
}

// looks gives every photo a look of its own, except that one in fifty is near
// the one before it, and one in fifty is blurry.
func (s *seeder) looks() error {
	insert, err := s.tx.PrepareContext(s.ctx, `INSERT INTO photo_looks (sha256, preview_key, version, hash, grid, sharp)
		SELECT sha256, preview_key, ?, ?, ?, ? FROM blobs WHERE rowid = ?`)
	if err != nil {
		return err
	}
	defer func() { _ = insert.Close() }()
	var blobs int
	if err := s.tx.QueryRowContext(s.ctx, "SELECT max(rowid) FROM blobs").Scan(&blobs); err != nil {
		return err
	}
	grid := make([]byte, photolook.GridSize)
	hash := s.rng.Uint64()
	for row := 1; row <= blobs; row++ {
		if s.rng.IntN(50) == 0 {
			hash ^= 1 << s.rng.IntN(64)
		} else {
			hash = s.rng.Uint64()
			for i := range grid {
				grid[i] = uint8(s.rng.IntN(256))
			}
		}
		sharp := 0.5 + s.rng.Float64()/2
		if s.rng.IntN(50) == 0 {
			sharp = 0.3
		}
		if _, err := insert.ExecContext(s.ctx, photolook.Version, int64(hash), grid, sharp, row); err != nil {
			return fmt.Errorf("seed look: %w", err)
		}
	}
	return s.sights(blobs)
}

// sights gives every photo a meaning of its own, and one in four a face.
func (s *seeder) sights(blobs int) error {
	insert, err := s.tx.PrepareContext(s.ctx, `INSERT INTO photo_sights (sha256, preview_key, version, meaning)
		SELECT sha256, preview_key, ?, ? FROM blobs WHERE rowid = ?`)
	if err != nil {
		return err
	}
	defer func() { _ = insert.Close() }()
	meaning := make([]byte, picturenet.Size)
	for row := 1; row <= blobs; row++ {
		for i := range meaning {
			meaning[i] = uint8(s.rng.IntN(256))
		}
		if _, err := insert.ExecContext(s.ctx, pictures.Version, meaning, row); err != nil {
			return fmt.Errorf("seed sight: %w", err)
		}
	}
	_, err = s.exec(`INSERT INTO photo_faces SELECT sha256, 0, 0.1, 0.1, 0.2, 0.2, 0.9 FROM photo_sights WHERE rowid % 4 = 0`)
	return err
}

func (s *seeder) members() error {
	created := s.opt.Now.Add(-6 * 365 * 24 * time.Hour).Unix()
	for i := 0; i < s.opt.Members; i++ {
		name := fmt.Sprintf("member%02d", i+1)
		res, err := s.exec(`INSERT INTO users (username, email, password_hash, created_at, email_verified)
			VALUES (?, ?, 'x', ?, 1)`, name, name+"@example.com", created)
		if err != nil {
			return fmt.Errorf("seed member: %w", err)
		}
		id, err := res.LastInsertId()
		if err != nil {
			return err
		}
		s.fx.Members = append(s.fx.Members, Member{ID: id, Username: name})
	}
	s.fx.Heavy, s.fx.Light = s.fx.Members[0], s.fx.Members[len(s.fx.Members)-1]
	return nil
}

// ownerFor puts 40% of the library with the first member and spreads the rest.
func (s *seeder) ownerFor(i int) Member {
	if i%5 < 2 {
		return s.fx.Heavy
	}
	return s.fx.Members[1+s.rng.IntN(len(s.fx.Members)-1)]
}

func (s *seeder) visibility() string {
	switch n := s.rng.IntN(100); {
	case n < 50:
		return "private"
	case n < 85:
		return "members"
	default:
		return "public"
	}
}

func (s *seeder) takenAt() string {
	if s.rng.IntN(100) < 15 {
		return ""
	}
	year := 2010 + s.rng.IntN(17)
	day := time.Date(year, time.January, 1, 0, 0, 0, 0, time.UTC).AddDate(0, 0, s.rng.IntN(366))
	return day.Add(time.Duration(s.rng.IntN(86400)) * time.Second).Format("2006-01-02T15:04:05")
}

// details stands in for the camera details a real photo carries, so reading a
// blob row costs what it does on a real instance.
var details = `{"camera":{"make":"Example","model":"Model 7","lens":"24-70mm"},"exposure":"1/250","notes":"` +
	strings.Repeat("x", 900) + `"}`

var words = []string{"beach", "harbor", "garden", "birthday", "mountain", "kitchen", "screenshot", "receipt",
	"forest", "concert", "picnic", "snow", "market", "bridge", "train", "cat", "dog", "sunset", "museum", "lake"}

func (s *seeder) files() error {
	blob, err := s.tx.PrepareContext(s.ctx, `INSERT INTO blobs (sha256, size, object_key, thumb_key, preview_key, taken_at, created_at, details_json)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?)`)
	if err != nil {
		return err
	}
	defer func() { _ = blob.Close() }()
	file, err := s.tx.PrepareContext(s.ctx, `INSERT INTO files (id, user_id, original_name, description, ext, mime, size,
		width, height, sha256, visibility, created_at, expires_at, trashed_at) VALUES (?, ?, ?, ?, 'jpg', 'image/jpeg', ?, 4000, 3000, ?, ?, ?, ?, ?)`)
	if err != nil {
		return err
	}
	defer func() { _ = file.Close() }()

	s.owned = map[int64][]string{}
	start := s.opt.Now.Add(-5 * 365 * 24 * time.Hour).Unix()
	span := s.opt.Now.Unix() - start
	lastHash := map[int64]string{}
	for i := 0; i < s.opt.Files; i++ {
		owner := s.ownerFor(i)
		id := fmt.Sprintf("f%07d", i)
		created := start + span*int64(i)/int64(s.opt.Files)
		sum := sha256.Sum256([]byte(id))
		hash := hex.EncodeToString(sum[:])
		// One upload in thirty is another copy of the owner's previous file.
		if prev, ok := lastHash[owner.ID]; ok && s.rng.IntN(30) == 0 {
			hash = prev
		} else {
			size := int64(200_000 + s.rng.IntN(4_000_000))
			if _, err := blob.ExecContext(s.ctx, hash, size, "orig/"+hash+".jpg", "thumb/"+hash+".jpg",
				"preview/"+hash+".jpg", s.takenAt(), created, details); err != nil {
				return fmt.Errorf("seed blob: %w", err)
			}
			if owner.ID == s.fx.Heavy.ID && s.fx.DuplicateFile == "" {
				s.fx.DuplicateFile = id
			}
		}
		lastHash[owner.ID] = hash
		var expires, trashed any
		switch n := s.rng.IntN(100); {
		case n < 2:
			trashed = created + 3600
		case n < 3:
			expires = created + 3600
		}
		name := fmt.Sprintf("%s-%05d.jpg", words[s.rng.IntN(len(words))], i)
		description := ""
		if s.rng.IntN(10) == 0 {
			description = "A day at the " + words[s.rng.IntN(len(words))]
		}
		if _, err := file.ExecContext(s.ctx, id, owner.ID, name, description, 1_000_000, hash, s.visibility(),
			created, expires, trashed); err != nil {
			return fmt.Errorf("seed file: %w", err)
		}
		if trashed == nil && expires == nil {
			s.owned[owner.ID] = append(s.owned[owner.ID], id)
		}
	}
	s.fx.Files = s.opt.Files
	// The duplicate example must be a file with a copy: pick the hash with the
	// most copies in Heavy's library.
	return s.tx.QueryRowContext(s.ctx, `SELECT min(id) FROM files WHERE user_id = ? AND trashed_at IS NULL AND expires_at IS NULL
		GROUP BY sha256 HAVING count(*) > 1 ORDER BY count(*) DESC LIMIT 1`, s.fx.Heavy.ID).Scan(&s.fx.DuplicateFile)
}

func (s *seeder) tags() error {
	tag, err := s.tx.PrepareContext(s.ctx, `INSERT INTO tags (user_id, name, slug, created_at) VALUES (?, ?, ?, ?)`)
	if err != nil {
		return err
	}
	defer func() { _ = tag.Close() }()
	link, err := s.tx.PrepareContext(s.ctx, `INSERT OR IGNORE INTO file_tags (file_id, tag_id) VALUES (?, ?)`)
	if err != nil {
		return err
	}
	defer func() { _ = link.Close() }()
	for _, m := range s.fx.Members {
		var tagIDs []int64
		for t := 0; t < s.opt.TagsPerMember; t++ {
			name := fmt.Sprintf("%s %d", words[t%len(words)], t)
			slug := fmt.Sprintf("%s-%d", words[t%len(words)], t)
			res, err := tag.ExecContext(s.ctx, m.ID, name, slug, s.opt.Now.Unix())
			if err != nil {
				return fmt.Errorf("seed tag: %w", err)
			}
			id, err := res.LastInsertId()
			if err != nil {
				return err
			}
			tagIDs = append(tagIDs, id)
			if m.ID == s.fx.Heavy.ID && s.fx.TagSlug == "" {
				s.fx.TagSlug = slug
			}
		}
		for _, f := range s.owned[m.ID] {
			for n := s.rng.IntN(4); n > 0; n-- {
				// Skew towards the first tags, as real tagging is.
				t := tagIDs[s.rng.IntN(1+s.rng.IntN(len(tagIDs)))]
				res, err := link.ExecContext(s.ctx, f, t)
				if err != nil {
					return fmt.Errorf("seed file tag: %w", err)
				}
				if n, err := res.RowsAffected(); err == nil {
					s.fx.FileTags += int(n)
				}
			}
		}
	}
	return nil
}

func (s *seeder) albumRow(owner Member, title, visibility, access string, created int64) (Album, error) {
	slug := fmt.Sprintf("%s-%d", title, owner.ID)
	res, err := s.exec(`INSERT INTO albums (user_id, title, slug, visibility, access, created_at) VALUES (?, ?, ?, ?, ?, ?)`,
		owner.ID, title, slug, visibility, access, created)
	if err != nil {
		return Album{}, fmt.Errorf("seed album: %w", err)
	}
	id, err := res.LastInsertId()
	if err != nil {
		return Album{}, err
	}
	s.fx.Albums++
	return Album{ID: id, Slug: slug, Owner: owner.ID}, nil
}

func (s *seeder) fill(album *Album, files []string, added int64) error {
	for _, f := range files {
		if _, err := s.exec(`INSERT OR IGNORE INTO album_files (album_id, file_id, added_at) VALUES (?, ?, ?)`, album.ID, f, added); err != nil {
			return fmt.Errorf("seed album file: %w", err)
		}
		album.Files++
	}
	return nil
}

func (s *seeder) sample(files []string, n int) []string {
	if n >= len(files) {
		return files
	}
	start := s.rng.IntN(len(files) - n + 1)
	return files[start : start+n]
}

func (s *seeder) albums() error {
	created := s.opt.Now.Add(-30 * 24 * time.Hour).Unix()
	visibilities := []string{"private", "members", "public"}
	for _, m := range s.fx.Members {
		for a := 0; a < s.opt.AlbumsPerMember; a++ {
			album, err := s.albumRow(m, fmt.Sprintf("album-%02d", a), visibilities[a%3], "owner", created+int64(a))
			if err != nil {
				return err
			}
			if err := s.fill(&album, s.sample(s.owned[m.ID], s.rng.IntN(200)), created+int64(a)); err != nil {
				return err
			}
			if m.ID == s.fx.Heavy.ID && a == 1 {
				s.fx.SmallAlbum = album
			}
		}
	}
	heavy := s.fx.Heavy
	big, err := s.albumRow(heavy, "everything", "members", "owner", created+1000)
	if err != nil {
		return err
	}
	if err := s.fill(&big, s.sample(s.owned[heavy.ID], 8000), created+1000); err != nil {
		return err
	}
	s.fx.BigAlbum = big
	small, err := s.albumRow(heavy, "few", "members", "owner", created+1001)
	if err != nil {
		return err
	}
	if err := s.fill(&small, s.sample(s.owned[heavy.ID], 12), created+1001); err != nil {
		return err
	}
	s.fx.SmallAlbum = small
	shared, err := s.albumRow(heavy, "together", "members", "members", created+1002)
	if err != nil {
		return err
	}
	for _, m := range s.fx.Members {
		if err := s.fill(&shared, s.sample(s.owned[m.ID], 150), created+1002); err != nil {
			return err
		}
	}
	s.fx.SharedAlbum = shared
	return nil
}

func (s *seeder) links() error {
	now := s.opt.Now.Unix()
	add := func(album Album, created, expires int64, revoked any) (string, error) {
		code := store.AlbumLinkScheme.New()
		if _, err := s.exec(`INSERT INTO album_links (album_id, created_by, prefix, code_hash, created_at, expires_at, revoked_at)
			VALUES (?, ?, ?, ?, ?, ?, ?)`, album.ID, album.Owner, code.Prefix, code.Digest, created, expires, revoked); err != nil {
			return "", fmt.Errorf("seed share link: %w", err)
		}
		s.fx.Links++
		return code.Full, nil
	}
	// Plenty of lapsed and withdrawn links, as an instance accumulates.
	for i := 0; i < 2000; i++ {
		album := s.fx.BigAlbum
		if i%2 == 0 {
			album = s.fx.SharedAlbum
		}
		var revoked any
		if i%3 == 0 {
			revoked = now - 10
		}
		if _, err := add(album, now-90*86400, now-86400, revoked); err != nil {
			return err
		}
	}
	code, err := add(s.fx.BigAlbum, now-60, now+7*86400, nil)
	s.fx.LinkCode = code
	return err
}

func (s *seeder) favorites() error {
	for _, m := range s.fx.Members {
		for _, f := range s.sample(s.owned[m.ID], 300) {
			if _, err := s.exec(`INSERT OR IGNORE INTO favorites (user_id, file_id, created_at) VALUES (?, ?, ?)`, m.ID, f, s.opt.Now.Unix()); err != nil {
				return fmt.Errorf("seed favorite: %w", err)
			}
		}
	}
	return nil
}
