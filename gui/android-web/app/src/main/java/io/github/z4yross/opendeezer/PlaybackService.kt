package io.github.z4yross.opendeezer

import android.annotation.SuppressLint
import android.app.Notification
import android.app.NotificationChannel
import android.app.NotificationManager
import android.app.PendingIntent
import android.app.Service
import android.content.BroadcastReceiver
import android.content.Context
import android.content.Intent
import android.content.IntentFilter
import android.content.pm.ServiceInfo
import android.graphics.Bitmap
import android.graphics.BitmapFactory
import android.media.AudioAttributes
import android.media.AudioFocusRequest
import android.media.AudioManager
import android.net.wifi.WifiManager
import android.os.Build
import android.os.Handler
import android.os.IBinder
import android.os.Looper
import android.os.PowerManager
import android.os.SystemClock
import android.support.v4.media.MediaMetadataCompat
import android.support.v4.media.session.MediaSessionCompat
import android.support.v4.media.session.PlaybackStateCompat
import androidx.core.app.NotificationCompat
import androidx.core.app.NotificationManagerCompat
import androidx.core.content.ContextCompat
import androidx.media.session.MediaButtonReceiver
import java.net.HttpURLConnection
import java.net.URL
import java.util.concurrent.Executors

/**
 * Foreground media-playback service. The engine renders audio in this
 * process; the service keeps the process alive while the app is in the
 * background, publishes a media session (lock screen, notification, headset
 * buttons), arbitrates audio focus so that playback gives way to a phone call
 * or another media app, and holds the CPU and Wi-Fi awake while a track plays.
 *
 * It starts when the engine starts playing (see ShellApplication) and stops
 * itself after [IDLE_STOP_MS] without playback, or when the app is swiped
 * away.
 */
class PlaybackService : Service() {

    private var session: MediaSessionCompat? = null
    private var audioManager: AudioManager? = null
    private var focusRequest: AudioFocusRequest? = null
    private var hasFocus = false
    private var pausedByFocusLoss = false
    private var lastNotifKey = ""
    private var idleSince = 0L
    private var monitored = false
    private var noisyRegistered = false

    private var wakeLock: PowerManager.WakeLock? = null
    private var wifiLock: WifiManager.WifiLock? = null

    // Artwork for the lock screen and the notification. artUrl is the image
    // loaded or loading; artBitmap is set once it is decoded.
    private var artUrl: String? = null
    private var artBitmap: Bitmap? = null
    private var lastState = NowPlaying()
    private val artLoader = Executors.newSingleThreadExecutor { r ->
        Thread(r, "artwork").apply { isDaemon = true }
    }
    private val main = Handler(Looper.getMainLooper())

    private val stateListener = PlayerMonitor.Listener { onState(it) }

    private val focusListener = AudioManager.OnAudioFocusChangeListener { change ->
        when (change) {
            AudioManager.AUDIOFOCUS_LOSS -> {
                hasFocus = false
                pausedByFocusLoss = false
                if (lastState.isPlaying) Engine.command("pause")
            }
            AudioManager.AUDIOFOCUS_LOSS_TRANSIENT -> {
                if (lastState.isPlaying) {
                    pausedByFocusLoss = true
                    Engine.command("pause")
                    // Give the audio device back, so that the call has it.
                    Engine.command("suspend-output", 1)
                }
            }
            AudioManager.AUDIOFOCUS_GAIN -> {
                hasFocus = true
                Engine.command("suspend-output", 0)
                if (pausedByFocusLoss) {
                    pausedByFocusLoss = false
                    Engine.command("play")
                }
            }
            // AUDIOFOCUS_LOSS_TRANSIENT_CAN_DUCK: keep playing; the system ducks.
        }
    }

    /** Headphones unplugged, Bluetooth gone: do not go on through the speaker. */
    private val noisyReceiver = object : BroadcastReceiver() {
        override fun onReceive(context: Context, intent: Intent) {
            if (intent.action == AudioManager.ACTION_AUDIO_BECOMING_NOISY && lastState.isActive) {
                Engine.command("pause")
            }
        }
    }

