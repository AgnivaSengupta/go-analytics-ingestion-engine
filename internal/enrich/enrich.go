// Package enrich derives stored fields from a raw event: traffic source,
// UTM tags, browser/OS/device and country. It is pure and transport-free.
package enrich

import (
	"net"
	"net/url"
	"strings"

	"github.com/mssola/user_agent"
	"github.com/oschwald/geoip2-golang"
)

type Fields struct {
	Source, Medium, Campaign string
	RefHost                  string
	OS, Browser, Device      string
	Country                  string
	Bot                      bool
}

// Derive computes every enriched field for one event. The IP is only used
// for the country lookup and is never stored.
func Derive(pageURL, referrer, userAgent, ip string, geoDB *geoip2.Reader) Fields {
	ua := user_agent.New(userAgent)
	f := Fields{
		RefHost: Host(referrer),
		OS:      ua.OSInfo().Name,
		Device:  "desktop",
		Country: GeoCountry(ip, geoDB),
		Bot:     ua.Bot(),
	}
	f.Browser, _ = ua.Browser()
	if f.OS == "" {
		f.OS = "Unknown"
	}
	if f.Browser == "" {
		f.Browser = "Unknown"
	}
	if ua.Mobile() {
		f.Device = "mobile"
	}

	// Navigation inside the same site is not a traffic source.
	if f.RefHost != "" && f.RefHost == Host(pageURL) {
		f.RefHost = ""
	}
	f.Source, f.Medium = Source(f.RefHost)
	q := query(pageURL)
	f.Campaign = strings.TrimSpace(q.Get("utm_campaign"))
	if v := strings.TrimSpace(q.Get("utm_source")); v != "" {
		f.Source = v
	}
	if v := strings.TrimSpace(q.Get("utm_medium")); v != "" {
		f.Medium = v
	}
	return f
}

// Source derives (source, medium) from a referrer host.
func Source(host string) (string, string) {
	switch {
	case host == "":
		return "direct", "none"
	case strings.Contains(host, "google."):
		return "google", "organic"
	case strings.Contains(host, "bing."):
		return "bing", "organic"
	case strings.Contains(host, "duckduckgo."):
		return "duckduckgo", "organic"
	case strings.Contains(host, "twitter.") || host == "x.com" || host == "t.co":
		return "twitter", "social"
	case strings.Contains(host, "linkedin."):
		return "linkedin", "social"
	}
	return host, "referral"
}

func query(pageURL string) url.Values {
	u, err := url.Parse(pageURL)
	if err != nil {
		return url.Values{}
	}
	return u.Query()
}

// Host extracts the hostname of an absolute URL, or "".
func Host(value string) string {
	if strings.TrimSpace(value) == "" {
		return ""
	}
	u, err := url.Parse(value)
	if err != nil {
		return ""
	}
	return strings.TrimPrefix(strings.ToLower(u.Hostname()), "www.")
}

// GeoCountry resolves an IP to a country name; loopback is "Local",
// unresolved/absent is "Unknown".
func GeoCountry(ip string, geoDB *geoip2.Reader) string {
	parsed := net.ParseIP(strings.TrimSpace(ip))
	switch {
	case parsed == nil:
		return "Unknown"
	case parsed.IsLoopback():
		return "Local"
	case geoDB == nil:
		return "Unknown"
	}
	record, err := geoDB.Country(parsed)
	if err != nil {
		return "Unknown"
	}
	if name, ok := record.Country.Names["en"]; ok {
		return name
	}
	return "Unknown"
}
