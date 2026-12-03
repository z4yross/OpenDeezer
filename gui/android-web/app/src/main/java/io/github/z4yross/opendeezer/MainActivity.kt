package io.github.z4yross.opendeezer

import android.Manifest
import android.annotation.SuppressLint
import android.app.Activity
import android.content.Intent
import android.content.pm.PackageManager
import android.graphics.Bitmap
import android.graphics.Color
import android.os.Build
import android.os.Bundle
import android.os.Handler
import android.os.Looper
import android.os.SystemClock
import android.view.KeyEvent
import android.view.View
import android.view.ViewGroup
import android.view.ViewTreeObserver
import android.view.WindowManager
import android.webkit.RenderProcessGoneDetail
import android.webkit.WebResourceRequest
import android.webkit.WebView
import android.webkit.WebViewClient
import android.webkit.WebViewRenderProcess
import android.webkit.WebViewRenderProcessClient
import android.widget.FrameLayout
import android.widget.TextView
import androidx.core.view.ViewCompat
import androidx.core.view.WindowCompat
import androidx.core.view.WindowInsetsCompat
import java.lang.ref.WeakReference
import java.util.Locale

/**
 * The whole app window: a web view on the UI the in-process engine serves on
 * 127.0.0.1. The view never leaves that origin; any other link opens in the
 * browser.
 *
 * The window is edge to edge: the page's backdrop is drawn behind the
 * transparent status and navigation bars, and the page keeps its controls
 * clear of them with the insets this activity hands it (see [insetScript]).
 */
class MainActivity : Activity() {

    private var webView: WebView? = null

    /**
     * The start-up splash. Android draws the logo alone (the system splash
     * from Android 12, the window background before it) and it stays until
     * the page has drawn its first frame: the window's first draw is held
     * until then. That frame is the page's own splash (gui/web/index.html),
     * the full poster with the logo at the same size and place, which stays
     * until the UI has its first data.
     *
     * Should the page not have drawn after [SPLASH_MAX_MS], the window draws
     * anyway, with [cover] over the unpainted web view: the same logo on the
     * same colour as the system splash (R.drawable.splash_window), until the
     * page has drawn. So that case does not show a blank web view either.
     */
    private var pageDrawn = false
    private val main = Handler(Looper.getMainLooper())

