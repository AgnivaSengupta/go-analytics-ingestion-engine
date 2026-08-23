package main

import (
	"testing"

	"github.com/AgnivaSengupta/analytics-engine/internal/analytics"
)

func TestDeriveSourceTruthTable(t *testing.T) {
	cases := []struct {
		name      string
		referrer  string
		wantSrc   string
		wantMed   string
	}{
		{"no referrer is direct", "", "direct", "none"},
		{"whitespace referrer is direct", "   ", "direct", "none"},
		{"unparseable referrer falls back to direct", "not a url", "direct", "none"},
		{"google organic", "https://www.google.com/search?q=go", "google", "organic"},
		{"google country domain is organic", "https://google.co.in/search", "google", "organic"},
		{"bing organic", "https://www.bing.com/search?q=go", "bing", "organic"},
		{"twitter social", "https://twitter.com/someone/status/1", "twitter", "social"},
		{"x.com is twitter social", "https://x.com/someone/status/1", "twitter", "social"},
		{"linkedin social", "https://www.linkedin.com/feed/", "linkedin", "social"},
		{"unknown host is referral with host as source", "https://news.ycombinator.com/item?id=1", "news.ycombinator.com", "referral"},
		{"duckduckgo is referral with host as source", "https://duckduckgo.com/", "duckduckgo.com", "referral"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			src, med := deriveSource(tc.referrer)
			if src != tc.wantSrc || med != tc.wantMed {
				t.Fatalf("deriveSource(%q) = %q/%q, want %q/%q", tc.referrer, src, med, tc.wantSrc, tc.wantMed)
			}
		})
	}
}

func TestEnrichEventReferrerRulesWithoutUTM(t *testing.T) {
	event := analytics.Event{
		UserAgent: "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36",
		IPAddress: "127.0.0.1",
		Referrer:  "https://google.com/search?q=go",
		PageURL:   "https://papertrails.dev/posts/go-analytics",
	}

	enriched, err := enrichEvent(event, nil)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	if got := contextString(enriched.Context, "source"); got != "google" {
		t.Fatalf("expected source google, got %#v", got)
	}
	if got := contextString(enriched.Context, "medium"); got != "organic" {
		t.Fatalf("expected medium organic, got %#v", got)
	}
	if got := contextString(enriched.Context, "referrer_host"); got != "google.com" {
		t.Fatalf("expected referrer_host google.com, got %#v", got)
	}
	if got := contextString(enriched.Context, "campaign"); got != nil {
		t.Fatalf("expected no campaign without utm_campaign, got %#v", got)
	}
}

func TestEnrichEventDeviceAndOS(t *testing.T) {
	cases := []struct {
		name        string
		userAgent   string
		wantDevice  string
	}{
		{"iphone is mobile", "Mozilla/5.0 (iPhone; CPU iPhone OS 17_0 like Mac OS X) AppleWebKit/605.1.15 (KHTML, like Gecko) Version/17.0 Mobile/15E148 Safari/604.1", "mobile"},
		{"android is mobile", "Mozilla/5.0 (Linux; Android 14; Pixel 8) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/120.0.0.0 Mobile Safari/537.36", "mobile"},
		{"windows desktop", "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36", "desktop"},
		{"mac desktop", "Mozilla/5.0 (Macintosh; Intel Mac OS X 14_4) AppleWebKit/537.36", "desktop"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			event := analytics.Event{UserAgent: tc.userAgent, IPAddress: "127.0.0.1"}
			enriched, err := enrichEvent(event, nil)
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if got := contextString(enriched.Context, "device_type"); got != tc.wantDevice {
				t.Fatalf("expected device_type %q, got %#v", tc.wantDevice, got)
			}
			if got := contextString(enriched.Context, "os_name"); got == nil || got == "" {
				t.Fatalf("expected non-empty os_name, got %#v", got)
			}
		})
	}
}

func TestDeriveGeoCountryWithoutDatabase(t *testing.T) {
	cases := []struct {
		name string
		ip   string
		want string
	}{
		{"empty ip", "", "Unknown"},
		{"invalid ip", "not-an-ip", "Unknown"},
		{"ipv4 loopback", "127.0.0.1", "Local"},
		{"ipv6 loopback", "::1", "Local"},
		{"public ip without geodb falls back to unknown", "8.8.8.8", "Unknown"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := deriveGeoCountry(tc.ip, nil); got != tc.want {
				t.Fatalf("deriveGeoCountry(%q, nil) = %q, want %q", tc.ip, got, tc.want)
			}
		})
	}
}

func TestDetectSourceType(t *testing.T) {
	cases := []struct {
		name      string
		eventType string
		want      string
	}{
		{"page is browser", "page", "browser"},
		{"custom is browser", "conversion", "browser"},
		{"server prefix is server", "server_event", "server"},
		{"case insensitive", "Server_Side", "server"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			event := analytics.Event{EventType: tc.eventType}
			if got := detectSourceType(event); got != tc.want {
				t.Fatalf("detectSourceType(%q) = %q, want %q", tc.eventType, got, tc.want)
			}
		})
	}
}

func TestExtractUTM(t *testing.T) {
	t.Run("extracts and trims", func(t *testing.T) {
		got := extractUTM("https://example.com/a?utm_campaign=summer+sale", "utm_campaign")
		if got != "summer sale" {
			t.Fatalf("expected %q, got %q", "summer sale", got)
		}
	})

	t.Run("missing param is empty", func(t *testing.T) {
		if got := extractUTM("https://example.com/a", "utm_source"); got != "" {
			t.Fatalf("expected empty, got %q", got)
		}
	})

	t.Run("unparseable url is empty", func(t *testing.T) {
		if got := extractUTM("://%%not-a-url", "utm_source"); got != "" {
			t.Fatalf("expected empty, got %q", got)
		}
	})
}

func TestExtractHost(t *testing.T) {
	cases := []struct {
		name  string
		value string
		want  string
	}{
		{"empty", "", ""},
		{"whitespace", "  ", ""},
		{"host extracted", "https://blog.example.com/path?x=1", "blog.example.com"},
		{"no host", "just-text", ""},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := extractHost(tc.value); got != tc.want {
				t.Fatalf("extractHost(%q) = %q, want %q", tc.value, got, tc.want)
			}
		})
	}
}

func TestParseIP(t *testing.T) {
	if parseIP("") != nil {
		t.Fatal("expected nil for empty string")
	}
	if parseIP("999.999.1.1") != nil {
		t.Fatal("expected nil for out-of-range ipv4")
	}
	if parseIP("192.168.1.1") == nil {
		t.Fatal("expected parsed ipv4")
	}
	if parseIP("2001:db8::1") == nil {
		t.Fatal("expected parsed ipv6")
	}
}
