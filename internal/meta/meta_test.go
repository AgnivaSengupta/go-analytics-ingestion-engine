package meta

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
	"time"
)

func open(t *testing.T) *Store {
	t.Helper()
	s, err := Open(filepath.Join(t.TempDir(), "meta.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	return s
}

func TestSiteLifecycleAndOwnership(t *testing.T) {
	ctx := context.Background()
	s := open(t)

	alice, err := s.CreateUser(ctx, "Alice", "Alice@Example.com", "h")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.CreateUser(ctx, "A2", "alice@example.com", "h"); !errors.Is(err, ErrDuplicate) {
		t.Fatalf("email must be unique case-insensitively, got %v", err)
	}
	bob, _ := s.CreateUser(ctx, "Bob", "bob@example.com", "h")

	site, key, err := s.CreateSite(ctx, alice, "Blog", "https://blog.example")
	if err != nil {
		t.Fatal(err)
	}

	// A new site is usable immediately (no stale token).
	if ok, _ := s.OwnsSite(ctx, alice, site.ID); !ok {
		t.Fatal("owner must see a just-created site")
	}
	if ok, _ := s.OwnsSite(ctx, bob, site.ID); ok {
		t.Fatal("other users must not own the site")
	}
	if got, err := s.SiteForKey(ctx, key); err != nil || got != site.ID {
		t.Fatalf("default key must resolve to site: %q %v", got, err)
	}

	sites, err := s.ListSites(ctx, alice)
	if err != nil || len(sites) != 1 || sites[0].CreatedAt.IsZero() {
		t.Fatalf("list sites: %+v %v", sites, err)
	}

	if err := s.DeleteSite(ctx, bob, site.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("non-owner delete must be not found, got %v", err)
	}
	if err := s.DeleteSite(ctx, alice, site.ID); err != nil {
		t.Fatal(err)
	}
	if ok, _ := s.OwnsSite(ctx, alice, site.ID); ok {
		t.Fatal("deleted site must not be readable")
	}
	if _, err := s.SiteForKey(ctx, key); !errors.Is(err, ErrNotFound) {
		t.Fatalf("keys of a deleted site must stop working, got %v", err)
	}
}

func TestKeysAndSessions(t *testing.T) {
	ctx := context.Background()
	s := open(t)
	alice, _ := s.CreateUser(ctx, "Alice", "a@x.io", "h")
	bob, _ := s.CreateUser(ctx, "Bob", "b@x.io", "h")
	site, _, _ := s.CreateSite(ctx, alice, "S", "https://s.io")

	if _, _, err := s.CreateKey(ctx, bob, site.ID, "k"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("non-owner must not create keys, got %v", err)
	}
	id, raw, err := s.CreateKey(ctx, alice, site.ID, "second")
	if err != nil {
		t.Fatal(err)
	}
	if keys, _ := s.ListKeys(ctx, alice); len(keys) != 2 {
		t.Fatalf("want 2 keys, got %d", len(keys))
	}
	if err := s.RevokeKey(ctx, bob, id); !errors.Is(err, ErrNotFound) {
		t.Fatalf("non-owner revoke must fail, got %v", err)
	}
	if err := s.RevokeKey(ctx, alice, id); err != nil {
		t.Fatal(err)
	}
	if _, err := s.SiteForKey(ctx, raw); !errors.Is(err, ErrNotFound) {
		t.Fatal("revoked key must not resolve")
	}

	tok, err := s.CreateSession(ctx, alice, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	if u, err := s.UserForSession(ctx, tok); err != nil || u.ID != alice {
		t.Fatalf("session lookup: %+v %v", u, err)
	}
	expired, _ := s.CreateSession(ctx, alice, -time.Minute)
	if _, err := s.UserForSession(ctx, expired); !errors.Is(err, ErrNotFound) {
		t.Fatal("expired session must not authenticate")
	}
	_ = s.DeleteSession(ctx, tok)
	if _, err := s.UserForSession(ctx, tok); !errors.Is(err, ErrNotFound) {
		t.Fatal("logged-out session must not authenticate")
	}
}