    /** Lets the window draw even if the page never says it has (it always should: it is served from this process). */
    private val pageLate = Runnable {
        if (!pagePainted) {
            val view = View(this).apply {
                background = getDrawable(R.drawable.splash_window)
                importantForAccessibility = View.IMPORTANT_FOR_ACCESSIBILITY_NO
            }
            cover = view
            addContentView(view, FrameLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.MATCH_PARENT))
        }
        showPage()
    }

    /** The page has drawn its first frame. */
    private var pagePainted = false

    /** Over the web view only when the window had to draw before the page did (see [pageLate]). */
    private var cover: View? = null

    /** A main-frame load is under way: the page has not drawn yet. */
    private var loading = false

    /** Set by [onStop]: the next [onStart] is a return from the background, see [checkPage]. */
    private var wasStopped = false

    /** A [checkPage] waits for the page's answer. */
    private var checking = false

    /** The page did not answer [checkPage] in time: its renderer is stuck. */
    private val pageSilent = Runnable {
        // A page in the middle of a load may drop the answer: ask again rather than end a healthy renderer.
        if (loading) checkPage() else endRenderer()
    }

    /** Unresponsive reports in a row from the renderer, reset when it answers again. */
    private var unresponsive = 0

    /**
     * Sets the --shell-inset-* custom properties of the page to the current
     * system bars and display cutout, in CSS pixels. WebView's own
     * env(safe-area-inset-*) covers a cutout at best, never the bars, so the
     * page's --safe-* variables (gui/web/src/styles/tokens.css) take the
     * larger of the two. Run on every inset change and on every page load.
     */
    private var insetScript = ""
    private val app: ShellApplication get() = application as ShellApplication

    override fun onCreate(savedInstanceState: Bundle?) {
        super.onCreate(savedInstanceState)
        edgeToEdge()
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
        holdSplash()
        view.loadUrl(info.url)
        askForNotifications()
    }

    /** Transparent system bars with light icons, and the window under the cutout too. */
    private fun edgeToEdge() {
        WindowCompat.setDecorFitsSystemWindows(window, false)
        @Suppress("DEPRECATION") // still what makes the bars transparent before Android 15
        run {
            window.statusBarColor = Color.TRANSPARENT
            window.navigationBarColor = Color.TRANSPARENT
        }
        if (Build.VERSION.SDK_INT >= 29) {
            // No translucent scrim behind the three-button bar or the gesture handle.
            window.isNavigationBarContrastEnforced = false
            window.isStatusBarContrastEnforced = false
        }
        if (Build.VERSION.SDK_INT >= 28) {
            window.attributes = window.attributes.apply {
                layoutInDisplayCutoutMode = if (Build.VERSION.SDK_INT >= 30) {
                    WindowManager.LayoutParams.LAYOUT_IN_DISPLAY_CUTOUT_MODE_ALWAYS
                } else {
                    WindowManager.LayoutParams.LAYOUT_IN_DISPLAY_CUTOUT_MODE_SHORT_EDGES
                }
            }
        }
        // The UI is dark: light icons on both bars.
        WindowCompat.getInsetsController(window, window.decorView).apply {
            isAppearanceLightStatusBars = false
            isAppearanceLightNavigationBars = false
        }
    }

    /**
     * Takes the window insets for the page. The bars and the cutout go to the
     * page as CSS variables. The keyboard instead shrinks the web view, as
     * adjustResize did before the window was edge to edge: the page is laid
     * out in what is left and the focused field stays in sight.
     */
    private fun applyInsets(view: WebView, insets: WindowInsetsCompat) {
        val bars = insets.getInsets(WindowInsetsCompat.Type.systemBars() or WindowInsetsCompat.Type.displayCutout())
        val ime = insets.getInsets(WindowInsetsCompat.Type.ime())
        val keyboard = insets.isVisible(WindowInsetsCompat.Type.ime()) && ime.bottom > bars.bottom
        val params = view.layoutParams as? ViewGroup.MarginLayoutParams
        val margin = if (keyboard) ime.bottom else 0
        if (params != null && params.bottomMargin != margin) {
            params.bottomMargin = margin
            view.layoutParams = params
        }
        val density = resources.displayMetrics.density
        fun css(px: Int) = String.format(Locale.US, "%.2fpx", px / density)
        // The keyboard covers the navigation bar (or sits on it, inside the margin).
        val bottom = if (keyboard) 0 else bars.bottom
        insetScript = "(function(){var s=document.documentElement&&document.documentElement.style;if(!s)return;" +
            "s.setProperty('--shell-inset-top','${css(bars.top)}');" +
            "s.setProperty('--shell-inset-right','${css(bars.right)}');" +
            "s.setProperty('--shell-inset-bottom','${css(bottom)}');" +
            "s.setProperty('--shell-inset-left','${css(bars.left)}');})()"
        view.evaluateJavascript(insetScript, null)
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
        // Replaces the web view's own handling: the page gets one answer, ours.
        ViewCompat.setOnApplyWindowInsetsListener(this) { v, insets ->
            applyInsets(v as WebView, insets)
            WindowInsetsCompat.CONSUMED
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

            // A new document starts without the variables: set them as early
            // as it exists, so that the first frame is already clear of the bars.
            override fun onPageCommitVisible(view: WebView, url: String?) {
                if (insetScript.isNotEmpty()) view.evaluateJavascript(insetScript, null)
                // The page's first frame is its own splash: the window can draw it.
                pagePainted = true
                cover?.let { (it.parent as? ViewGroup)?.removeView(it) }
                cover = null
                showPage()
            }

            override fun onPageStarted(view: WebView, url: String?, favicon: Bitmap?) {
                loading = true
            }

            override fun onPageFinished(view: WebView, url: String?) {
                loading = false
                if (insetScript.isNotEmpty()) view.evaluateJavascript(insetScript, null)
            }

            override fun onRenderProcessGone(view: WebView, detail: RenderProcessGoneDetail): Boolean {
                // The renderer was killed (memory pressure, a crash). The
                // engine is in this process and still runs: start the page
                // again on a fresh web view.
                (view.parent as? ViewGroup)?.removeView(view)
                view.destroy()
                webView = null
                main.removeCallbacks(pageLate)
                stopCheck()
                recreate()
                return true
            }
        }
        if (Build.VERSION.SDK_INT >= 29) {
            // A renderer that stops answering input is ended, which lands in onRenderProcessGone above.
            setWebViewRenderProcessClient(
                mainExecutor,
                object : WebViewRenderProcessClient() {
                    override fun onRenderProcessUnresponsive(view: WebView, renderer: WebViewRenderProcess?) {
                        // WebView also reports a slow first load as unresponsive: only a renderer that stays
                        // stuck across several reports is ended, and only within the restart budget.
                        if (++unresponsive >= UNRESPONSIVE_LIMIT && mayRestart()) {
                            unresponsive = 0
                            renderer?.terminate()
                        }
                    }

                    override fun onRenderProcessResponsive(view: WebView, renderer: WebViewRenderProcess?) {
                        unresponsive = 0
                    }
                },
            )
        }
    }

    /**
     * Back from the background: makes sure the page is still there (ticket
     * o86). A renderer that is stuck when the app comes back draws nothing,
     * and once the system has reclaimed the window's last frame in the
     * background, the web view shows only its background colour, for good:
     * nothing short of a restart of the app brought the UI back. So the page
     * must answer within [PAGE_CHECK_MS] that its UI is drawn. No answer: the
     * renderer is ended, and onRenderProcessGone starts the page again on a
     * fresh one (a new web view alone would get the same stuck renderer). An
     * answer without a UI: the page starts again on a fresh web view. The
     * engine keeps playing either way: it runs in this process.
     */
    private fun checkPage() {
        val view = webView ?: return
        stopCheck()
        checking = true
        main.postDelayed(pageSilent, PAGE_CHECK_MS)
        view.evaluateJavascript(PAGE_ALIVE_SCRIPT) { answer ->
            if (!checking || webView !== view) return@evaluateJavascript
            stopCheck()
            // A page still loading has not drawn yet; that it answered is enough.
            if (answer != "true" && !loading) restartPage()
        }
    }

    private fun stopCheck() {
        checking = false
        main.removeCallbacks(pageSilent)
    }

    /** Ends a renderer that does not answer; where that is not possible, starts the page again. */
    private fun endRenderer() {
        stopCheck()
        if (!mayRestart()) return
        val renderer = if (Build.VERSION.SDK_INT >= 29) webView?.webViewRenderProcess else null
        if (renderer?.terminate() != true) restartPage()
    }

    /**
     * Whether another automatic restart of the page is allowed: at most
     * [RESTART_LIMIT] within [RESTART_WINDOW_MS], counted across activity
     * instances, so a page that keeps failing on a slow device cannot reload
     * forever.
     */
    private fun mayRestart(): Boolean {
        val now = SystemClock.elapsedRealtime()
        restarts.removeAll { now - it > RESTART_WINDOW_MS }
        if (restarts.size >= RESTART_LIMIT) return false
        restarts.add(now)
        return true
    }

    /** A fresh web view on the page, the same way back as from a renderer crash. */
    private fun restartPage() {
        stopCheck()
        if (isFinishing || isDestroyed) return
        main.removeCallbacks(pageLate)
        recreate()
    }

    /** Keeps the system splash (or the window background) up until [showPage]. */
    private fun holdSplash() {
        val content = findViewById<View>(android.R.id.content)
        content.viewTreeObserver.addOnPreDrawListener(
            object : ViewTreeObserver.OnPreDrawListener {
                override fun onPreDraw(): Boolean {
                    if (!pageDrawn) return false
                    content.viewTreeObserver.removeOnPreDrawListener(this)
                    return true
                }
            },
        )
        if (Build.VERSION.SDK_INT >= 31) {
            // The system splash fades into the page's poster instead of cutting to it.
            splashScreen.setOnExitAnimationListener { splash ->
                splash.animate().alpha(0f).setDuration(SPLASH_FADE_MS).withEndAction { splash.remove() }
            }
        }
        main.postDelayed(pageLate, SPLASH_MAX_MS)
    }

    /** The page has drawn its first frame: let the window draw, once. */
    private fun showPage() {
        if (pageDrawn) return
        pageDrawn = true
        main.removeCallbacks(pageLate)
        findViewById<View>(android.R.id.content)?.invalidate()
    }

    private fun showStartError() {
        val message = getString(R.string.start_failed) + "\n\n" + (Engine.startError ?: "")
        setContentView(
            TextView(this).apply {
                text = message
                setTextColor(0xFFFFFFFF.toInt())
                // Opaque: the window background behind it is the splash logo.
                setBackgroundColor(getColor(R.color.app_background))
                setTextIsSelectable(true)
                fitsSystemWindows = true // the window is edge to edge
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
        app.multicast("screen", true)
        if (Engine.info != null) PlayerMonitor.add(app.playbackStarter)
        webView?.onResume()
        if (wasStopped) {
            wasStopped = false
            checkPage()
        }
    }

    override fun onStop() {
        // In the background the process can be killed without notice: have the
        // engine write the queue and position now (session resume).
        Engine.command("flush")
        webView?.onPause()
        wasStopped = true
        stopCheck()
        PlayerMonitor.remove(app.playbackStarter)
        if (app.mainActivity?.get() === this) app.mainActivity = null
        app.multicast("screen", false)
        super.onStop()
    }

    /**
     * While another Connect device plays the group's session, the volume keys
     * set that device's volume (PlaybackService.dispatchVolumeKey).
     */
    override fun dispatchKeyEvent(event: KeyEvent): Boolean =
        PlaybackService.dispatchVolumeKey(event) || super.dispatchKeyEvent(event)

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
        main.removeCallbacks(pageLate)
        stopCheck()
        webView?.let {
            (it.parent as? ViewGroup)?.removeView(it)
            it.destroy()
        }
        webView = null
        super.onDestroy()
    }

    private companion object {
        const val PREF_ASKED_NOTIFICATIONS = "asked_notifications"
        const val SPLASH_FADE_MS = 220L
        const val SPLASH_MAX_MS = 5_000L

        /** Unresponsive reports in a row before the renderer is ended. */
        const val UNRESPONSIVE_LIMIT = 3

        /** At most this many automatic page restarts within [RESTART_WINDOW_MS]. */
        const val RESTART_LIMIT = 2
        const val RESTART_WINDOW_MS = 60_000L

        /** Times of recent automatic restarts; outlives the activity across recreate(). */
        val restarts = ArrayDeque<Long>()

        /** How long the page has to answer [PAGE_ALIVE_SCRIPT] after a return from the background. */
        const val PAGE_CHECK_MS = 5_000L

        /** "true" when the page is the engine's UI and React has drawn into #root. */
        const val PAGE_ALIVE_SCRIPT =
            "(function(){var r=document.getElementById('root');" +
                "return location.hostname==='127.0.0.1'&&!!r&&r.childElementCount>0})()"
    }
}
