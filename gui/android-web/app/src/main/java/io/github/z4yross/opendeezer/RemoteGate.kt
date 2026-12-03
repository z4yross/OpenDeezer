package io.github.z4yross.opendeezer

/**
 * Decides when the media session carries another Connect device's player
 * (PlaybackService). Kept apart from Android so that it can be tested.
 *
 * - Not while this device plays, nor while another app plays on it: shown as
 *   playing, the session would take that app's media buttons and volume keys.
 *   Until that is known ([update]'s otherAppPlays is null), a local session
 *   stays local and a remote one stays remote.
 * - While another device holds the group's session, playing or paused.
 * - When that device drops out of the state, after [graceMs] only: a report or
 *   two without it (between two tracks, a link being rebuilt) does not flip
 *   the session.
 */
class RemoteGate(private val graceMs: Long = 5000L) {
    /** When the other device dropped out of the state; null while it is there. */
    private var lostAt: Long? = null

    /** Whether the session should be remote now, given whether it [isRemote]. */
    fun update(
        now: Long,
        isRemote: Boolean,
        held: Boolean,
        localActive: Boolean,
        otherAppPlays: Boolean?,
    ): Boolean {
        if (localActive || otherAppPlays == true) {
            lostAt = null
            return false
        }
        if (held) {
            lostAt = null
            return isRemote || otherAppPlays == false
        }
        if (!isRemote) return false
        val since = lostAt ?: now.also { lostAt = it }
        if (now - since < graceMs) return true
        lostAt = null
        return false
    }
}