    @SuppressLint("WakelockTimeout") // held while a track plays, released in onState / onDestroy
    override fun onCreate() {
        super.onCreate()
        running = true
        audioManager = getSystemService(Context.AUDIO_SERVICE) as AudioManager
        wakeLock = (getSystemService(Context.POWER_SERVICE) as PowerManager)
            .newWakeLock(PowerManager.PARTIAL_WAKE_LOCK, "OpenDeezerWeb:playback")
            .apply { setReferenceCounted(false) }
        @Suppress("DEPRECATION") // WIFI_MODE_FULL_LOW_LATENCY needs API 29 and a visible activity
        wifiLock = (applicationContext.getSystemService(Context.WIFI_SERVICE) as WifiManager)
            .createWifiLock(WifiManager.WIFI_MODE_FULL_HIGH_PERF, "OpenDeezerWeb:playback")
            .apply { setReferenceCounted(false) }
        createChannel()
        session = MediaSessionCompat(this, "OpenDeezerWeb").apply {
            setCallback(object : MediaSessionCompat.Callback() {
                override fun onPlay() = Engine.command("play")
                override fun onPause() = Engine.command("pause")
                override fun onSkipToNext() = Engine.command("next")
                override fun onSkipToPrevious() = Engine.command("prev")
                override fun onSeekTo(pos: Long) = Engine.command("seek", pos)
                override fun onStop() = Engine.command("stop")
            })
            isActive = true
        }
    }

    override fun onStartCommand(intent: Intent?, flags: Int, startId: Int): Int {
        session?.let { MediaButtonReceiver.handleIntent(it, intent) }
        val notif = buildNotification(lastState)
        if (Build.VERSION.SDK_INT >= 29) {
            startForeground(NOTIF_ID, notif, ServiceInfo.FOREGROUND_SERVICE_TYPE_MEDIA_PLAYBACK)
        } else {
            startForeground(NOTIF_ID, notif)
        }
        if (Engine.info == null) {
            // Started with no engine (a media button after the process died):
            // there is nothing to control, so do not stay with a dead
            // notification the user cannot dismiss.
            stopForeground(STOP_FOREGROUND_REMOVE)
            stopSelf(startId)
            return START_NOT_STICKY
        }
        if (!monitored) {
            monitored = true
            idleSince = 0L
            PlayerMonitor.add(stateListener)
        }
        return START_NOT_STICKY
    }

    override fun onTaskRemoved(rootIntent: Intent?) {
        // Swiped from recents: stop playback and the service, so that no
        // audio outlives the visible app.
        Engine.command("stop")
        stopForeground(STOP_FOREGROUND_REMOVE)
        stopSelf()
        super.onTaskRemoved(rootIntent)
    }

    override fun onDestroy() {
        running = false
        if (monitored) {
            monitored = false
            PlayerMonitor.remove(stateListener)
        }
        setNoisyReceiver(false)
        abandonFocus()
        // Never leave the output suspended once focus handling goes away.
        Engine.command("suspend-output", 0)
        holdLocks(false)
        artLoader.shutdownNow()
        session?.release()
        session = null
        stopForeground(STOP_FOREGROUND_REMOVE)
        super.onDestroy()
    }

    override fun onBind(intent: Intent?): IBinder? = null

    private fun onState(st: NowPlaying) {
        if (st.isPlaying && !hasFocus) requestFocus()
        holdLocks(st.isActive)
        setNoisyReceiver(st.isActive)
        lastState = st
        ensureArtwork(st.artworkUrl)
        applyToSession(st)

        // Nothing has played for a while (and no call is holding a paused
        // track): let go of the notification and of the process priority.
        val now = SystemClock.elapsedRealtime()
        if (st.isActive || pausedByFocusLoss) {
            idleSince = 0L
        } else if (idleSince == 0L) {
            idleSince = now
        } else if (now - idleSince > IDLE_STOP_MS) {
            stopForeground(STOP_FOREGROUND_REMOVE)
            stopSelf()
        }
    }

    @SuppressLint("WakelockTimeout")
    private fun holdLocks(on: Boolean) {
        runCatching {
            wakeLock?.let { if (on && !it.isHeld) it.acquire() else if (!on && it.isHeld) it.release() }
            wifiLock?.let { if (on && !it.isHeld) it.acquire() else if (!on && it.isHeld) it.release() }
        }
        (application as? ShellApplication)?.multicast("playback", on)
    }

