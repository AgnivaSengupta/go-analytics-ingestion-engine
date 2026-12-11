// Package httpapi wires the HTTP routes: auth, sites, ingest keys, stats
// and ingest. Dashboard routes use an httpOnly session cookie; site
// ownership is checked against the meta store on every request.
package httpapi

import (
	"errors"
	"log"
	"strings"
	"time"

	"github.com/AgnivaSengupta/analytics-engine/internal/events"
	"github.com/AgnivaSengupta/analytics-engine/internal/ingest"
	"github.com/AgnivaSengupta/analytics-engine/internal/meta"
	"github.com/AgnivaSengupta/analytics-engine/sdk"
	"github.com/gofiber/fiber/v2"
	"github.com/gofiber/fiber/v2/middleware/cors"
	"github.com/gofiber/fiber/v2/middleware/recover"
	"github.com/oschwald/geoip2-golang"
	"golang.org/x/crypto/bcrypt"
)

const (
	cookieName = "ae_session"
	sessionTTL = 30 * 24 * time.Hour
	maxRange   = 2 * 366 * 24 * time.Hour
)

type Server struct {
	Meta          *meta.Store
	Events        *events.Store
	Ring          *ingest.Ring[events.Row]
	Keys          *ingest.KeyCache
	Geo           *geoip2.Reader
	SecureCookies bool
	ProxyHeader   string // e.g. X-Forwarded-For when behind a reverse proxy
}

func (s *Server) App() *fiber.App {
	app := fiber.New(fiber.Config{
		AppName:               "analytics",
		BodyLimit:             1 << 20,
		ProxyHeader:           s.ProxyHeader,
		DisableStartupMessage: true,
	})
	app.Use(recover.New())

	app.Get("/health", func(c *fiber.Ctx) error {
		return c.JSON(fiber.Map{"status": "ok", "buffer_depth": s.Ring.Len(), "buffer_capacity": s.Ring.Cap()})
	})
	app.Get("/tracker.js", func(c *fiber.Ctx) error {
		c.Set(fiber.HeaderContentType, "application/javascript")
		c.Set(fiber.HeaderCacheControl, "public, max-age=3600")
		return c.Send(sdk.Tracker)
	})

	// Ingest is called from any website, so only it allows cross-origin requests.
	app.Post("/v1/ingest", cors.New(cors.Config{AllowOrigins: "*", AllowHeaders: "Content-Type, Authorization"}),
		ingest.Handler(s.Ring, s.Keys, s.Geo))
	app.Options("/v1/ingest", cors.New(cors.Config{AllowOrigins: "*", AllowHeaders: "Content-Type, Authorization"}))

	app.Post("/v1/auth/register", s.register)
	app.Post("/v1/auth/login", s.login)
	app.Post("/v1/auth/logout", s.logout)

	v1 := app.Group("/v1", s.requireUser)
	v1.Get("/auth/me", func(c *fiber.Ctx) error {
		return c.JSON(fiber.Map{"user_name": user(c).Name, "authenticated": true})
	})

	v1.Get("/sites", s.listSites)
	v1.Post("/sites", s.createSite)
	v1.Delete("/sites/:site_id", s.deleteSite)
	v1.Get("/api-keys", s.listKeys)
	v1.Post("/create-api-key", s.createKey)
	v1.Put("/revoke-api-key", s.revokeKey)

	site := v1.Group("/sites/:site_id", s.requireSite)
	site.Get("/overview", s.overview)
	site.Get("/pages", s.pages)
	site.Get("/sources", s.sources)
	site.Get("/countries", s.countries)
	site.Get("/devices", s.devices)
	site.Get("/realtime", s.realtime)
	return app
}

func errJSON(c *fiber.Ctx, status int, msg string) error {
	return c.Status(status).JSON(fiber.Map{"error": msg})
}

func serverErr(c *fiber.Ctx, err error) error {
	log.Printf("%s %s: %v", c.Method(), c.Path(), err)
	return errJSON(c, fiber.StatusInternalServerError, "internal error")
}

func user(c *fiber.Ctx) meta.User { return c.Locals("user").(meta.User) }

// --- auth ---

func (s *Server) requireUser(c *fiber.Ctx) error {
	token := c.Cookies(cookieName)
	if token == "" {
		return errJSON(c, fiber.StatusUnauthorized, "not logged in")
	}
	u, err := s.Meta.UserForSession(c.UserContext(), token)
	if errors.Is(err, meta.ErrNotFound) {
		return errJSON(c, fiber.StatusUnauthorized, "session expired")
	}
	if err != nil {
		return serverErr(c, err)
	}
	c.Locals("user", u)
	return c.Next()
}

// requireSite answers 404 for sites the user does not own or has deleted,
// so the API does not reveal which site IDs exist.
func (s *Server) requireSite(c *fiber.Ctx) error {
	ok, err := s.Meta.OwnsSite(c.UserContext(), user(c).ID, c.Params("site_id"))
	if err != nil {
		return serverErr(c, err)
	}
	if !ok {
		return errJSON(c, fiber.StatusNotFound, "site not found")
	}
	return c.Next()
}

