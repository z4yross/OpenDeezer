package io.github.z4yross.opendeezer

import android.app.Activity
import android.app.Application
import android.content.Intent
import android.os.Handler
import android.os.Looper
import java.lang.ref.WeakReference

/**
 * Owns what outlives an activity: the watch for sign-in requests and the rule
 * that playback means a foreground service.
 */
class ShellApplication : Application() {

    private val main = Handler(Looper.getMainLooper())
    private var loginWatch: Thread? = null

    /** The visible main activity, to open the sign-in screen from. */
    var mainActivity: WeakReference<Activity>? = null

    /**
     * Starts the playback service when the engine starts playing. Registered
     * while the main activity is visible, which is also the only time the
     * system lets an app start a foreground service.
     */
    val playbackStarter = PlayerMonitor.Listener { state ->
        if (state.isActive && !PlaybackService.running) PlaybackService.start(this)
    }

    /** Called once the engine runs. Idempotent. */
    fun onEngineStarted() {
        if (loginWatch != null) return
        loginWatch = Thread({
            var last = 0L
            while (true) {
                // Blocks until the web UI asks for Deezer's sign-in page.
                val id = runCatching { Native.loginAwait(last) }.getOrDefault(0L)
                if (id == 0L) break
                last = id
                main.post { openLogin(id) }
            }
        }, "login-watch").apply {
            isDaemon = true
            start()
        }
    }

    private fun openLogin(id: Long) {
        val from = mainActivity?.get()
        val intent = Intent(this, LoginActivity::class.java).putExtra(LoginActivity.EXTRA_REQUEST, id)
        val started = runCatching {
            if (from != null) {
                from.startActivity(intent)
            } else {
                startActivity(intent.addFlags(Intent.FLAG_ACTIVITY_NEW_TASK))
            }
        }.isSuccess
        if (!started) Native.loginFinish(id, null)
    }
}