    private fun setNoisyReceiver(on: Boolean) {
        if (on == noisyRegistered) return
        noisyRegistered = on
        if (on) {
            ContextCompat.registerReceiver(
                this,
                noisyReceiver,
                IntentFilter(AudioManager.ACTION_AUDIO_BECOMING_NOISY),
                ContextCompat.RECEIVER_NOT_EXPORTED,
            )
        } else {
            runCatching { unregisterReceiver(noisyReceiver) }
        }
    }

    /** Publishes [st] to the media session and the notification. */
    private fun applyToSession(st: NowPlaying) {
        val s = session ?: return
        val art = currentArt(st.artworkUrl)
        val meta = MediaMetadataCompat.Builder()
            .putString(MediaMetadataCompat.METADATA_KEY_TITLE, st.title.ifEmpty { getString(R.string.app_name) })
            .putString(MediaMetadataCompat.METADATA_KEY_ARTIST, st.artist)
            .putString(MediaMetadataCompat.METADATA_KEY_ALBUM, st.album)
            .putLong(MediaMetadataCompat.METADATA_KEY_DURATION, st.durationMs)
        // Both keys: lock screens differ in which one they read.
        art?.let {
            meta.putBitmap(MediaMetadataCompat.METADATA_KEY_ALBUM_ART, it)
            meta.putBitmap(MediaMetadataCompat.METADATA_KEY_ART, it)
        }
        s.setMetadata(meta.build())

        val playbackState = when (st.state) {
            "playing" -> PlaybackStateCompat.STATE_PLAYING
            "paused" -> PlaybackStateCompat.STATE_PAUSED
            "loading" -> PlaybackStateCompat.STATE_BUFFERING
            "error" -> PlaybackStateCompat.STATE_ERROR
            else -> PlaybackStateCompat.STATE_STOPPED
        }
        s.setPlaybackState(
            PlaybackStateCompat.Builder()
                .setActions(
                    PlaybackStateCompat.ACTION_PLAY or PlaybackStateCompat.ACTION_PAUSE or
                        PlaybackStateCompat.ACTION_PLAY_PAUSE or PlaybackStateCompat.ACTION_STOP or
                        PlaybackStateCompat.ACTION_SKIP_TO_NEXT or PlaybackStateCompat.ACTION_SKIP_TO_PREVIOUS or
                        PlaybackStateCompat.ACTION_SEEK_TO,
                )
                .setState(playbackState, st.positionMs, if (st.isPlaying) 1f else 0f)
                .build(),
        )

        // The notification changes with the track, the state and the artwork;
        // the position travels in the session state.
        val key = "${st.id}|${st.state}|${st.durationMs}|${art != null}"
        if (key != lastNotifKey) {
            lastNotifKey = key
            runCatching { NotificationManagerCompat.from(this).notify(NOTIF_ID, buildNotification(st)) }
        }
    }

    /** The decoded artwork if it belongs to [url] (a fast skip may have replaced it). */
    private fun currentArt(url: String?): Bitmap? =
        if (!url.isNullOrBlank() && url == artUrl) artBitmap else null

    /** Loads the track artwork off the main thread, then refreshes the session. Best effort. */
    private fun ensureArtwork(url: String?) {
        if (url.isNullOrBlank()) {
            artUrl = null
            artBitmap = null
            return
        }
        if (url == artUrl) return
        artUrl = url
        artBitmap = null
        if (!url.startsWith("https://")) return
        runCatching {
            artLoader.execute {
                val bmp = fetchBitmap(url) ?: return@execute
                main.post {
                    if (artUrl == url && session != null) {
                        artBitmap = bmp
                        applyToSession(lastState)
                    }
                }
            }
        }
    }

    private fun fetchBitmap(url: String): Bitmap? = runCatching {
        val conn = URL(url).openConnection() as HttpURLConnection
        try {
            conn.connectTimeout = 8000
            conn.readTimeout = 8000
            conn.instanceFollowRedirects = false
            if (conn.responseCode != 200 || conn.contentLength > MAX_ART_BYTES) return@runCatching null
            val bytes = conn.inputStream.use { input ->
                val out = java.io.ByteArrayOutputStream()
                val buf = ByteArray(16 * 1024)
                while (true) {
                    val n = input.read(buf)
                    if (n < 0) break
                    out.write(buf, 0, n)
                    if (out.size() > MAX_ART_BYTES) return@runCatching null
                }
                out.toByteArray()
            }
            BitmapFactory.decodeByteArray(bytes, 0, bytes.size)
        } finally {
            conn.disconnect()
        }
    }.getOrNull()

