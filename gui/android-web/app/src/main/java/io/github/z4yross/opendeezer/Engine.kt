package io.github.z4yross.opendeezer

import android.content.Context
import android.net.Uri
import android.webkit.CookieManager
import android.webkit.WebStorage
import org.json.JSONObject
import java.util.concurrent.ExecutorService
import java.util.concurrent.Executors

/** What the engine plays, as the media notification needs it. */
data class NowPlaying(
    val state: String = "stopped",
    val id: String = "",
    val title: String = "",
    val artist: String = "",
    val album: String = "",
    val artworkUrl: String = "",
    val positionMs: Long = 0,
    val durationMs: Long = 0,
    /** "episode" for a podcast episode, empty for a song. */
    val kind: String = "",
    /** Another Connect device's player, while it holds the group's session. */
    val remote: RemotePlayback? = null,
) {
    val isPlaying: Boolean get() = state == "playing"

    /** A podcast episode: the session offers skips of a few seconds. */
    val isEpisode: Boolean get() = kind == "episode"

    /** Playing, or about to: the states that need the foreground service. */
    val isActive: Boolean get() = state == "playing" || state == "loading"

    /**
     * Another device plays the group's session while this one does not: the
     * playback service runs, so that the volume keys reach that device.
     */
    val remoteActive: Boolean get() = remote?.playing?.isActive == true

    /**
     * Another device holds the group's session, playing or paused: play,
     * pause and the volume act on it, where the session is.
     */
    val remoteHeld: Boolean get() = remote?.playing?.state.let { it == "playing" || it == "paused" || it == "loading" }
}

/** The Connect device that holds the group's session, and what it plays. */
data class RemotePlayback(
    val device: String,
    /** Its player's volume, 0..100. */
    val volume: Int,
    val playing: NowPlaying,
)

/**
 * The in-process engine and the address of its web server. One per process:
 * it is started by the first activity and lives until the process ends.
 */
object Engine {
    /** Where the UI is served and the cookie that opens it. */
    class Info(val url: String, val cookie: String, val secret: String) {
        private val uri: Uri = Uri.parse(url)
        val origin: String = "${uri.scheme}://${uri.authority}"

        /** Whether [u] is a page of the engine's own server. */
        fun owns(u: Uri?): Boolean =
            u != null && u.scheme == uri.scheme && u.host == "127.0.0.1" && u.port == uri.port
    }

    /**
     * The loopback port of the UI. A stable one keeps the page's origin, and
     * with it its localStorage, across launches; the engine picks a free one
     * when this one is taken.
     */
    private const val PORT = 7655

    @Volatile
    var info: Info? = null
        private set

    /** Why the engine did not start, for the screen that says so. */
    @Volatile
    var startError: String? = null
        private set

    /** Engine calls that may wait on the network (next, previous, play). */
    private val commands: ExecutorService = Executors.newSingleThreadExecutor { r ->
        Thread(r, "engine-commands").apply { isDaemon = true }
    }

    /** Starts the engine if it is not running. Returns null on failure, see [startError]. */
    @Synchronized
    fun ensureStarted(context: Context): Info? {
        info?.let { return it }
        return try {
            val answer = JSONObject(Native.start(context.filesDir.absolutePath, PORT))
            val error = answer.optString("error")
            if (error.isNotEmpty()) {
                startError = error
                null
            } else {
                Info(answer.getString("url"), answer.getString("cookie"), answer.getString("secret")).also {
                    info = it
                    startError = null
                }
            }
        } catch (t: Throwable) { // UnsatisfiedLinkError included: no library for this ABI
            startError = t.message ?: t.javaClass.simpleName
            null
        }
    }

    /**
     * Gives this app's web views the cookie the engine's server asks for. The
     * loopback interface is shared by every app on the device; the cookie is
     * what tells this app's web view from the rest. It is a session cookie,
     * new at every start of the engine.
     */
    fun installCookie() {
        val i = info ?: return
        CookieManager.getInstance().apply {
            setAcceptCookie(true)
            setCookie(i.origin, "${i.cookie}=${i.secret}; Path=/; HttpOnly; SameSite=Strict")
        }
    }

    /**
     * Forgets everything the sign-in page left behind (the web session with
     * its cookies and storage), then puts the engine's cookie back: the
     * session lives in the engine from now on, not in a browser profile.
     */
    fun forgetWebSession() {
        val cm = CookieManager.getInstance()
        cm.removeAllCookies(null)
        installCookie() // queued behind the removal
        cm.flush()
        val storage = WebStorage.getInstance()
        for (origin in listOf("https://www.deezer.com", "https://deezer.com", "https://account.deezer.com")) {
            storage.deleteOrigin(origin)
        }
    }

    fun state(): NowPlaying = try {
        val o = JSONObject(Native.state())
        nowPlaying(o).copy(
            remote = o.optJSONObject("remote")?.let {
                RemotePlayback(
                    device = it.optString("device"),
                    volume = it.optInt("volume").coerceIn(0, 100),
                    playing = nowPlaying(it),
                )
            },
        )
    } catch (t: Throwable) {
        NowPlaying()
    }

    private fun nowPlaying(o: JSONObject) = NowPlaying(
        state = o.optString("state", "stopped"),
        id = o.optString("id"),
        title = o.optString("title"),
        artist = o.optString("artist"),
        album = o.optString("album"),
        artworkUrl = o.optString("artworkUrl"),
        positionMs = o.optLong("positionMs"),
        durationMs = o.optLong("durationMs"),
        kind = o.optString("kind"),
    )

    /** Runs a transport command off the calling thread. */
    fun command(name: String, arg: Long = 0) {
        if (info == null) return
        commands.execute { runCatching { Native.command(name, arg) } }
    }
}
