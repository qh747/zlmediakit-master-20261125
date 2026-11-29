# 05: The media plane's events feed back into Room state

**Status:** ready-for-agent

**What to build:** The five hook endpoints the media plane calls, each answering in the shape its
response parser demands. Without these the Signaling Service is write-only: it pushes Seat tables
but never learns that a transport was created, a source appeared, a binding was attempted, or the
media plane restarted.

Two of these are gates rather than notifications, and their ordering matters. The publish gate runs
synchronously while the media plane is deciding whether to create a transport, so rejecting there
costs nothing to undo. The bind gate authorizes a binding against the set of bindings this process
currently has in flight, which is what stops an enumerated transport id from rewriting someone
else's Seat.

One hard constraint governs the response shape: the media plane's parser requires an integer code
of zero. Anything else is treated as an authentication failure and retried, so a malformed response
does not fail loudly — it floods the log and delays the actual work.

- [ ] Every endpoint answers with a JSON body containing an integer code of zero on success.
- [ ] The publish gate rejects a publish whose Room is unknown, whose user is not the Room's declared Member for that stream, or whose Room is at capacity.
- [ ] The publish gate's rejection prevents the media plane from creating a transport, so no transport-deletion step is needed afterwards.
- [ ] Adding a Member's binding to the in-flight set before issuing the binding, and removing it after, makes the bind gate allow exactly those bindings.
- [ ] A bind request for a transport not in the in-flight set is denied.
- [ ] A source registration for a Room Member marks that Member's Seat resolved; a source deregistration marks it unresolved.
- [ ] Source events for streams that match no Seat in any Room are ignored without error.
- [ ] A media-plane restart event clears every Room, so no Room survives claiming transports that no longer exist.
- [ ] Three consecutive missed keepalives mark the media plane unavailable; a subsequent keepalive restores it.
- [ ] A hook request with an unexpected body shape is answered with code zero rather than an error, so the media plane does not retry.
- [ ] The endpoints are reachable on the path the media plane is configured with, and do not collide with the WebSocket endpoint or the static file handler.

**Blocked by:** 04 — the in-flight binding set is produced by the binding path.
