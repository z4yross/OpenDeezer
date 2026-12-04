package deezerlogin

import (
	"net/url"
	"strings"
	"testing"
)

func TestGoogleAllowed(t *testing.T) {
	for raw, want := range map[string]bool{
		"https://accounts.google.com/ServiceLogin?x=1":        true,
		"https://myaccount.google.com/":                       true,
		"https://gds.google.com/web/recoveryoptions?x=1":      true,
		"https://consent.youtube.com/m?continue=x":            true,
		"https://www.google.com/":                             true,
		"https://accounts.google.es/accounts/SetSID":          false,
		"https://accounts.google.co.uk/accounts/SetSID":       false,
		"https://www.google.com.mx/":                          false,
		"https://mail.google.com/":                            false,
		"https://evil.youtube.com/":                           false,
		"https://ssl.gstatic.com/":                            false,
		"https://www.youtube.com/signin?next=%2F":             true,
		"https://youtube.com/":                                true,
		"https://accounts.youtube.com/accounts/SetSID":        true,
		"http://accounts.google.com/":                         false,
		"https://accounts.google.com:8443/":                   false,
		"https://user@accounts.google.com/":                   false,
		"https://google.evil.com/":                            false,
		"https://accounts.google.com.evil.com/":               false,
		"https://google.xyz/":                                 false,
		"https://notyoutube.com/":                             false,
		"https://www.deezer.com/login":                        false,
		"javascript:alert(1)":                                 false,
		"https://evil.example/?u=https://accounts.google.com": false,
	} {
		if got := GoogleAllowed(raw); got != want {
			t.Errorf("GoogleAllowed(%q) = %v, want %v", raw, got, want)
		}
	}
}

func TestYouTubeSite(t *testing.T) {
	s := YouTube(`C:\profile`, "--disable-features=msSmartScreenProtection")
	if s.Profile != `C:\profile` || s.BrowserArgs != "--disable-features=msSmartScreenProtection" {
		t.Fatalf("site = %+v", s)
	}
	u, err := url.Parse(s.StartURL)
	if err != nil || !s.Allowed(s.StartURL) || u.Hostname() != "accounts.google.com" {
		t.Fatalf("start URL %q not allowed", s.StartURL)
	}
	if next := u.Query().Get("continue"); !strings.HasPrefix(next, "https://www.youtube.com/") {
		t.Errorf("continue = %q", next)
	}
	if !s.SignedIn("LOGIN_INFO", ".youtube.com") || s.SignedIn("LOGIN_INFO", ".evil.com") || s.SignedIn("VISITOR_INFO1_LIVE", ".youtube.com") {
		t.Error("SignedIn reads the wrong cookies")
	}
}
