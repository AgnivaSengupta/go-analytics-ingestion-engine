// Package enrich holds the worker's compute-phase enrichment: User-Agent
// parsing, source/medium derivation, and GeoIP lookup. It is pure and
// transport-free so benchmarks (cmd/benchq) and future embedded-mode
// writers share exactly the pipeline production runs.
package enrich

import (
	"net"
	"net/url"
	"strings"

	"github.com/AgnivaSengupta/analytics-engine/internal/analytics"
	"github.com/mssola/user_agent"
	"github.com/oschwald/geoip2-golang"
)

// Event fills the derived Context fields of event in place.
func Event(event analytics.Event, geoDB *geoip2.Reader) (analytics.Event, error) {
	if event.Context == nil {
		event.Context = map[string]any{}
	}

	ua := user_agent.New(event.UserAgent)
	osName := ua.OSInfo().Name
	if osName == "" {
		osName = "Unknown"
	}

	deviceType := "desktop"
	if ua.Mobile() {
		deviceType = "mobile"
	}

	source, medium := Source(event.Referrer)
	campaign := UTM(event.PageURL, "utm_campaign")
	if utmSource := UTM(event.PageURL, "utm_source"); utmSource != "" {
		source = utmSource
	}
	if utmMedium := UTM(event.PageURL, "utm_medium"); utmMedium != "" {
		medium = utmMedium
	}

	event.Context["os_name"] = osName
	event.Context["device_type"] = deviceType
	event.Context["geo_country"] = GeoCountry(event.IPAddress, geoDB)
	event.Context["source"] = source
	event.Context["medium"] = medium
	event.Context["campaign"] = campaign
	event.Context["referrer_host"] = Host(event.Referrer)

	return event, nil
}

// Source derives (source, medium) from a referrer URL: UTM overrides
// happen in Event; here the referrer rules apply.
func Source(referrer string) (string, string) {
	host := Host(referrer)
	if host == "" {
		return "direct", "none"
	}
	if strings.Contains(host, "google.") {
		return "google", "organic"
	}
	if strings.Contains(host, "bing.") {
		return "bing", "organic"
	}
	if strings.Contains(host, "twitter.") || strings.Contains(host, "x.com") {
		return "twitter", "social"
	}
	if strings.Contains(host, "linkedin.") {
		return "linkedin", "social"
	}
	return host, "referral"
}

// UTM extracts a query parameter from pageURL.
func UTM(pageURL, key string) string {
	u, err := url.Parse(pageURL)
	if err != nil {
		return ""
	}
	return strings.TrimSpace(u.Query().Get(key))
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
	return strings.TrimSpace(u.Hostname())
}

// GeoCountry resolves an IP to a country name; loopback is "Local",
// unresolved/absent is "Unknown". The IP itself is never persisted.
func GeoCountry(ipAddress string, geoDB *geoip2.Reader) string {
	parsed := IP(ipAddress)
	if parsed == nil {
		return "Unknown"
	}
	if parsed.IsLoopback() {
		return "Local"
	}
	if geoDB == nil {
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

// IP parses a dotted/quad or v6 address, or nil.
func IP(value string) net.IP {
	if strings.TrimSpace(value) == "" {
		return nil
	}
	return net.ParseIP(strings.TrimSpace(value))
}
