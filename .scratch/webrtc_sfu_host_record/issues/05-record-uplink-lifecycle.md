# 05: Uplink recording lifecycle

**What to build:** Host starts/stops a single Room recording of one Member’s uplink (including self) from the Tile hover rail. Gates: target present, Seat `resolved`, mic and camera both enabled in recent `state`, media recording available. While recording: canvas capsule, other record targets disabled, Host leave blocked with theme tip. Target leave stops recording. Media calls use server secret; failure when recording disabled surfaces a theme tip.

**Blocked by:** 03

**Status:** ready-for-agent

- [ ] Only Host can start/stop; at most one recording per Room; self may be the target
- [ ] Start refused when target unresolved or mic/camera not both enabled; refused when media recording disabled (visible tip)
- [ ] Active recording shows capsule; Host leave refused until stop; target leave stops recording
- [ ] Fake media plane (or media client tests) sees start/stop against the target’s MediaTuple
- [ ] Non-Host has no usable start-record control