func (s *Server) startSession(c *fiber.Ctx, u meta.User) error {
	token, err := s.Meta.CreateSession(c.UserContext(), u.ID, sessionTTL)
	if err != nil {
		return serverErr(c, err)
	}
	c.Cookie(&fiber.Cookie{Name: cookieName, Value: token, Path: "/", HTTPOnly: true,
		Secure: s.SecureCookies, SameSite: fiber.CookieSameSiteLaxMode, Expires: time.Now().Add(sessionTTL)})
	return c.JSON(fiber.Map{"user_name": u.Name, "authenticated": true})
}

type credentials struct {
	Name     string `json:"name"`
	Email    string `json:"email"`
	Password string `json:"password"`
}

func (s *Server) register(c *fiber.Ctx) error {
	var req credentials
	if err := c.BodyParser(&req); err != nil {
		return errJSON(c, fiber.StatusBadRequest, "invalid json")
	}
	req.Name, req.Email = strings.TrimSpace(req.Name), strings.TrimSpace(req.Email)
	if req.Name == "" || !strings.Contains(req.Email, "@") || len(req.Password) < 8 || len(req.Password) > 72 {
		return errJSON(c, fiber.StatusBadRequest, "name, a valid email and an 8-72 character password are required")
	}
	hash, err := bcrypt.GenerateFromPassword([]byte(req.Password), bcrypt.DefaultCost)
	if err != nil {
		return serverErr(c, err)
	}
	id, err := s.Meta.CreateUser(c.UserContext(), req.Name, req.Email, string(hash))
	if errors.Is(err, meta.ErrDuplicate) {
		return errJSON(c, fiber.StatusConflict, "email already registered")
	}
	if err != nil {
		return serverErr(c, err)
	}
	c.Status(fiber.StatusCreated)
	return s.startSession(c, meta.User{ID: id, Name: req.Name})
}

// dummyHash keeps login timing the same whether or not the email exists.
var dummyHash, _ = bcrypt.GenerateFromPassword([]byte("not-a-real-password"), bcrypt.DefaultCost)

func (s *Server) login(c *fiber.Ctx) error {
	var req credentials
	if err := c.BodyParser(&req); err != nil {
		return errJSON(c, fiber.StatusBadRequest, "invalid json")
	}
	u, err := s.Meta.UserByEmail(c.UserContext(), strings.TrimSpace(req.Email))
	if err != nil && !errors.Is(err, meta.ErrNotFound) {
		return serverErr(c, err)
	}
	hash := []byte(u.PasswordHash)
	if err != nil {
		hash = dummyHash
	}
	if bcrypt.CompareHashAndPassword(hash, []byte(req.Password)) != nil || u.ID == "" {
		return errJSON(c, fiber.StatusUnauthorized, "invalid email or password")
	}
	return s.startSession(c, u)
}

func (s *Server) logout(c *fiber.Ctx) error {
	if token := c.Cookies(cookieName); token != "" {
		if err := s.Meta.DeleteSession(c.UserContext(), token); err != nil {
			return serverErr(c, err)
		}
	}
	c.ClearCookie(cookieName)
	return c.SendStatus(fiber.StatusNoContent)
}

// --- sites and keys ---

func (s *Server) listSites(c *fiber.Ctx) error {
	sites, err := s.Meta.ListSites(c.UserContext(), user(c).ID)
	if err != nil {
		return serverErr(c, err)
	}
	return c.JSON(fiber.Map{"sites": sites})
}

func (s *Server) createSite(c *fiber.Ctx) error {
	var req struct {
		Name string `json:"name"`
		URL  string `json:"url"`
	}
	if err := c.BodyParser(&req); err != nil {
		return errJSON(c, fiber.StatusBadRequest, "invalid json")
	}
	if strings.TrimSpace(req.Name) == "" || strings.TrimSpace(req.URL) == "" {
		return errJSON(c, fiber.StatusBadRequest, "name and url are required")
	}
	site, key, err := s.Meta.CreateSite(c.UserContext(), user(c).ID, strings.TrimSpace(req.Name), strings.TrimSpace(req.URL))
	if err != nil {
		return serverErr(c, err)
	}
	return c.Status(fiber.StatusCreated).JSON(fiber.Map{
		"id": site.ID, "name": site.Name, "url": site.URL, "created_at": site.CreatedAt, "api_key": key,
	})
}

func (s *Server) deleteSite(c *fiber.Ctx) error {
	err := s.Meta.DeleteSite(c.UserContext(), user(c).ID, c.Params("site_id"))
	if errors.Is(err, meta.ErrNotFound) {
		return errJSON(c, fiber.StatusNotFound, "site not found")
	}
	if err != nil {
		return serverErr(c, err)
	}
	return c.SendStatus(fiber.StatusNoContent)
}

