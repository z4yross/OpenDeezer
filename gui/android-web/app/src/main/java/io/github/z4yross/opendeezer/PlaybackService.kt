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
import android.support.v4.media.session.MediaControllerCompat
import android.support.v4.media.session.MediaSessionCompat
import android.support.v4.media.session.PlaybackStateCompat
import android.view.KeyEvent
import androidx.core.app.NotificationCompat
import androidx.core.app.NotificationManagerCompat
import androidx.core.content.ContextCompat
import androidx.media.VolumeProviderCompat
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

    // While another Connect device holds the group's session (playing or
    // paused), the media session shows that device and plays "remotely": its
    // volume provider takes the phone's volume keys and the system's volume
    // slider, and sends them to that device. Null while the session is local.
    private var remoteVolume: VolumeProviderCompat? = null
    // The other device as last shown, and the rule for when it is (RemoteGate).
    private var lastRemote: RemotePlayback? = null
    private val remoteGate = RemoteGate(REMOTE_GRACE_MS)
    // When this device's audio output was parked (0 while it is not): nothing
    // plays here while another device holds the session, and the engine's
    // output, started at sign-in, would otherwise stay open playing silence.
    // Parked, it also leaves AudioManager.isMusicActive to the other apps.
    private var outputParkedAt = 0L
    // When the volume was last changed here. The engine reports the volume
    // asked for until the device has answered; this covers the last poll.
    private var remoteVolumeSetAt = 0L
    // Keeps the CPU up for a moment after a command for the other device, so
    // that it leaves even with the screen off.
    private var commandLock: PowerManager.WakeLock? = null

    // Artwork for the lock screen and the notification. artUrl is the image
    // loaded or loading; artBitmap is set once it is decoded.
    private var artUrl: String? = null
    private var artBitmap: Bitmap? = null
    private var lastState = NowPlaying()
    // What the media session shows: lastState, or the other device's player.
    private var lastShown = NowPlaying()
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
                if (outputParkedAt == 0L) Engine.command("suspend-output", 0)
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
        val power = getSystemService(Context.POWER_SERVICE) as PowerManager
        wakeLock = power.newWakeLock(PowerManager.PARTIAL_WAKE_LOCK, "OpenDeezerWeb:playback")
            .apply { setReferenceCounted(false) }
        commandLock = power.newWakeLock(PowerManager.PARTIAL_WAKE_LOCK, "OpenDeezerWeb:remote-command")
            .apply { setReferenceCounted(false) }
        @Suppress("DEPRECATION") // WIFI_MODE_FULL_LOW_LATENCY needs API 29 and a visible activity
        wifiLock = (applicationContext.getSystemService(Context.WIFI_SERVICE) as WifiManager)
            .createWifiLock(WifiManager.WIFI_MODE_FULL_HIGH_PERF, "OpenDeezerWeb:playback")
            .apply { setReferenceCounted(false) }
        createChannel()
        session = MediaSessionCompat(this, "OpenDeezerWeb").apply {
            setCallback(object : MediaSessionCompat.Callback() {
                // Remote: resume where the session is, not the hand-over of "play".
                override fun onPlay() = if (remoteTarget()) transport("resume") else Engine.command("play")
                override fun onPause() = transport("pause")
                override fun onSkipToNext() = transport("next")
                override fun onSkipToPrevious() = transport("prev")
                override fun onSeekTo(pos: Long) = transport("seek", pos)
                override fun onRewind() = skip(-SKIP_MS)
                override fun onFastForward() = skip(SKIP_MS)
                override fun onStop() = Engine.command("stop")
            })
            isActive = true
        }
    }

    override fun onStartCommand(intent: Intent?, flags: Int, startId: Int): Int {
        session?.let { MediaButtonReceiver.handleIntent(it, intent) }
        val notif = buildNotification(lastShown)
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
        runCatching { commandLock?.let { if (it.isHeld) it.release() } }
        artLoader.shutdownNow()
        remoteVolume = null
        remoteKeys = null
        lastRemote = null
        outputParkedAt = 0L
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
        updateRemoteVolume(st)
        val shown = lastRemote?.takeIf { remoteVolume != null }?.playing ?: st
        lastShown = shown
        ensureArtwork(shown.artworkUrl)
        applyToSession(shown)

        // Nothing has played for a while, here or on the device this one
        // controls (and no call is holding a paused track): let go of the
        // notification and of the process priority.
        val now = SystemClock.elapsedRealtime()
        if (st.isActive || (remoteVolume != null && shown.isActive) || pausedByFocusLoss) {
            idleSince = 0L
        } else if (idleSince == 0L) {
            idleSince = now
        } else if (now - idleSince > IDLE_STOP_MS) {
            stopForeground(STOP_FOREGROUND_REMOVE)
            stopSelf()
        }
    }

    /**
     * A transport button of the media session: for this device's player, or
     * for the other device's while the session shows it (remote-[name]).
     */
    /**
     * A few seconds back or forward in the episode the session shows, from
     * its last known position. Songs move by track, not by seconds.
     */
    private fun skip(deltaMs: Long) {
        val st = lastShown
        if (!st.isEpisode) return
        var to = (st.positionMs + deltaMs).coerceAtLeast(0L)
        if (st.durationMs > 0) to = to.coerceAtMost((st.durationMs - 1000L).coerceAtLeast(0L))
        transport("seek", to)
    }

    private fun transport(name: String, arg: Long = 0) {
        if (remoteTarget()) {
            commandLock?.acquire(COMMAND_WAKE_MS)
            Engine.command("remote-$name", arg)
        } else {
            Engine.command(name, arg)
        }
    }

    /**
     * Whether the transport buttons go to the other device: the session is
     * remote and that device still holds the group's session. In the grace
     * after it dropped out (RemoteGate) they act here, where they would
     * otherwise do nothing.
     */
    private fun remoteTarget(): Boolean = remoteVolume != null && lastState.remoteHeld

    /**
     * Puts the media session on the other device's volume while that device
     * holds the group's session, playing or paused ([NowPlaying.remoteHeld]),
     * and back on this device's media volume when it does not any more (this
     * device plays, the other one stopped, Connect went away, another app
     * plays here); see [RemoteGate]. Android sends the volume keys to the
     * session that plays: with the session remote, they reach [remoteVolume].
     */
    private fun updateRemoteVolume(st: NowPlaying) {
        val s = session ?: return
        val now = SystemClock.elapsedRealtime()
        parkOutput(st.remoteHeld && !st.isActive, now)
        // With this app's output parked for a moment, music that plays on the
        // phone is another app's. Not known otherwise.
        val otherAppPlays = if (outputParkedAt != 0L && now - outputParkedAt >= PARK_SETTLE_MS) {
            audioManager?.isMusicActive == true
        } else {
            null
        }
        val provider = remoteVolume
        val wanted = remoteGate.update(now, provider != null, st.remoteHeld, st.isActive, otherAppPlays)
        if (st.remoteHeld) lastRemote = st.remote
        val remote = lastRemote
        if (!wanted || remote == null) {
            lastRemote = null
            if (provider != null) {
                remoteVolume = null
                remoteKeys = null
                s.setPlaybackToLocal(AudioManager.STREAM_MUSIC)
            }
            return
        }
        if (provider == null) {
            remoteVolume = object : VolumeProviderCompat(VOLUME_CONTROL_ABSOLUTE, VOLUME_MAX, remote.volume) {
                override fun onAdjustVolume(direction: Int) {
                    val step = when (direction) {
                        AudioManager.ADJUST_RAISE -> VOLUME_STEP
                        AudioManager.ADJUST_LOWER -> -VOLUME_STEP
                        else -> return
                    }
                    // Read when it runs: presses in a row each start from the one before.
                    main.post { remoteVolume?.let { setRemoteVolume(it.currentVolume + step) } }
                }

                override fun onSetVolumeTo(volume: Int) {
                    main.post { setRemoteVolume(volume) }
                }
            }.also { s.setPlaybackToRemote(it) }
            remoteKeys = s.controller
            remoteVolumeSetAt = 0L
        } else if (provider.currentVolume != remote.volume &&
            SystemClock.elapsedRealtime() - remoteVolumeSetAt > VOLUME_ECHO_MS
        ) {
            // Changed on the other device, or anywhere else.
            provider.currentVolume = remote.volume
        }
    }

    /**
     * Parks this device's audio output while another device holds the
     * session and nothing plays here, and takes it back when that ends (not
     * while a call holds it, see [focusListener]). A start here while parked
     * is heard from the next state read, a second at most.
     */
    private fun parkOutput(on: Boolean, now: Long) {
        if (on == (outputParkedAt != 0L)) return
        if (on) {
            outputParkedAt = now
            Engine.command("suspend-output", 1)
        } else {
            outputParkedAt = 0L
            if (!pausedByFocusLoss) Engine.command("suspend-output", 0)
        }
    }

    /** Main thread. Sets the other device's volume (0..[VOLUME_MAX]); the engine sends the latest one. */
    private fun setRemoteVolume(volume: Int) {
        val provider = remoteVolume ?: return
        val v = volume.coerceIn(0, VOLUME_MAX)
        remoteVolumeSetAt = SystemClock.elapsedRealtime()
        if (v == provider.currentVolume) return
        provider.currentVolume = v
        commandLock?.acquire(COMMAND_WAKE_MS)
        Engine.command("remote-volume", v.toLong())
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
                        PlaybackStateCompat.ACTION_SEEK_TO or
                        (if (st.isEpisode) PlaybackStateCompat.ACTION_REWIND or PlaybackStateCompat.ACTION_FAST_FORWARD else 0L),
                )
                .setState(playbackState, st.positionMs, if (st.isPlaying) 1f else 0f)
                .build(),
        )

        // The notification changes with the track, the state and the artwork;
        // the position travels in the session state.
        val key = "${st.id}|${st.state}|${st.durationMs}|${st.kind}|${art != null}"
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
                        applyToSession(lastShown)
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
            // An episode: back and forward a few seconds around play, as podcast players do.
            .addAction(
                if (st.isEpisode) {
                    action(android.R.drawable.ic_media_rew, R.string.action_rewind, PlaybackStateCompat.ACTION_REWIND)
                } else {
                    action(android.R.drawable.ic_media_previous, R.string.action_previous, PlaybackStateCompat.ACTION_SKIP_TO_PREVIOUS)
                },
            )
            .addAction(
                if (st.isActive) {
                    action(android.R.drawable.ic_media_pause, R.string.action_pause, PlaybackStateCompat.ACTION_PAUSE)
                } else {
                    action(android.R.drawable.ic_media_play, R.string.action_play, PlaybackStateCompat.ACTION_PLAY)
                },
            )
            .addAction(
                if (st.isEpisode) {
                    action(android.R.drawable.ic_media_ff, R.string.action_forward, PlaybackStateCompat.ACTION_FAST_FORWARD)
                } else {
                    action(android.R.drawable.ic_media_next, R.string.action_next, PlaybackStateCompat.ACTION_SKIP_TO_NEXT)
                },
            )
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

        // The other device's volume in percent; a volume key moves it by 5.
        private const val VOLUME_MAX = 100
        private const val VOLUME_STEP = 5
        private const val VOLUME_ECHO_MS = 2500L
        private const val REMOTE_GRACE_MS = 5000L
        private const val PARK_SETTLE_MS = 1500L
        private const val COMMAND_WAKE_MS = 10_000L

        /** How far the episode skips move (the web UI's EPISODE_SKIP_S). */
        private const val SKIP_MS = 10_000L

        /**
         * The media session's controller while it carries another device's
         * volume (main thread). The activity hands it the volume keys: the
         * system sends them to a remote session on its own only on some
         * devices (b/228021646), but always through its controller.
         */
        private var remoteKeys: MediaControllerCompat? = null

        /**
         * Main thread. Sends a volume key pressed in the app to the other
         * device while it plays the group's session; false when the key is
         * this device's as usual.
         */
        fun dispatchVolumeKey(event: KeyEvent): Boolean {
            val c = remoteKeys ?: return false
            val direction = when (event.keyCode) {
                KeyEvent.KEYCODE_VOLUME_UP -> AudioManager.ADJUST_RAISE
                KeyEvent.KEYCODE_VOLUME_DOWN -> AudioManager.ADJUST_LOWER
                else -> return false
            }
            if (event.action == KeyEvent.ACTION_DOWN) c.adjustVolume(direction, AudioManager.FLAG_SHOW_UI)
            return true
        }

        fun start(context: Context) {
            // Refused by the system when the app is not in the foreground:
            // best effort.
            runCatching {
                ContextCompat.startForegroundService(context, Intent(context, PlaybackService::class.java))
            }
        }
    }
}
