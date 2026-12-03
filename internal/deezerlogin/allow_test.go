package deezerlogin

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestAllowed(t *testing.T) {
	for raw, want := range map[string]bool{
		LoginURL:                     true,
		"https://www.deezer.com/en/": true,
		"https://deezer.com/":        true,
		"https://account.deezer.com/login?x=1#frag": true,
		"https://WWW.DEEZER.COM/login":              true,
		"https://www.deezer.com:443/login":          true,
		"https://www.deezer.com./login":             true,

		"http://www.deezer.com/login":                false, // not https
		"https://www.deezer.com:8443/login":          false,
		"https://deezer.com.evil.example/login":      false,
		"https://evildeezer.com/login":               false,
		"https://www.deezer.com@evil.example/":       false,
		"https://user:pw@www.deezer.com/":            false,
		"https://evil.example/?u=https://deezer.com": false,
		"https://accounts.google.com/o/oauth2/auth":  false,
		"https://appleid.apple.com/auth/authorize":   false,
		"https://www.facebook.com/dialog/oauth":      false,
		"file:///C:/Windows/win.ini":                 false,
		"javascript:alert(1)":                        false,
		"data:text/html,<h1>x</h1>":                  false,
		"about:blank":                                false,
		"edge://settings":                            false,
		"":                                           false,
		"://":                                        false,
	} {
		if got := Allowed(raw); got != want {
			t.Errorf("Allowed(%q) = %v, want %v", raw, got, want)
		}
	}
}

func TestSessionCookie(t *testing.T) {
	for _, c := range []struct {
		name, domain, value string
		want                bool
	}{
		{"arl", ".deezer.com", "abc", true},
		{"arl", "www.deezer.com", "abc", true},
		{"arl", ".deezer.com", "", false},
		{"sid", ".deezer.com", "abc", false},
		{"arl", ".example.com", "abc", false},
		{"arl", "notdeezer.com", "abc", false},
		{"ARL", ".deezer.com", "abc", false},
	} {
		if got := sessionCookie(c.name, c.domain, c.value); got != c.want {
			t.Errorf("sessionCookie(%q, %q, %q) = %v, want %v", c.name, c.domain, c.value, got, c.want)
		}
	}
}

func TestBlockedURLsAreLoggedByHostOnly(t *testing.T) {
	if got := hostOf("https://evil.example/path?token=secret#f"); got != "https://evil.example" {
		t.Errorf("hostOf = %q", got)
	}
	if got := hostOf("javascript:alert(document.cookie)"); got != "(not a web address)" {
		t.Errorf("hostOf = %q", got)
	}
}

func TestProfilesAreRemoved(t *testing.T) {
	parent := filepath.Join(t.TempDir(), "login")
	dir := filepath.Join(parent, "p-1")
	if err := os.MkdirAll(filepath.Join(dir, "EBWebView", "Default"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "EBWebView", "Default", "Cookies"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	removeProfile(dir)
	if !Wait(5 * time.Second) {
		t.Fatal("the profile was not removed in time")
	}
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Fatalf("the profile is still there: %v", err)
	}
	if err := Sweep(parent); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(parent); !os.IsNotExist(err) {
		t.Fatalf("Sweep left the directory: %v", err)
	}
}