func (s *Server) listKeys(c *fiber.Ctx) error {
	keys, err := s.Meta.ListKeys(c.UserContext(), user(c).ID)
	if err != nil {
		return serverErr(c, err)
	}
	return c.JSON(fiber.Map{"api_keys": keys})
}

func (s *Server) createKey(c *fiber.Ctx) error {
	var req struct {
		Name   string `json:"name"`
		SiteID string `json:"site_id"`
	}
	if err := c.BodyParser(&req); err != nil || req.Name == "" || req.SiteID == "" {
		return errJSON(c, fiber.StatusBadRequest, "name and site_id are required")
	}
	id, key, err := s.Meta.CreateKey(c.UserContext(), user(c).ID, req.SiteID, req.Name)
	if errors.Is(err, meta.ErrNotFound) {
		return errJSON(c, fiber.StatusNotFound, "site not found")
	}
	if err != nil {
		return serverErr(c, err)
	}
	return c.Status(fiber.StatusCreated).JSON(fiber.Map{
		"id": id, "name": req.Name, "api_key": key,
		"message": "Save this key now. It will not be shown again.",
	})
}

func (s *Server) revokeKey(c *fiber.Ctx) error {
	var req struct {
		KeyID string `json:"key_id"`
	}
	if err := c.BodyParser(&req); err != nil || req.KeyID == "" {
		return errJSON(c, fiber.StatusBadRequest, "key_id is required")
	}
	err := s.Meta.RevokeKey(c.UserContext(), user(c).ID, req.KeyID)
	if errors.Is(err, meta.ErrNotFound) {
		return errJSON(c, fiber.StatusNotFound, "key not found")
	}
	if err != nil {
		return serverErr(c, err)
	}
	return c.JSON(fiber.Map{"message": "key revoked"})
}

// --- stats ---

func rangeOf(c *fiber.Ctx) (from, to time.Time, err error) {
	if from, err = time.Parse(time.RFC3339, c.Query("from")); err != nil {
		return from, to, errors.New("from must be an RFC3339 time")
	}
	if to, err = time.Parse(time.RFC3339, c.Query("to")); err != nil {
		return from, to, errors.New("to must be an RFC3339 time")
	}
	if !to.After(from) || to.Sub(from) > maxRange {
		return from, to, errors.New("to must be after from, and the range at most 2 years")
	}
	return from, to, nil
}

func limitOf(c *fiber.Ctx) int { return min(max(c.QueryInt("limit", 100), 1), 1000) }

// stat runs a range query and wraps its rows as {site_id, range, <key>: rows, next_cursor}.
func stat[T any](c *fiber.Ctx, key string, q func(from, to time.Time) ([]T, error)) error {
	from, to, err := rangeOf(c)
	if err != nil {
		return errJSON(c, fiber.StatusBadRequest, err.Error())
	}
	rows, err := q(from, to)
	if err != nil {
		return serverErr(c, err)
	}
	return c.JSON(fiber.Map{"site_id": c.Params("site_id"), "range": events.TimeRange{From: from, To: to},
		key: rows, "next_cursor": nil})
}

func (s *Server) overview(c *fiber.Ctx) error {
	from, to, err := rangeOf(c)
	if err != nil {
		return errJSON(c, fiber.StatusBadRequest, err.Error())
	}
	interval := c.Query("interval", "day")
	if interval != "day" && interval != "hour" {
		return errJSON(c, fiber.StatusBadRequest, "interval must be day or hour")
	}
	ov, err := s.Events.Overview(c.UserContext(), c.Params("site_id"), from, to, interval)
	if err != nil {
		return serverErr(c, err)
	}
	return c.JSON(ov)
}

func (s *Server) pages(c *fiber.Ctx) error {
	return stat(c, "pages", func(from, to time.Time) ([]events.Page, error) {
		return s.Events.Pages(c.UserContext(), c.Params("site_id"), from, to, limitOf(c))
	})
}

func (s *Server) sources(c *fiber.Ctx) error {
	return stat(c, "sources", func(from, to time.Time) ([]events.Source, error) {
		return s.Events.Sources(c.UserContext(), c.Params("site_id"), from, to, limitOf(c))
	})
}

func (s *Server) countries(c *fiber.Ctx) error {
	return stat(c, "countries", func(from, to time.Time) ([]events.Country, error) {
		return s.Events.Countries(c.UserContext(), c.Params("site_id"), from, to, limitOf(c))
	})
}

func (s *Server) devices(c *fiber.Ctx) error {
	by := c.Query("by", "device")
	if by != "device" && by != "browser" && by != "os" {
		return errJSON(c, fiber.StatusBadRequest, "by must be device, browser or os")
	}
	return stat(c, "devices", func(from, to time.Time) ([]events.Device, error) {
		return s.Events.Devices(c.UserContext(), c.Params("site_id"), from, to, by, limitOf(c))
	})
}

func (s *Server) realtime(c *fiber.Ctx) error {
	rt, err := s.Events.Realtime(c.UserContext(), c.Params("site_id"), time.Now())
	if err != nil {
		return serverErr(c, err)
	}
	return c.JSON(rt)
}
