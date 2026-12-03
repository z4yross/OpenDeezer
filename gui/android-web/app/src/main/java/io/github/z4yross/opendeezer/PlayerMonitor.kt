package io.github.z4yross.opendeezer

import android.os.Handler
import android.os.Looper
import java.util.concurrent.CopyOnWriteArraySet
import java.util.concurrent.Executors
import java.util.concurrent.ScheduledFuture
import java.util.concurrent.TimeUnit

/**
 * Polls the engine's now-playing state once a second while somebody needs it
 * (the visible activity, the playback service) and hands it to its listeners
 * on the main thread. The web UI has its own event stream; this is only for
 * the native side: the notification, the media session, the locks.
 */
object PlayerMonitor {
    fun interface Listener {
        fun onState(state: NowPlaying)
    }

    private val main = Handler(Looper.getMainLooper())
    private val poller = Executors.newSingleThreadScheduledExecutor { r ->
        Thread(r, "player-monitor").apply { isDaemon = true }
    }
    private val listeners = CopyOnWriteArraySet<Listener>()
    private var task: ScheduledFuture<*>? = null

    @Volatile
    var last: NowPlaying = NowPlaying()
        private set

    /** Main thread only. Polling runs while there is at least one listener. */
    fun add(listener: Listener) {
        listeners.add(listener)
        if (task == null) {
            task = poller.scheduleWithFixedDelay(::poll, 0, 1, TimeUnit.SECONDS)
        }
    }

    /** Main thread only. */
    fun remove(listener: Listener) {
        listeners.remove(listener)
        if (listeners.isEmpty()) {
            task?.cancel(false)
            task = null
        }
    }

    private fun poll() {
        if (Engine.info == null) return
        val state = Engine.state()
        last = state
        main.post { for (l in listeners) l.onState(state) }
    }
}
