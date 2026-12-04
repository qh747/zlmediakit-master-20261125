# 04: Host-mute (collaborative mic/camera disable)

**What to build:** Host disables a Member’s mic, camera, or both from the Tile hover rail via WebSocket (not a new DataChannel kind). Target replaces uplink with black canvas and/or silent audio, broadcasts `state`, and sees a temporary tip under the meeting title (theme colours, auto-dismiss, dismissible). Target may turn mic/camera back on from the dock. Non-Host mute attempts rejected.

**Blocked by:** 03

**Status:** ready-for-agent

- [ ] Host can mute audio-only, video-only, or both; Signaling rejects non-Host mute
- [ ] Target publishes black and/or silence via replaceTrack and updates `state`
- [ ] Ephemeral tip under title: theme-consistent, auto-hides, closable; mute itself persists until self-restore
- [ ] Target can self-restore by enabling mic/camera again
- [ ] Mute authorization and relay covered at the WebSocket seam; tip/restore observable on the front-end seam
