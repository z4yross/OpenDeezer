package io.github.z4yross.opendeezer

import org.junit.Assert.assertFalse
import org.junit.Assert.assertTrue
import org.junit.Test

class RemoteGateTest {
    private val gate = RemoteGate(graceMs = 5000)

    @Test
    fun entersOnlyOnceNoOtherAppIsKnownToPlay() {
        // Output just parked: not known yet, stays local.
        assertFalse(gate.update(0, isRemote = false, held = true, localActive = false, otherAppPlays = null))
        assertTrue(gate.update(1500, isRemote = false, held = true, localActive = false, otherAppPlays = false))
    }

    @Test
    fun anotherAppPlayingKeepsItLocal() {
        assertFalse(gate.update(0, isRemote = false, held = true, localActive = false, otherAppPlays = true))
        assertFalse(gate.update(0, isRemote = true, held = true, localActive = false, otherAppPlays = true))
    }

    @Test
    fun staysRemoteWhileUnknownAndHeld() {
        assertTrue(gate.update(0, isRemote = true, held = true, localActive = false, otherAppPlays = null))
    }

    @Test
    fun graceBeforeGoingLocal() {
        assertTrue(gate.update(0, isRemote = true, held = false, localActive = false, otherAppPlays = null))
        assertTrue(gate.update(4999, isRemote = true, held = false, localActive = false, otherAppPlays = null))
        assertFalse(gate.update(5000, isRemote = true, held = false, localActive = false, otherAppPlays = null))
    }

    @Test
    fun graceStartsAgainOnceTheHolderIsBack() {
        assertTrue(gate.update(0, isRemote = true, held = false, localActive = false, otherAppPlays = null))
        assertTrue(gate.update(3000, isRemote = true, held = true, localActive = false, otherAppPlays = false))
        assertTrue(gate.update(4000, isRemote = true, held = false, localActive = false, otherAppPlays = null))
        assertTrue(gate.update(8999, isRemote = true, held = false, localActive = false, otherAppPlays = null))
        assertFalse(gate.update(9000, isRemote = true, held = false, localActive = false, otherAppPlays = null))
    }

    @Test
    fun playingHereEndsItAtOnce() {
        assertFalse(gate.update(0, isRemote = true, held = false, localActive = true, otherAppPlays = null))
    }

    @Test
    fun nothingHeldNothingRemote() {
        assertFalse(gate.update(0, isRemote = false, held = false, localActive = false, otherAppPlays = false))
    }
}
