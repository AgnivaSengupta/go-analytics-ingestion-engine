// Package meta stores small, transactional data in SQLite: users, login
// sessions, sites and ingest keys. Event data lives in internal/events.
package meta

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	_ "embed"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"time"

	_ "modernc.org/sqlite"
)

//go:embed schema.sql
var schema string

var (
	ErrNotFound  = errors.New("not found")
	ErrDuplicate = errors.New("already exists")
)

type Store struct{ db *sql.DB }

type User struct {
	ID, Name, Email, PasswordHash string
}

type Site struct {
	ID        string    `json:"id"`
	Name      string    `json:"name"`
	URL       string    `json:"url"`
	CreatedAt time.Time `json:"created_at"`
}

type Key struct {
	ID        string    `json:"id"`
	Name      string    `json:"name"`
	SiteID    string    `json:"site_id"`
	KeyType   string    `json:"key_type"`
	CreatedAt time.Time `json:"created_at"`
}

// Open opens (creating if needed) the SQLite file and applies the schema.
func Open(path string) (*Store, error) {
	db, err := sql.Open("sqlite", "file:"+path+"?_pragma=journal_mode(WAL)&_pragma=busy_timeout(5000)&_pragma=foreign_keys(1)&_time_format=sqlite")
	if err != nil {
		return nil, err
	}
	// One connection serializes writers, so SQLITE_BUSY can't happen. Meta
	// traffic is light: ingest key lookups are cached in front of it.
	db.SetMaxOpenConns(1)
	if _, err := db.Exec(schema); err != nil {
		db.Close()
		return nil, fmt.Errorf("apply meta schema: %w", err)
	}
	return &Store{db: db}, nil
}

func (s *Store) Close() error { return s.db.Close() }

// Backup writes a consistent copy of the database to path.
func (s *Store) Backup(ctx context.Context, path string) error {
	_, err := s.db.ExecContext(ctx, `VACUUM INTO ?`, path)
	return err
}

// NewToken returns a random 32-byte hex secret (API keys, login sessions).
func NewToken() string {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		panic(err) // crypto/rand never fails on supported platforms
	}
	return hex.EncodeToString(b)
}

// Hash is how secrets are stored: only the SHA-256 of a token is kept.
func Hash(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}

func newID() string { return NewToken()[:16] }

func isUnique(err error) bool {
	return err != nil && strings.Contains(err.Error(), "UNIQUE constraint failed")
}

// --- users and login sessions ---

func (s *Store) CreateUser(ctx context.Context, name, email, passwordHash string) (string, error) {
	id := newID()
	_, err := s.db.ExecContext(ctx,
		`INSERT INTO users (id, name, email, password_hash) VALUES (?, ?, ?, ?)`,
		id, name, strings.ToLower(email), passwordHash)
	if isUnique(err) {
		return "", ErrDuplicate
	}
	return id, err
}

func (s *Store) UserByEmail(ctx context.Context, email string) (User, error) {
	var u User
	err := s.db.QueryRowContext(ctx,
		`SELECT id, name, email, password_hash FROM users WHERE email = ?`, strings.ToLower(email),
	).Scan(&u.ID, &u.Name, &u.Email, &u.PasswordHash)
	if errors.Is(err, sql.ErrNoRows) {
		return u, ErrNotFound
	}
	return u, err
}

// CreateSession stores a login session and returns the raw token for the cookie.
func (s *Store) CreateSession(ctx context.Context, userID string, ttl time.Duration) (string, error) {
	token := NewToken()
	_, err := s.db.ExecContext(ctx,
		`INSERT INTO login_sessions (token_hash, user_id, expires_at) VALUES (?, ?, ?)`,
		Hash(token), userID, time.Now().Add(ttl).UTC())
	return token, err
}

// UserForSession returns the user behind a live session token.
func (s *Store) UserForSession(ctx context.Context, token string) (User, error) {
	var u User
	err := s.db.QueryRowContext(ctx, `
		SELECT u.id, u.name, u.email FROM login_sessions s JOIN users u ON u.id = s.user_id
		WHERE s.token_hash = ? AND s.expires_at > ?`, Hash(token), time.Now().UTC(),
	).Scan(&u.ID, &u.Name, &u.Email)
	if errors.Is(err, sql.ErrNoRows) {
		return u, ErrNotFound
	}
	return u, err
}

