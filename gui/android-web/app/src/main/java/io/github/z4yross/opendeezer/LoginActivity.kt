package io.github.z4yross.opendeezer

import android.annotation.SuppressLint
import android.app.Activity
import android.graphics.Typeface
import android.os.Bundle
import android.os.Handler
import android.os.Looper
import android.view.Gravity
import android.view.ViewGroup
import android.view.WindowManager
import android.webkit.CookieManager
import android.webkit.WebResourceRequest
import android.webkit.WebView
import android.webkit.WebViewClient
import android.widget.Button
import android.widget.LinearLayout
import android.widget.TextView

/**
 * Deezer's own sign-in page. The web UI asks for it (POST
 * /api/auth/web-login), the engine passes the request on, and this screen
 * answers it: with the `arl` cookie once Deezer has set it, or with nothing
 * when it is closed first.
 *
 * The cookie value goes to the engine and nowhere else: it is not logged, not
 * kept in a field, not saved in instance state. When the screen closes, the
 * whole web session is forgotten.
 */
class LoginActivity : Activity() {

    private var requestId = 0L
    private var answered = false
    private var webView: WebView? = null
    private val main = Handler(Looper.getMainLooper())

    /** Once a second: was the cookie set by a page that never "finished"? was the request withdrawn? */
    private val tick = object : Runnable {
        override fun run() {
            if (answered || isFinishing) return
            if (!Native.loginPending(requestId)) {
                // Cancelled from the UI, or timed out on the engine's side.
                answered = true
                finish()
                return
            }
            if (!capture()) main.postDelayed(this, 1000)
        }
    }

    @SuppressLint("SetJavaScriptEnabled")
    override fun onCreate(savedInstanceState: Bundle?) {
        super.onCreate(savedInstanceState)
        requestId = intent.getLongExtra(EXTRA_REQUEST, 0)
        if (requestId == 0L || Engine.info == null || !Native.loginPending(requestId)) {
            answered = true
            finish()
            return
        }
        // A password is typed here: keep it out of screenshots and recents.
        window.addFlags(WindowManager.LayoutParams.FLAG_SECURE)
        // Start from a clean slate, so that a previous account is not offered.
        Engine.forgetWebSession()

        val density = resources.displayMetrics.density
        val pad = (12 * density).toInt()
        val header = LinearLayout(this).apply {
            orientation = LinearLayout.HORIZONTAL
            gravity = Gravity.CENTER_VERTICAL
            setPadding(pad, pad / 2, pad / 2, pad / 2)
            addView(
                TextView(context).apply {
                    text = getString(R.string.login_title)
                    setTextColor(0xFFFFFFFF.toInt())
                    textSize = 17f
                    typeface = Typeface.DEFAULT_BOLD
                },
                LinearLayout.LayoutParams(0, ViewGroup.LayoutParams.WRAP_CONTENT, 1f),
            )
            addView(
                Button(context, null, android.R.attr.borderlessButtonStyle).apply {
                    text = getString(R.string.login_close)
                    setTextColor(0xFFFFFFFF.toInt())
                    setOnClickListener { finish() }
                },
            )
        }
        val view = WebView(this).apply {
            CookieManager.getInstance().setAcceptThirdPartyCookies(this, true)
            settings.javaScriptEnabled = true
            settings.domStorageEnabled = true
            settings.allowFileAccess = false
            settings.allowContentAccess = false
            webViewClient = object : WebViewClient() {
                // The sign-in may pass through other sites (a social login),
                // but only over HTTPS.
                override fun shouldOverrideUrlLoading(view: WebView, request: WebResourceRequest): Boolean =
                    request.url.scheme != "https"

                override fun onPageFinished(view: WebView, url: String?) {
                    super.onPageFinished(view, url)
                    capture()
                }
            }
        }
        webView = view
        setContentView(
            LinearLayout(this).apply {
                orientation = LinearLayout.VERTICAL
                addView(header, LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT))
                addView(view, LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, 0, 1f))
            },
        )
        view.loadUrl(LOGIN_URL)
        main.postDelayed(tick, 1000)
    }

    /** Hands the `arl` cookie to the engine if Deezer has set it. Returns whether it did. */
    private fun capture(): Boolean {
        if (answered) return true
        val arl = readArl() ?: return false
        answered = true
        Native.loginFinish(requestId, arl)
        finish()
        return true
    }

    private fun readArl(): String? {
        val cm = CookieManager.getInstance()
        // The cookie is HttpOnly: a page cannot read it, CookieManager can.
        val raw = cm.getCookie("https://www.deezer.com") ?: return null
        return raw.split(";")
            .map { it.trim() }
            .firstOrNull { it.startsWith("arl=") }
            ?.substringAfter("arl=")
            ?.takeIf { it.length > 20 }
    }

    @Deprecated("Deprecated in Java")
    override fun onBackPressed() {
        val view = webView
        if (view != null && view.canGoBack()) view.goBack() else finish()
    }

    override fun onDestroy() {
        main.removeCallbacks(tick)
        if (!answered && requestId != 0L) {
            answered = true
            Native.loginFinish(requestId, null) // closed without a session
        }
        webView?.let {
            it.stopLoading()
            (it.parent as? ViewGroup)?.removeView(it)
            it.destroy()
            // Nothing of the web session outlives the screen.
            Engine.forgetWebSession()
        }
        webView = null
        super.onDestroy()
    }

    companion object {
        const val EXTRA_REQUEST = "request"
        private const val LOGIN_URL = "https://www.deezer.com/login"
    }
}
