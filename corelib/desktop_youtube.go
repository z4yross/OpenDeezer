//go:build webapp && desktop

package main

import (
	"context"

	"github.com/Cycl0o0/OpenDeezer/v3/internal/deezerlogin"
	odlog "github.com/Cycl0o0/OpenDeezer/v3/internal/log"
)

// desktopBrowserArgs are the additional browser arguments Wails creates the
// main window's WebView2 environment with: "--disable-features=" and the
// SmartScreen check, which options.App leaves off
// (EnableFraudulentWebsiteDetection false). The YouTube sign-in window must
// use the same, or WebView2 refuses a second environment on the profile.
const desktopBrowserArgs = "--disable-features=msSmartScreenProtection"

// enableYouTubeSignIn gives the engine a "Sign in to YouTube" window that
// signs in the main window's own WebView2 profile (userData), so the YouTube
// players embedded in the UI see the owner's Google session and YouTube
// Premium. The app never sees the password or a cookie value: Google's page
// takes the password, the profile keeps the session.
func enableYouTubeSignIn(userData string) {
	if userData == "" || !deezerlogin.Supported() {
		return
	}
	youTubeSignIn = func(ctx context.Context) error {
		_, err := deezerlogin.Config{
			Title: "Sign in to YouTube - " + desktopTitle,
			Owner: deezerlogin.MainWindow,
			Logf:  odlog.Info,
			Site:  deezerlogin.YouTube(userData, desktopBrowserArgs),
		}.Run(ctx)
		return err
	}
}
