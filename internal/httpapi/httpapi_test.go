package httpapi

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/AgnivaSengupta/analytics-engine/internal/events"
	"github.com/AgnivaSengupta/analytics-engine/internal/ingest"
	"github.com/AgnivaSengupta/analytics-engine/internal/meta"
	"github.com/gofiber/fiber/v2"
)

type client struct {
	t      *testing.T
	app    *fiber.App
	cookie string
}

func (c *client) do(method, path, body string, headers ...string) (int, map[string]any) {
	c.t.Helper()
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	if c.cookie != "" {
		req.Header.Set("Cookie", c.cookie)
	}
	for i := 0; i+1 < len(headers); i += 2 {
		req.Header.Set(headers[i], headers[i+1])
	}
	res, err := c.app.Test(req, -1)
	if err != nil {
		c.t.Fatal(err)
	}
	for _, ck := range res.Cookies() {
		if ck.Name == cookieName {
			c.cookie = ck.Name + "=" + ck.Value
		}
	}
	raw, _ := io.ReadAll(res.Body)
	out := map[string]any{}
	_ = json.Unmarshal(raw, &out)
	return res.StatusCode, out
}

func TestEndToEnd(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	m, err := meta.Open(filepath.Join(t.TempDir(), "meta.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close()
	ev, err := events.Open("")
	if err != nil {
		t.Fatal(err)
	}
	defer ev.Close()
	ring := ingest.NewRing[events.Row](1024, 1)
	keys := ingest.NewKeyCache(func(ctx context.Context, raw string) (string, error) {
		s, err := m.SiteForKey(ctx, raw)
		if err == meta.ErrNotFound {
			return "", nil
		}
		return s, err
	}, time.Millisecond)
	go (&ingest.Flusher{Ring: ring, Store: ev, BatchSize: 100, Interval: 10 * time.Millisecond}).Run(ctx)
	app := (&Server{Meta: m, Events: ev, Ring: ring, Keys: keys}).App()

	alice := &client{t: t, app: app}
	bob := &client{t: t, app: app}

	if code, _ := alice.do("GET", "/v1/sites", ""); code != 401 {
		t.Fatalf("no cookie: want 401, got %d", code)
	}
	if code, _ := alice.do("POST", "/v1/auth/register", `{"name":"Alice","email":"a@x.io","password":"longpassword"}`); code != 201 {
		t.Fatalf("register: %d", code)
	}
	bob.do("POST", "/v1/auth/register", `{"name":"Bob","email":"b@x.io","password":"longpassword"}`)
	if code, _ := (&client{t: t, app: app}).do("POST", "/v1/auth/login", `{"email":"a@x.io","password":"wrongpassword"}`); code != 401 {
		t.Fatalf("bad password: want 401, got %d", code)
	}

	code, site := alice.do("POST", "/v1/sites", `{"name":"Blog","url":"https://blog.io"}`)
	if code != 201 || site["api_key"] == "" {
		t.Fatalf("create site: %d %v", code, site)
	}
	siteID, key := site["id"].(string), site["api_key"].(string)

	// Ingest with the site's key, then read it back with no re-login.
	now := time.Now().UTC()
	evt := `{"visitor_id":"v1","session_id":"s1","event_name":"page_view","event_type":"page",
		"occurred_at":"` + now.Add(-time.Minute).Format(time.RFC3339) + `","page_url":"https://blog.io/","page_path":"/"}`
	if code, body := alice.do("POST", "/v1/ingest", `{"events":[`+evt+`]}`, "Authorization", "Bearer "+key); code != 202 {
		t.Fatalf("ingest: %d %v", code, body)
	}
	q := "?from=" + now.Add(-time.Hour).Format(time.RFC3339) + "&to=" + now.Add(time.Hour).Format(time.RFC3339)
	var ov map[string]any
	for deadline := time.Now().Add(3 * time.Second); time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
		if code, ov = alice.do("GET", "/v1/sites/"+siteID+"/overview"+q, ""); code != http.StatusOK {
			t.Fatalf("overview for brand-new site: %d %v", code, ov)
		}
		if ov["totals"].(map[string]any)["pageviews"].(float64) == 1 {
			break
		}
	}
	if ov["totals"].(map[string]any)["pageviews"].(float64) != 1 {
		t.Fatalf("event never showed up: %v", ov)
	}
	for _, p := range []string{"pages", "sources", "countries", "devices"} {
		if code, body := alice.do("GET", "/v1/sites/"+siteID+"/"+p+q, ""); code != 200 || body[p] == nil {
			t.Fatalf("%s: %d %v", p, code, body)
		}
	}
	if code, _ := alice.do("GET", "/v1/sites/"+siteID+"/overview?from=bad", ""); code != 400 {
		t.Fatalf("bad range: want 400, got %d", code)
	}

	if code, _ := bob.do("GET", "/v1/sites/"+siteID+"/overview"+q, ""); code != 404 {
		t.Fatalf("other user's site: want 404, got %d", code)
	}
	if code, _ := bob.do("DELETE", "/v1/sites/"+siteID, ""); code != 404 {
		t.Fatalf("other user delete: want 404, got %d", code)
	}
	if code, _ := alice.do("DELETE", "/v1/sites/"+siteID, ""); code != 204 {
		t.Fatalf("delete site: %d", code)
	}
	if code, _ := alice.do("GET", "/v1/sites/"+siteID+"/overview"+q, ""); code != 404 {
		t.Fatalf("deleted site: want 404, got %d", code)
	}
	time.Sleep(5 * time.Millisecond) // let the 1ms key cache entry expire
	if code, _ := alice.do("POST", "/v1/ingest", `{"events":[`+evt+`]}`, "Authorization", "Bearer "+key); code != 401 {
		t.Fatalf("key of deleted site: want 401, got %d", code)
	}

	if code, _ := alice.do("POST", "/v1/auth/logout", ""); code != 204 {
		t.Fatalf("logout: %d", code)
	}
	if code, _ := alice.do("GET", "/v1/auth/me", ""); code != 401 {
		t.Fatalf("after logout: want 401, got %d", code)
	}
}