func (s *Store) DeleteSession(ctx context.Context, token string) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM login_sessions WHERE token_hash = ?`, Hash(token))
	return err
}

// --- sites ---

// CreateSite creates a site and its first ingest key in one transaction.
// It returns the raw key, which is shown to the user once.
func (s *Store) CreateSite(ctx context.Context, userID, name, url string) (Site, string, error) {
	site := Site{ID: newID(), Name: name, URL: url, CreatedAt: time.Now().UTC()}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return site, "", err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx,
		`INSERT INTO sites (id, user_id, name, url, created_at) VALUES (?, ?, ?, ?, ?)`,
		site.ID, userID, name, url, site.CreatedAt); err != nil {
		return site, "", err
	}
	raw := NewToken()
	if _, err := tx.ExecContext(ctx,
		`INSERT INTO ingest_keys (id, site_id, name, key_hash) VALUES (?, ?, ?, ?)`,
		newID(), site.ID, "Default Key", Hash(raw)); err != nil {
		return site, "", err
	}
	return site, raw, tx.Commit()
}

func (s *Store) ListSites(ctx context.Context, userID string) ([]Site, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT id, name, url, created_at FROM sites WHERE user_id = ? AND deleted_at IS NULL ORDER BY created_at DESC`, userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	sites := []Site{}
	for rows.Next() {
		var st Site
		if err := rows.Scan(&st.ID, &st.Name, &st.URL, &st.CreatedAt); err != nil {
			return nil, err
		}
		sites = append(sites, st)
	}
	return sites, rows.Err()
}

// OwnsSite reports whether userID owns a live (not deleted) site.
func (s *Store) OwnsSite(ctx context.Context, userID, siteID string) (bool, error) {
	var ok bool
	err := s.db.QueryRowContext(ctx,
		`SELECT EXISTS(SELECT 1 FROM sites WHERE id = ? AND user_id = ? AND deleted_at IS NULL)`,
		siteID, userID).Scan(&ok)
	return ok, err
}

// DeleteSite soft-deletes a site and revokes its keys. Events are kept until
// retention removes them.
func (s *Store) DeleteSite(ctx context.Context, userID, siteID string) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	now := time.Now().UTC()
	res, err := tx.ExecContext(ctx,
		`UPDATE sites SET deleted_at = ? WHERE id = ? AND user_id = ? AND deleted_at IS NULL`, now, siteID, userID)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	if _, err := tx.ExecContext(ctx,
		`UPDATE ingest_keys SET revoked_at = ? WHERE site_id = ? AND revoked_at IS NULL`, now, siteID); err != nil {
		return err
	}
	return tx.Commit()
}

// --- ingest keys ---

// CreateKey adds an ingest key to a site the user owns and returns the raw key.
func (s *Store) CreateKey(ctx context.Context, userID, siteID, name string) (string, string, error) {
	ok, err := s.OwnsSite(ctx, userID, siteID)
	if err != nil {
		return "", "", err
	}
	if !ok {
		return "", "", ErrNotFound
	}
	id, raw := newID(), NewToken()
	_, err = s.db.ExecContext(ctx,
		`INSERT INTO ingest_keys (id, site_id, name, key_hash) VALUES (?, ?, ?, ?)`, id, siteID, name, Hash(raw))
	return id, raw, err
}

func (s *Store) ListKeys(ctx context.Context, userID string) ([]Key, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT k.id, k.name, k.site_id, k.created_at FROM ingest_keys k JOIN sites s ON s.id = k.site_id
		WHERE s.user_id = ? AND s.deleted_at IS NULL AND k.revoked_at IS NULL ORDER BY k.created_at`, userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	keys := []Key{}
	for rows.Next() {
		k := Key{KeyType: "public"}
		if err := rows.Scan(&k.ID, &k.Name, &k.SiteID, &k.CreatedAt); err != nil {
			return nil, err
		}
		keys = append(keys, k)
	}
	return keys, rows.Err()
}

func (s *Store) RevokeKey(ctx context.Context, userID, keyID string) error {
	res, err := s.db.ExecContext(ctx, `
		UPDATE ingest_keys SET revoked_at = ? WHERE id = ? AND revoked_at IS NULL
		AND site_id IN (SELECT id FROM sites WHERE user_id = ?)`, time.Now().UTC(), keyID, userID)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

// SiteForKey resolves a raw ingest key to its site, if the key is live and
// the site not deleted.
func (s *Store) SiteForKey(ctx context.Context, rawKey string) (string, error) {
	var siteID string
	err := s.db.QueryRowContext(ctx, `
		SELECT k.site_id FROM ingest_keys k JOIN sites s ON s.id = k.site_id
		WHERE k.key_hash = ? AND k.revoked_at IS NULL AND s.deleted_at IS NULL`, Hash(rawKey)).Scan(&siteID)
	if errors.Is(err, sql.ErrNoRows) {
		return "", ErrNotFound
	}
	return siteID, err
}