    private fun requestFocus() {
        val am = audioManager ?: return
        val granted = if (Build.VERSION.SDK_INT >= 26) {
            val req = focusRequest ?: AudioFocusRequest.Builder(AudioManager.AUDIOFOCUS_GAIN)
                .setAudioAttributes(
                    AudioAttributes.Builder()
                        .setUsage(AudioAttributes.USAGE_MEDIA)
                        .setContentType(AudioAttributes.CONTENT_TYPE_MUSIC)
                        .build(),
                )
                .setOnAudioFocusChangeListener(focusListener)
                .build()
                .also { focusRequest = it }
            am.requestAudioFocus(req)
        } else {
            @Suppress("DEPRECATION")
            am.requestAudioFocus(focusListener, AudioManager.STREAM_MUSIC, AudioManager.AUDIOFOCUS_GAIN)
        }
        hasFocus = granted == AudioManager.AUDIOFOCUS_REQUEST_GRANTED
        if (hasFocus) {
            // A grant right after a transient loss may come without an
            // AUDIOFOCUS_GAIN callback: take the output back here too.
            pausedByFocusLoss = false
            Engine.command("suspend-output", 0)
        }
    }

    private fun abandonFocus() {
        val am = audioManager ?: return
        if (Build.VERSION.SDK_INT >= 26) {
            focusRequest?.let { am.abandonAudioFocusRequest(it) }
        } else {
            @Suppress("DEPRECATION")
            am.abandonAudioFocus(focusListener)
        }
        hasFocus = false
    }

    private fun createChannel() {
        if (Build.VERSION.SDK_INT < 26) return
        val nm = getSystemService(Context.NOTIFICATION_SERVICE) as NotificationManager
        nm.createNotificationChannel(
            NotificationChannel(CHANNEL_ID, getString(R.string.notif_channel_playback), NotificationManager.IMPORTANCE_LOW),
        )
    }

    private fun buildNotification(st: NowPlaying): Notification {
        val contentIntent = packageManager.getLaunchIntentForPackage(packageName)?.let {
            PendingIntent.getActivity(this, 0, it, PendingIntent.FLAG_UPDATE_CURRENT or PendingIntent.FLAG_IMMUTABLE)
        }
        fun action(icon: Int, label: Int, action: Long) = NotificationCompat.Action(
            icon,
            getString(label),
            MediaButtonReceiver.buildMediaButtonPendingIntent(this, action),
        )
        return NotificationCompat.Builder(this, CHANNEL_ID)
            .setSmallIcon(R.drawable.ic_stat_logo)
            .setLargeIcon(currentArt(st.artworkUrl))
            .setContentTitle(st.title.ifEmpty { getString(R.string.app_name) })
            .setContentText(st.artist)
            .setContentIntent(contentIntent)
            .setOnlyAlertOnce(true)
            .setVisibility(NotificationCompat.VISIBILITY_PUBLIC)
            .addAction(action(android.R.drawable.ic_media_previous, R.string.action_previous, PlaybackStateCompat.ACTION_SKIP_TO_PREVIOUS))
            .addAction(
                if (st.isActive) {
                    action(android.R.drawable.ic_media_pause, R.string.action_pause, PlaybackStateCompat.ACTION_PAUSE)
                } else {
                    action(android.R.drawable.ic_media_play, R.string.action_play, PlaybackStateCompat.ACTION_PLAY)
                },
            )
            .addAction(action(android.R.drawable.ic_media_next, R.string.action_next, PlaybackStateCompat.ACTION_SKIP_TO_NEXT))
            .setStyle(
                androidx.media.app.NotificationCompat.MediaStyle()
                    .setMediaSession(session?.sessionToken)
                    .setShowActionsInCompactView(0, 1, 2),
            )
            .build()
    }

    companion object {
        /** Whether the service exists (main thread). */
        @Volatile
        var running = false
            private set

        private const val CHANNEL_ID = "playback"
        private const val NOTIF_ID = 1
        private const val IDLE_STOP_MS = 10 * 60 * 1000L
        private const val MAX_ART_BYTES = 4 * 1024 * 1024

        fun start(context: Context) {
            // Refused by the system when the app is not in the foreground:
            // best effort.
            runCatching {
                ContextCompat.startForegroundService(context, Intent(context, PlaybackService::class.java))
            }
        }
    }
}
