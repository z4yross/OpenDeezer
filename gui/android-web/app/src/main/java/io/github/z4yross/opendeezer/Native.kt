package io.github.z4yross.opendeezer

/**
 * The engine: corelib built for Android as libopendeezer.so, with the web UI
 * embedded (see corelib/webapp_android.go for the other side of each
 * function). Loading the class loads the library, which may throw
 * [UnsatisfiedLinkError]; [Engine] is the only caller that has to care.
 */
object Native {
    init {
        System.loadLibrary("opendeezer")
    }

    /**
     * Starts the engine's web server on 127.0.0.1, or returns the running
     * one. Answers JSON: `{"url","cookie","secret"}` or `{"error"}`.
     */
    @JvmStatic external fun start(dataDir: String, port: Int): String

    /** Now-playing state for the media notification, as JSON. */
    @JvmStatic external fun state(): String

    /**
     * Transport command: play, pause, toggle, next, prev, stop, seek,
     * suspend-output; remote-pause, remote-next, remote-prev, remote-seek and
     * remote-volume (0..100) for the Connect device holding the session.
     */
    @JvmStatic external fun command(name: String, arg: Long): Boolean

    /** Blocks until the web UI asks for the sign-in screen; 0 when the engine is gone. */
    @JvmStatic external fun loginAwait(after: Long): Long

    /** Whether sign-in request [id] still waits for an answer. */
    @JvmStatic external fun loginPending(id: Long): Boolean

    /** Answers sign-in request [id]; a null [arl] means the screen was closed. */
    @JvmStatic external fun loginFinish(id: Long, arl: String?): Boolean
}
