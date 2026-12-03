package io.github.z4yross.opendeezer

import android.Manifest
import android.annotation.SuppressLint
import android.app.Activity
import android.content.Intent
import android.content.pm.PackageManager
import android.os.Build
import android.os.Bundle
import android.view.View
import android.view.ViewGroup
import android.webkit.RenderProcessGoneDetail
import android.webkit.WebResourceRequest
import android.webkit.WebView
import android.webkit.WebViewClient
import android.widget.FrameLayout
import android.widget.TextView
import java.lang.ref.WeakReference

/**
 * The whole app window: a web view on the UI the in-process engine serves on
 * 127.0.0.1. The view never leaves that origin; any other link opens in the
 * browser.
 */
class MainActivity : Activity() {

    private var webView: WebView? = null
    private val app: ShellApplication get() = application as ShellApplication

    override fun onCreate(savedInstanceState: Bundle?) {
        super.onCreate(savedInstanceState)
        val info = Engine.ensureStarted(applicationContext)
        if (info == null) {
            showStartError()
            return
        }
        app.onEngineStarted()
        Engine.installCookie()
        WebView.setWebContentsDebuggingEnabled(BuildConfig.DEBUG)
        val view = createWebView(info)
        webView = view
        setContentView(
            view,
            FrameLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.MATCH_PARENT),
        )
        view.loadUrl(info.url)
        askForNotifications()
    }

    @SuppressLint("SetJavaScriptEnabled")
    private fun createWebView(info: Engine.Info): WebView = WebView(this).apply {
        setBackgroundColor(getColor(R.color.app_background))
        overScrollMode = View.OVER_SCROLL_NEVER
        isVerticalScrollBarEnabled = false
        isHorizontalScrollBarEnabled = false
        settings.apply {
            javaScriptEnabled = true
            domStorageEnabled = true // the UI keeps its settings in localStorage
            allowFileAccess = false
            allowContentAccess = false
            setSupportMultipleWindows(false)
            setSupportZoom(false)
            setGeolocationEnabled(false)
        }
        webViewClient = object : WebViewClient() {
            override fun shouldOverrideUrlLoading(view: WebView, request: WebResourceRequest): Boolean {
                if (info.owns(request.url)) return false
                // Anything else never loads here. A link the user followed
                // goes to the browser; a frame is just refused.
                val scheme = request.url.scheme
                if (request.isForMainFrame && (scheme == "https" || scheme == "http")) {
                    runCatching {
                        startActivity(Intent(Intent.ACTION_VIEW, request.url).addCategory(Intent.CATEGORY_BROWSABLE))
                    }
                }
                return true
            }

            override fun onRenderProcessGone(view: WebView, detail: RenderProcessGoneDetail): Boolean {
                // The renderer was killed (memory pressure, a crash). The
                // engine is in this process and still runs: start the page
                // again on a fresh web view.
                (view.parent as? ViewGroup)?.removeView(view)
                view.destroy()
                webView = null
                recreate()
                return true
            }
        }
    }

    private fun showStartError() {
        val message = getString(R.string.start_failed) + "\n\n" + (Engine.startError ?: "")
        setContentView(
            TextView(this).apply {
                text = message
                setTextColor(0xFFFFFFFF.toInt())
                setTextIsSelectable(true)
                val pad = (24 * resources.displayMetrics.density).toInt()
                setPadding(pad, pad, pad, pad)
            },
        )
    }

    /** Android 13+: the media notification needs the user's consent. */
    private fun askForNotifications() {
        if (Build.VERSION.SDK_INT < 33) return
        if (checkSelfPermission(Manifest.permission.POST_NOTIFICATIONS) == PackageManager.PERMISSION_GRANTED) return
        val prefs = getPreferences(MODE_PRIVATE)
        if (prefs.getBoolean(PREF_ASKED_NOTIFICATIONS, false)) return // once; a refusal is an answer
        prefs.edit().putBoolean(PREF_ASKED_NOTIFICATIONS, true).apply()
        requestPermissions(arrayOf(Manifest.permission.POST_NOTIFICATIONS), 1)
    }

    override fun onStart() {
        super.onStart()
        app.mainActivity = WeakReference(this)
        if (Engine.info != null) PlayerMonitor.add(app.playbackStarter)
        webView?.onResume()
    }

    override fun onStop() {
        webView?.onPause()
        PlayerMonitor.remove(app.playbackStarter)
        if (app.mainActivity?.get() === this) app.mainActivity = null
        super.onStop()
    }

    /**
     * Back is the page's own back: the UI keeps its screens and panels in the
     * history. At the first entry the app goes to the background instead of
     * closing, so that music keeps playing.
     */
    @Deprecated("Deprecated in Java")
    override fun onBackPressed() {
        val view = webView
        if (view != null && view.canGoBack()) {
            view.goBack()
        } else {
            moveTaskToBack(true)
        }
    }

    override fun onDestroy() {
        webView?.let {
            (it.parent as? ViewGroup)?.removeView(it)
            it.destroy()
        }
        webView = null
        super.onDestroy()
    }

    private companion object {
        const val PREF_ASKED_NOTIFICATIONS = "asked_notifications"
    }
}
