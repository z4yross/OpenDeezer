# Product

<!-- impeccable:product-schema 1 -->

## Platform

web

## Stack

React + Vite + TypeScript, packaged as a desktop app with Wails v2. The Go engine runs in the same process and is reached through a local HTTP API. Chosen by the owner.

## Users

The owner and a few people close to him, all technical enough to install a build by hand and paste a Deezer ARL cookie to sign in. The repository is public, so others may pick it up, but it is not designed for a general audience.

The owner keeps a few playlists and albums he returns to, but most of the time he does not want to choose what to play. He wants the player to send him music he will like or already likes, and to find new music along the way, "like Flow used to be".

## Product Purpose

OpenDeezer is an open-source Deezer client: a Go engine (API, download, decrypt, decode, playback) with native GUIs per platform. This app is a new cross-platform GUI built because the owner finds the existing WinUI one ugly.

Success: opening the app and getting music he likes playing without having to decide, with his few saved playlists and albums close at hand.

## Positioning

A personal player for an account the listener already has. Nothing is sold or promoted on anyone else's behalf.

## Operating Context

- Desktop window on the owner's own computer.
- Sign-in by pasting an ARL cookie.
- The engine reports the real output format of the stream (for example "FLAC · lossless").

## Capabilities and Constraints

Engine features available to the UI: home, charts, search, liked songs, playlists, album pages, artist pages, Flow and track/artist mixes, podcasts, queue, lyrics, EQ, downloads, sleep timer, gapless and crossfade, output format display, listening history.

Undecided: narrow-window and mobile layouts, light theme, localization.

"Not for me" (owner, tickets o19 and o50): songs, artists and genres he is not in the mood for are kept out of Flow and the mixes, and come back with one switch. The first design (a strip of genre chips under the player, a menu with many rows) was found but felt too complex. Now Flow has one control, always there: a "Not for me" chip with the number of things kept out, opening a dropdown (a bottom sheet on a phone) with the playing song, its artist and its genres, Deezer's genres as chips with their pictures, and the artists and songs set aside, each with its artwork and a switch. The full list is a plain list with artwork, a switch and a remove button per entry, and one "Bring everything back". The list is the computer owner's: joined devices and integration tokens get none of it.

## Brand Commitments

- Name: OpenDeezer.
- It must have its own character. A result that looks generic or templated is a failure even if it is polished.

- Music-centric, nothing to sell (owner, ticket o19): there is nothing to advertise or sell. No storefront shelves, banners or promotional rows. Every screen is about a piece of music and getting it playing. Numbers shown are the listener's own (plays, kept, first heard), never popularity or sales figures. No artist bios or promotional photos.
- Minimise borders (owner, Impeccable Live session on ticket o19): outlines and rims read as gimmicky. Surfaces and controls are separated by fill, glass and shadow, not by strokes. Add a border only when nothing else can carry the distinction, and keep it faint.

## Evidence on Hand

No design assets exist beyond the app icon (`gui/windows/opendeezer.png`). Catalogue data, artwork and account data come from the listener's Deezer account at runtime; none is available at design time, so any demonstration content is synthetic.

## Product Principles

1. Not having to choose comes first: starting music he will like takes one action.
2. Discovery is part of listening, not a separate destination.
3. The few things he keeps (playlists, albums, liked songs) stay within reach.
4. What is playing, and at what quality, is always visible and truthful.
