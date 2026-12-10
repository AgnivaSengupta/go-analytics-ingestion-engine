package enrich

import "testing"

const chromeUA = "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/120.0.0.0 Safari/537.36"

func TestDerive(t *testing.T) {
	cases := []struct {
		name, page, ref, ua string
		source, medium, ref2 string
	}{
		{"direct", "https://blog.io/", "", chromeUA, "direct", "none", ""},
		{"google", "https://blog.io/", "https://www.google.com/search?q=x", chromeUA, "google", "organic", "google.com"},
		{"internal nav is not a source", "https://blog.io/b", "https://blog.io/a", chromeUA, "direct", "none", ""},
		{"utm overrides", "https://blog.io/?utm_source=news&utm_medium=email&utm_campaign=launch", "https://mail.io/", chromeUA, "news", "email", "mail.io"},
	}
	for _, c := range cases {
		f := Derive(c.page, c.ref, c.ua, "127.0.0.1", nil)
		if f.Source != c.source || f.Medium != c.medium || f.RefHost != c.ref2 {
			t.Errorf("%s: got %+v", c.name, f)
		}
		if f.Browser != "Chrome" || f.OS == "Unknown" || f.Country != "Local" || f.Bot {
			t.Errorf("%s: ua/geo fields wrong: %+v", c.name, f)
		}
	}
	if f := Derive("https://blog.io/?utm_campaign=launch", "", chromeUA, "", nil); f.Campaign != "launch" || f.Country != "Unknown" {
		t.Errorf("campaign/country: %+v", f)
	}
	if !Derive("https://blog.io/", "", "Googlebot/2.1 (+http://www.google.com/bot.html)", "", nil).Bot {
		t.Error("googlebot must be flagged as a bot")
	}
}
