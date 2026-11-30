/*
 * webrtc_sfu 会议前端：信令、协商与窗格绑定。
 *
 * 设计约束来自 docs/webrtc_sfu/design.md 与 ADR 0005，两条决定了整个文件的形状：
 *
 * 1. **一次协商固定到会议结束。** 入会时按 Layout 建好全部 transceiver 与
 *    datachannel，此后换人、静音、关摄像头、切换分辨率都不得再产生 SDP。
 *    这条约束是座位可以换人的前提：mid 稳定，服务端才能把另一颗源绑到同一个
 *    mid 上，前端只换 srcObject。
 * 2. **mid 由浏览器按 transceiver 创建顺序分配，连续且从 0 开始。** 因此必须严格
 *    按 Layout 的数组顺序建 transceiver，不能跳、不能换序。ADR 0005 记录了为什么
 *    放弃「每座位固定 Slot」。
 *
 * Design constraints from docs/webrtc_sfu/design.md and ADR 0005 shape this file:
 * one negotiation fixes the conference (seat swaps, mute, camera off and tier changes
 * must never produce SDP), and mid is assigned by the browser in transceiver creation
 * order, so the Layout array order is the contract.
 */
(function () {
  'use strict';

  /* Layout 的取值。与服务端 internal/layout 的常量逐字对应。 */
  /* Layout wire values, matching internal/layout's constants exactly. */
  var KIND_UPLINK = 'uplink';
  var KIND_DOWNLINK = 'downlink';
  var TYPE_AUDIO = 'audio';
  var TYPE_VIDEO = 'video';
  var DIR_SENDONLY = 'sendonly';

  /* 与 internal/room 的 IDPattern 一致：字母、数字、- 与 _。前端先判一次只是为了让
     用户在提交前就看到错误；服务端仍会独立校验，不被绕过。 */
  /* Mirrors internal/room's IDPattern. The client-side check only exists to show the
     error before submit; the server validates independently and is not bypassed. */
  var ID_PATTERN = /^[A-Za-z0-9_-]+$/;
  var MIN_TOKEN_LEN = 4;

  /* 保活：服务端的 ReadTimeout 是 75 秒，30 秒一次的 ping 让连接不会因空闲被断。 */
  /* Keepalive: the server's ReadTimeout is 75s, so a 30s ping keeps the socket alive. */
  var PING_INTERVAL_MS = 30000;

  /* 重连等待上限。超过就告诉用户，而不是让按钮永远转下去。 */
  /* Upper bound on waiting for the WebSocket, so the button cannot spin forever. */
  var CONNECT_TIMEOUT_MS = 10000;

  /* ---------------- DOM ---------------- */

  var joinScreen = document.getElementById('join-screen');
  var meetingScreen = document.getElementById('meeting-screen');
  var joinForm = document.getElementById('join-form');
  var joinSubmit = document.getElementById('join-submit');
  var joinStatus = document.getElementById('join-status');
  var joinRoom = document.getElementById('join-room');
  var joinUser = document.getElementById('join-user');
  var joinToken = document.getElementById('join-token');
  var meetingRoomName = document.getElementById('meeting-room-name');
  var meetingUserName = document.getElementById('meeting-user-name');
  var meetingFallback = document.getElementById('meeting-fallback');
  var btnLeave = document.getElementById('btn-leave');
  var grid = document.getElementById('grid');

  /* ---------------- 入会屏校验 ---------------- */

  /* 三项的当前校验结果。提交按钮的禁用状态只从这里推导，不另存一份。 */
  /* The live validation of all three fields. The submit button's disabled state is
     derived from this and nowhere else. */
  var validation = { room: false, user: false, token: false };

  function idError(value) {
    if (value === '') return '';
    return ID_PATTERN.test(value) ? '' : '只允许字母、数字、短横线、下划线';
  }

  function tokenError(value) {
    if (value === '') return '';
    return value.length >= MIN_TOKEN_LEN ? '' : '口令至少 ' + MIN_TOKEN_LEN + ' 位';
  }

  /* 口令的字符集不限，只限长度：它是共享密钥，服务端做常数时间比较，前端不该对
     它的形状提额外要求，那只会变成「口令必须是这几种字符」的误导。 */
  /* The password has no character-set rule, only a length: it is a shared secret
     compared in constant time server-side, and imposing a shape here would only
     mislead about what the real check is. */
  function renderField(input, message) {
    input.setAttribute('aria-invalid', message ? 'true' : 'false');
    var slot = document.querySelector('[data-err-for="' + input.name + '"]');
    if (slot) slot.textContent = message;
  }

  function revalidate() {
    var roomMsg = joinRoom.value ? idError(joinRoom.value) : '房间名称不能为空';
    var userMsg = joinUser.value ? idError(joinUser.value) : '用户名称不能为空';
    var tokenMsg = joinToken.value ? tokenError(joinToken.value) : '房间口令不能为空';

    /* 空值也给提示，但不画红框：刚打开页面就一片红是最常见的糟糕第一印象。 */
    /* Empty fields get their message but no red border: a screen of red on load is
       the most common bad first impression. */
    renderField(joinRoom, joinRoom.value ? roomMsg : '');
    renderField(joinUser, joinUser.value ? userMsg : '');
    renderField(joinToken, joinToken.value ? tokenMsg : '');

    validation.room = roomMsg === '';
    validation.user = userMsg === '';
    validation.token = tokenMsg === '';

    joinSubmit.disabled = !(validation.room && validation.user && validation.token);
  }

  [joinRoom, joinUser, joinToken].forEach(function (input) {
    input.addEventListener('input', function () {
      setStatus('', false);
      revalidate();
    });
  });

  function setStatus(text, isInfo) {
    joinStatus.textContent = text;
    joinStatus.classList.toggle('info', !!isInfo);
  }

  /* ---------------- 媒体采集 ---------------- */

  /* 权限被拒或没有设备时返回 null，让调用方走只听模式，而不是让入会失败。
     票面第 11 条：摄像头或麦克风权限被拒时仍以只听模式入会。 */
  /* Returns null when permission is denied or no device exists, so the caller can fall
     back to listen-only instead of failing the join. */
  async function captureLocalMedia() {
    if (!navigator.mediaDevices || !navigator.mediaDevices.getUserMedia) {
      return { stream: null, reason: '浏览器不支持媒体采集' };
    }
    try {
      var stream = await navigator.mediaDevices.getUserMedia({ audio: true, video: true });
      return { stream: stream, reason: '' };
    } catch (err) {
      /* 分别再试一次：只有麦克风、只有摄像头。会议里只听仍然有用。 */
      /* Retry each alone: a voice-only or camera-only participant is still useful. */
      try {
        var audioOnly = await navigator.mediaDevices.getUserMedia({ audio: true });
        return { stream: audioOnly, reason: '摄像头不可用，已关闭视频' };
      } catch (e2) {
        return { stream: null, reason: '摄像头与麦克风都不可用，以只听模式入会' };
      }
    }
  }

  /* 按 Layout 把一条 m-line 变成 transceiver。上行用真实 track；没有 track 时
     仍要建 sendonly transceiver——实测确认浏览器会为它生成带 a=ssrc 的 m-line，
     而媒体面的 checkValid 对 sendonly 要求 a=ssrc 非空。 */
  /* Turns one Layout m-line into a transceiver. Uplink uses the real track; with no
     track it still creates a sendonly transceiver, which was measured to produce an
     m-line carrying a=ssrc — and the media plane's checkValid requires a=ssrc on
     sendonly. */
  function addTransceiverFor(pc, mid, track) {
    if (mid.kind === KIND_UPLINK) {
      if (track) {
        pc.addTransceiver(track, { direction: DIR_SENDONLY });
      } else {
        pc.addTransceiver(mid.type, { direction: DIR_SENDONLY });
      }
      return;
    }
    /* 下行：recvonly，不挂 track。方向由 Layout 给出，服务端会镜像成 sendonly。 */
    /* Downlink: recvonly with no track. The server mirrors it to sendonly. */
    pc.addTransceiver(mid.type, { direction: mid.direction });
  }

  /* ---------------- 会话 ---------------- */

  var session = null;

  /*
   * 协商次数。整个会议期间必须是 1：这是「一次协商固定到会议结束」这条约束的可观测
   * 形式。放在 window 上是因为只有浏览器能数清它——服务端看到的只是同一条 WebSocket
   * 上出现了几个 offer，而「页面自己偷偷又协商了一次」恰恰是本项目最想防的退化。
   * 票 06 的接缝断言（切换档位与静音前后协商次数不增长）读的就是这个值。
   *
   * The negotiation count. It must stay 1 for the whole meeting: that is the
   * observable form of "one negotiation fixes the conference". It lives on window
   * because only the browser can count it — the server only sees how many offers
   * arrived on one socket, and "the page quietly renegotiated" is exactly the
   * regression this project exists to prevent. Ticket 06's seam assertions read it.
   */
  window.__sfuNegotiationCount = 0;
  window.__sfuTrackInfo = {};

  /*
   * 测试钩子：把一份 seat_update 喂给渲染逻辑。存在的原因是「重复快照不产生重复窗格」
   * 这条只有在对同一份表重放两次时才观察得到，而让服务端故意重复下发需要改 Go 侧代码
   * 去制造一个不该存在的场景。这里重放的正是服务端真实会发的帧形状。
   *
   * A test hook that feeds one seat_update to the renderer. It exists because
   * "a repeated snapshot must not duplicate tiles" is only observable by replaying the
   * same table twice, and making the server duplicate a frame would need Go code that
   * manufactures a state it should never produce. What is replayed here is exactly the
   * frame shape the server really sends.
   */
  window.__sfuTestSeatUpdate = function (seats) {
    renderSeats(seats);
  };

  /* 测试钩子：某个座位对应哪条 video mid。断言要验证「resolved 翻转会重新尝试挂流」，
     而挂流目标由 Layout 决定，测试不该自己重算一遍这份映射。
     Returns the video mid for a Seat. The assertion for "a resolved flip retries the
     attach" needs the attach target, and the test must not recompute the mapping. */
  window.__sfuTestSeatVideoMid = function (seatID) {
    if (!session || !session.seatMids) return null;
    var entry = session.seatMids.bySeat[seatID];
    return entry ? entry.video_mid : null;
  };

  /* 测试钩子：Layout 里第一个下行座位号。测试不该假设座位号：Layout 只装「除本人外」
     的座位，本人那一号不在其中，写死会得到一个不存在的座位。
     The first downlink Seat in the Layout. A test must not assume a seat number: a
     Layout only carries Seats other than the recipient's own, so a hard-coded number
     can name a Seat that is not there. */
  window.__sfuTestFirstDownlinkSeat = function () {
    if (!session || !session.seatMids) return null;
    var keys = Object.keys(session.seatMids.bySeat);
    return keys.length ? keys[0] : null;
  };

  window.__sfuTestLayout = function () {
    return session ? { layout: session.layout, seatMids: session.seatMids } : null;
  };

  /* 测试钩子：停掉保活与信令连接。渲染类断言需要在没有服务端推送的情况下观察，否则会
     与真实的 seat_update 竞争（伪造的座位表被下一帧覆盖）。先摘掉 onclose，否则它会把
     人送回入会屏并清空网格。
     Stops keepalive and the signaling socket. Rendering assertions need to observe the
     page without server pushes, or they race real seat_updates that overwrite a
     fabricated table. onclose is detached first, or it sends the page back to the join
     screen and clears the grid. */
  window.__sfuTestDisconnect = function () {
    if (!session) return;
    if (session.pingTimer) {
      clearInterval(session.pingTimer);
      session.pingTimer = null;
    }
    if (session.ws) {
      session.ws.onclose = null;
      session.ws.onerror = null;
      try { session.ws.close(); } catch (e) { /* 已关 */ }
      session.ws = null;
    }
  };

  /* 测试钩子：直接把一条流当成某个 mid 的下行流。存在的理由是「resolved 由真变假时
     必须清掉画面」这条断言要先有画面才能观察，而在 ICE 建不起来的环境里真实下行流永远
     不会出现。断言的对象是占位的取舍，不是包从哪来。
     A test hook that installs a stream as a mid's downlink stream. It exists because
     "a false resolution must clear the picture" can only be observed once a picture
     exists, and in an environment where ICE cannot complete a real downlink never
     arrives. What is under test is the placeholder decision, not where packets come
     from. */
  window.__sfuTestRemoteStream = function (mid, stream) {
    session.remoteStreams[mid] = stream;
    var seatID = session.seatMids && session.seatMids.byMid[mid];
    if (!seatID) return;
    attachStreamToSeat(mid);
    var tile = session.tiles[seatID];
    if (tile) paintTile(tile, tile.element.dataset.resolved === 'true');
  };

  function resetSession() {
    if (!session) return;
    if (session.pingTimer) clearInterval(session.pingTimer);
    if (session.pc) session.pc.close();
    if (session.ws) {
      session.ws.onclose = null;
      session.ws.close();
    }
    if (session.localStream) {
      session.localStream.getTracks().forEach(function (t) { t.stop(); });
    }
    session = null;
  }

  function leaveMeeting(reason) {
    if (session && session.ws && session.ws.readyState === WebSocket.OPEN && session.joined) {
      try { session.ws.send(JSON.stringify({ method: 'leave' })); } catch (e) { /* 连接已在关 */ }
    }
    var roomID = session ? session.roomID : '';
    resetSession();
    grid.textContent = '';
    meetingScreen.hidden = true;
    joinScreen.hidden = false;
    joinToken.value = '';
    revalidate();
    /* 保留上次填写的房间名称（票面要求）。用户名也保留，换个人进来更方便。 */
    /* The room name survives a departure, as the ticket requires; so does the user
       name, which makes switching people convenient. */
    if (roomID && !joinRoom.value) joinRoom.value = roomID;
    setStatus(reason || '', false);
  }

  async function startMeeting(accept) {
    var pc = new RTCPeerConnection({ iceServers: accept.ice_servers || [] });

    /* negotiated datachannel：id 由双方事先约定，不依赖 DCEP 打开。这一期还不发消息，
       但必须现在就建，因为它是 offer 里那条 application m-line 的来源，而它在入会
       这一刻被写进 SDP 后就再也不能变。 */
    /* A negotiated data channel: the id is agreed in advance, so no DCEP exchange is
       needed. Nothing is sent this iteration, but it must exist now because it is what
       makes the offer carry the application m-line, and that m-line is frozen into the
       SDP at join and can never change afterwards. */
    pc.createDataChannel('chat', { negotiated: true, id: 0 });

    var media = await captureLocalMedia();
    if (media.reason) meetingFallback.textContent = media.reason;
    meetingFallback.hidden = !media.reason;

    var audioTrack = null;
    var videoTrack = null;
    if (media.stream) {
      audioTrack = media.stream.getAudioTracks()[0] || null;
      videoTrack = media.stream.getVideoTracks()[0] || null;
    }

    accept.layout.mids.forEach(function (mid) {
      var track = mid.type === TYPE_AUDIO ? audioTrack : videoTrack;
      addTransceiverFor(pc, mid, mid.kind === KIND_UPLINK ? track : null);
    });

    session.localStream = media.stream;
    session.pc = pc;
    session.layout = accept.layout;
    session.roomID = accept.room_id;
    session.userID = accept.user_id;
    session.joined = true;
    session.seatMids = buildSeatMidMap(accept.layout);

    /* 上行本地预览：静音，因为同时播放麦克风会啸叫；镜像，因为人看自己期待镜像。 */
    /* Uplink local preview: muted (playing the microphone back howls) and mirrored
       (people expect to see themselves mirrored). */
    renderLocalTile(audioTrack ? audioTrack.label : '');

    /* 下行 track 按 mid 索引，不按到达顺序。座位换人时 mid 不变，所以这里挂好的
       绑定在整个会议期间只需要换 srcObject。 */
    /* Downlink tracks are indexed by mid, never by arrival order: a Seat swap keeps
       the mid, so these bindings only ever need a new srcObject. */
    pc.ontrack = function (event) {
      bindRemoteTrack(event);
    };

    var offer = await pc.createOffer();
    await pc.setLocalDescription(offer);
    window.__sfuNegotiationCount += 1;
    window.__sfuTrackInfo.offerMids = accept.layout.mids.map(function (m) { return m.mid; });

    session.ws.send(JSON.stringify({
      method: 'offer',
      sdp: pc.localDescription.sdp,
    }));
  }

  function renderLocalTile() {
    grid.textContent = '';
    var tile = document.createElement('div');
    tile.className = 'tile mirrored';
    tile.dataset.mid = 'local';

    var video = document.createElement('video');
    video.autoplay = true;
    video.playsInline = true;
    video.muted = true; /* 本地预览必须静音，否则自己的麦克风会回授。 */
    if (session.localStream) video.srcObject = session.localStream;
    tile.appendChild(video);

    var meta = document.createElement('div');
    meta.className = 'tile-meta';
    var name = document.createElement('span');
    name.className = 'tile-name';
    name.textContent = session.userID + '（本地预览）';
    meta.appendChild(name);
    tile.appendChild(meta);

    grid.appendChild(tile);
    relayoutGrid();
  }
  /* 下行 track 按 mid 索引并留档。窗格本身由 seat_update 建（见 renderSeats），
     因为「这个座位有人」的唯一权威来源是 seat_update 的 user_id：空座位同样会触发
     ontrack，且 track.muted 初值就是 false（实测），用它推断会让单人房间出现黑块。
     mid 只用来把流挂到已经建好的窗格上。

     Downlink tracks are indexed by mid and kept. Tiles themselves are built from
     seat_update (see renderSeats) because seat_update's user_id is the only authority
     on "this Seat has a person": a vacant Seat fires ontrack too, and track.muted is
     false at that moment (measured), so inferring from it put black rectangles in a
     single-person room. mid is only used to attach a stream to a tile that already
     exists. */
  function bindRemoteTrack(event) {
    var mid = event.transceiver && event.transceiver.mid;
    if (!mid) return;

    session.remoteStreams[mid] = event.streams[0] || new MediaStream([event.track]);
    window.__sfuTrackInfo[mid] = {
      kind: event.track.kind,
      muted: event.track.muted,
    };
    var seatID = session.seatMids && session.seatMids.byMid[mid];
    if (!seatID) return;
    attachStreamToSeat(mid);
    /* 流到了就重画该窗格：此时才可能有画面，而 resolved 可能早已为真（那一路不会被
       再次推送）。不重画的话窗格会停在「等待画面」上。
       Redraw the tile once the stream is here: that is the first moment a picture is
       possible, and resolved may already be true, in which case no further push comes.
       Without the redraw the tile stays on "waiting for the picture". */
    var tile = session.tiles[seatID];
    if (tile) paintTile(tile, tile.element.dataset.resolved === 'true');
  }

  /* seat_id -> {video_mid, audio_mid}，从 Layout 建一次。座位换人时 mid 不变，
     所以这张表整个会议期间都是对的。 */
  /* seat_id -> {video_mid, audio_mid}, built once from the Layout. A Seat swap keeps
     the mids, so this table stays correct for the whole meeting. */
  function buildSeatMidMap(layout) {
    var byMid = Object.create(null);
    var bySeat = Object.create(null);
    layout.mids.forEach(function (m) {
      if (m.kind !== KIND_DOWNLINK || m.seat_id === null) return;
      byMid[m.mid] = m.seat_id;
      var entry = bySeat[m.seat_id] || (bySeat[m.seat_id] = { video_mid: null, audio_mid: null });
      if (m.type === TYPE_VIDEO) entry.video_mid = m.mid;
      else if (m.type === TYPE_AUDIO) entry.audio_mid = m.mid;
    });
    return { byMid: byMid, bySeat: bySeat };
  }

  /* 把一个窗格的可视状态渲染出来。这是**唯一**决定「显示画面还是占位」的地方：
     两个调用点各自决定显隐会让它们互相覆盖，实测出现过「画面已出但提示仍是接入中」
     的不一致状态。

     状态由两个输入定：座位是否有占用者没在推流（resolved），以及有没有可放的 video
     track。前者表达「这个人还没到」，后者表达「有没有画面可看」。

     Renders one tile's visible state. This is the only place that decides "picture or
     placeholder": letting the two call sites decide independently meant they overwrote
     each other, and a real inconsistent state was measured — a picture showing while
     the hint still said "connecting".

     Two inputs decide it: whether the occupant has not published (resolved) and whether
     there is a video track to show. The first means "this person has not arrived", the
     second "there is a picture to look at". */
  function paintTile(tile, resolved) {
    var hasVideo = false;
    if (resolved && tile.video.srcObject) {
      hasVideo = tile.video.srcObject.getVideoTracks &&
                tile.video.srcObject.getVideoTracks().length > 0;
    }

    tile.video.hidden = !hasVideo;
    tile.placeholder.hidden = hasVideo;

    /* 有画面就尝试播放。autoplay 被策略拒绝时不该退回占位：占位表达的是「这个人还没有
       画面」，而 play() 失败仅仅是「浏览器没自动播」。把两者混为一谈会让画面永远不出现，
       而用户本可以点一下播放。

       Attempt playback when there is a picture. A refused autoplay must not fall back to
       the placeholder: the placeholder means "this person has no picture yet", while a
       failed play() only means "the browser did not start it". Conflating the two leaves
       the picture permanently absent even though the user could click play. */
    if (hasVideo && tile.video.paused) {
      var played = tile.video.play();
      if (played && played.catch) played.catch(function () { /* 交给浏览器控件 */ });
    }

    if (!resolved) {
      tile.hint.textContent = '接入中';
      tile.element.classList.add('waiting');
    } else if (!hasVideo) {
      /* 已注册但画面还没到。文案说清楚是「马上有」，而不是让占位看起来像静止的。 */
      /* Registered but the picture has not arrived. Say "any moment now" rather than
         leaving the placeholder looking static. */
      tile.hint.textContent = '等待画面';
      tile.element.classList.remove('waiting');
    } else {
      tile.hint.textContent = '';
      tile.element.classList.remove('waiting');
    }
  }

  /* 把留档的 stream 挂到该座位对应的窗格上。视觉只来自 video mid：一个窗格里放一条
     音频 video 元素没有意义，而音频必须与视频同一个元素才能同步播放。
     没有 video track 时（例如对方的摄像头关了）保留占位，不要留下黑框。

     Attaches the kept stream to that Seat's tile. Only the video mid drives the visual:
     an audio element in a tile is meaningless, and audio must share one element with
     the video to stay in sync. With no video track (the other side turned its camera
     off) the placeholder stays; no black frame is left behind. */
  function attachStreamToSeat(videoMid) {
    var seatID = session.seatMids.byMid[videoMid];
    if (!seatID) return;
    var tile = session.tiles[seatID];
    if (!tile) return;
    var stream = session.remoteStreams[videoMid];
    if (!stream) return;

    tile.video.srcObject = stream;
    relayoutGrid();
  }

  /* ---------------- 窗格渲染 ---------------- */

  /*
   * 按 seat_update 的整房快照渲染下行窗格。
   *
   * 快照覆盖 1..maxPeers 中除本人外的全部座位，不是增量，所以这里按「目标集合」渲染而不是
   * 按事件追加：先算出应该存在的座位，再对齐已有窗格。这样重复的 seat_update 天然幂等
   * （同一份表来两次什么也不会变），座位换人也只是同一个窗格里换了名字与流，DOM 不重建。
   *
   * Renders downlink tiles from seat_update's whole-Room snapshot.
   *
   * The snapshot covers every Seat in 1..maxPeers except the recipient's own, and it is
   * never a delta, so this renders toward a target set rather than appending per event:
   * compute which Seats should exist, then reconcile. That makes a repeated seat_update
   * idempotent for free (the same table twice changes nothing), and a Seat swap is just
   * a new name and stream in an existing tile with no DOM rebuild.
   */
  function renderSeats(seats) {
    if (!session) return;
    var wanted = Object.create(null);

    seats.forEach(function (seat) {
      /* 空座位不渲染窗格，也不留占位：票面明确要求，而且留占位会让 9 人房里出现
         一屏灰框。
         A vacant Seat gets no tile and no placeholder: the ticket requires it, and a
         placeholder here would fill a 9-seat room with grey frames. */
      if (!seat.user_id) return;
      wanted[seat.seat_id] = seat;
    });

    /* 先把消失的窗格移除。有人在位但流还没到时不属于这一类：那是 resolved 为假，
       窗格仍在。 */
    /* Remove tiles whose Seat is gone first. A Seat that is occupied but has no stream
       yet is not one of these: that is resolved false, and its tile stays. */
    Object.keys(session.tiles).forEach(function (seatID) {
      if (!wanted[seatID]) {
        session.tiles[seatID].element.remove();
        delete session.tiles[seatID];
        delete session.occupants[seatID];
      }
    });

    Object.keys(wanted).forEach(function (seatID) {
      var seat = wanted[seatID];
      var tile = session.tiles[seatID];
      if (!tile) {
        tile = session.tiles[seatID] = createRemoteTile(seatID);
        grid.appendChild(tile.element);
      }

      /* 换人时名字要跟着换。用 seat_update 的 user_id，不用窗格里残留的状态。 */
      /* The name follows a Seat swap, taken from seat_update rather than left over in
         the tile. */
      if (session.occupants[seatID] !== seat.user_id) {
        session.occupants[seatID] = seat.user_id;
        tile.name.textContent = seat.user_id;
        tile.placeholder.textContent = initialsOf(seat.user_id);
        /* 座位换人后 mid 不变但 srcObject 要换；ontrack 会再次触发并重新挂，
           这里先清空避免短暂显示上一个占用者的一帧。 */
        /* A Seat swap keeps the mid but must change srcObject. ontrack fires again and
           reattaches; clearing here avoids briefly showing the previous occupant's
           frame. */
        tile.video.srcObject = null;
        tile.video.hidden = true;
      }

      /* resolved 决定占位还是画面。resolved 为假表示该占用者的源还没在媒体面注册，
         占位文案用「接入中」并保留用户名，这样用户知道是谁还没来。
         resolved decides placeholder vs picture. False means the occupant's source is
         not registered with the media plane yet; the placeholder says so and keeps the
         name, so it is clear who has not arrived. */
      tile.element.dataset.resolved = seat.resolved === true ? 'true' : 'false';

      /* resolved 由假变真时重新尝试挂流：发布者退会后重推、或座位换人后新占用者开始
         推流，走的都是这条路径，而 ontrack 不会因为同一颗源重连而再次触发。不重挂的话
         窗格会永远停在占位上，看起来像「对方一直在接入中」。

         A false-to-true flip retries the attach: a publisher that restarts, or a Seat's
         new occupant starting to publish, arrives exactly this way, and ontrack does not
         fire again for the same source. Without the retry the tile stays on its
         placeholder and looks like the other side never arrived. */
      if (seat.resolved === true && session.seatMids) {
        var mids = session.seatMids.bySeat[seatID];
        if (mids && mids.video_mid) attachStreamToSeat(mids.video_mid);
      }

      paintTile(tile, seat.resolved === true);
    });

    relayoutGrid();
  }

  function createRemoteTile(seatID) {
    var element = document.createElement('div');
    element.className = 'tile';
    element.dataset.seatId = seatID;

    var video = document.createElement('video');
    video.autoplay = true;
    video.playsInline = true;
    video.hidden = true;
    element.appendChild(video);

    /* 占位用名字首字母，与原型一致。没有画面时它就是唯一能区分人的东西。 */
    /* The placeholder shows name initials, as in the prototype. With no picture it is
       the only thing telling people apart. */
    var placeholder = document.createElement('div');
    placeholder.className = 'tile-placeholder';
    element.appendChild(placeholder);

    var meta = document.createElement('div');
    meta.className = 'tile-meta';
    var name = document.createElement('span');
    name.className = 'tile-name';
    meta.appendChild(name);
    element.appendChild(meta);

    var hint = document.createElement('span');
    hint.className = 'tile-hint';
    element.appendChild(hint);

    return { element: element, video: video, placeholder: placeholder, name: name, hint: hint };
  }

  /* 名字首字母。中文取首字，拉丁取前两个字母大写，与原型一致。 */
  /* Initials: the first character for CJK, the first two letters upper-cased for
     Latin, matching the prototype. */
  function initialsOf(name) {
    if (!name) return '?';
    if (/[\u4e00-\u9fa5]/.test(name[0])) return name[0];
    return name.slice(0, 2).toUpperCase();
  }

  /* 只把可见窗格计入网格：hidden 的窗格仍占 grid 单元格，不排除会让单人房间空出
     两块位置。 */
  /* Counts only visible tiles: a hidden tile still occupies a grid cell, and not
     excluding it would leave two empty slots in a single-person room. */
  function relayoutGrid() {
    var visible = 0;
    for (var i = 0; i < grid.children.length; i++) {
      if (!grid.children[i].hidden) visible++;
    }
    var cols = visible <= 1 ? 1 : (visible <= 4 ? 2 : 3);
    var rows = Math.max(1, Math.ceil(visible / cols));
    grid.style.gridTemplateColumns = 'repeat(' + cols + ', minmax(0, 1fr))';
    grid.style.gridTemplateRows = 'repeat(' + rows + ', minmax(0, 1fr))';
  }

  /* ---------------- 信令 ---------------- */

  function connect(roomID, userID, token) {
    var proto = location.protocol === 'https:' ? 'wss://' : 'ws://';
    var url = proto + location.host + '/ws';
    var ws;
    try {
      ws = new WebSocket(url);
    } catch (err) {
      setStatus('无法连接信令服务：' + err.message, false);
      joinSubmit.disabled = false;
      return;
    }

    session = { ws: ws, roomID: roomID, userID: userID, joined: false, pc: null, localStream: null,
                remoteStreams: Object.create(null),
                /* 窗格以 seat_id 为键：座位可以换人，mid 不变，但 mid 不承载座位身份。 */
                /* Tiles are keyed by seat_id: a Seat changes occupants while its mids
                   stay, but a mid never carries Seat identity. */
                tiles: Object.create(null),
                occupants: Object.create(null),
                seatMids: null };

    /* 服务端可能一直不回应（端口没开、反代挂了）。超时就明确告诉用户，而不是让按钮
       永远停在「加入中」。 */
    /* The server may never answer at all (port closed, proxy down). A timeout says so
       instead of leaving the button stuck on "joining". */
    var connectTimer = setTimeout(function () {
      if (session && session.ws === ws && !session.joined) {
        setStatus('连接信令服务超时，请确认服务已启动后重试', false);
        joinSubmit.disabled = false;
        resetSession();
      }
    }, CONNECT_TIMEOUT_MS);

    ws.onopen = function () {
      clearTimeout(connectTimer);
      ws.send(JSON.stringify({ method: 'join', room_id: roomID, user_id: userID, token: token }));
    };

    ws.onmessage = function (event) {
      var msg;
      try {
        msg = JSON.parse(event.data);
      } catch (err) {
        return;
      }
      handleSignal(msg, connectTimer);
    };

    ws.onerror = function () {
      clearTimeout(connectTimer);
      setStatus('信令连接出错，请重试', false);
      joinSubmit.disabled = false;
    };

    ws.onclose = function () {
      clearTimeout(connectTimer);
      if (!session) return;
      /* 入会成功后的断开要把人送回入会屏并说明原因；否则用户会盯着一屏黑。
         入会前的断开由 ws.onerror / 超时处理，这里不重复报。 */
      /* A disconnect after admission returns to the join screen with a reason;
         otherwise the user stares at a black screen. Pre-admission disconnects are
         reported by onerror or the timeout, so they are not repeated here. */
      if (session.joined && session.negotiated) {
        leaveMeeting('与信令服务的连接已断开');
      }
    };
  }

  function handleSignal(msg, connectTimer) {
    if (!session) return;
    switch (msg.method) {
      case 'join_accept':
        session.roomID = msg.room_id;
        session.userID = msg.user_id;
        meetingRoomName.textContent = msg.room_id;
        meetingUserName.textContent = msg.user_id;
        joinScreen.hidden = true;
        meetingScreen.hidden = false;
        /* 保活从这里开始：服务端只回 pong，从不主动 ping。 */
        /* Keepalive starts here: the server only answers pong, never originates ping. */
        session.pingTimer = setInterval(function () {
          if (session && session.ws && session.ws.readyState === WebSocket.OPEN) {
            session.ws.send(JSON.stringify({ method: 'ping' }));
          }
        }, PING_INTERVAL_MS);
        startMeeting(msg).catch(function (err) {
          leaveMeeting('协商失败：' + err.message);
        });
        break;

      case 'join_reject':
        clearTimeout(connectTimer);
        setStatus(rejectText(msg.code, msg.reason), false);
        joinSubmit.disabled = false;
        resetSession();
        break;

      case 'answer': {
        var desc = { type: 'answer', sdp: msg.sdp };
        session.pc.setRemoteDescription(desc).then(function () {
          session.negotiated = true;
        }).catch(function (err) {
          leaveMeeting('应用协商结果失败：' + err.message);
        });
        break;
      }

      case 'seat_update':
        /* 整房快照，不是增量。渲染是幂等的，所以重复或乱序到达都不会让视图长期错位。
           这也是 resolved 翻转的推送通道：不用轮询。
           A whole-Room snapshot, never a delta. Rendering is idempotent, so a duplicate
           or reordered delivery cannot leave the view permanently wrong. It is also how
           a resolved flip is pushed: no polling. */
        renderSeats(msg.seats || []);
        break;

      case 'error':
        setStatus(rejectText(msg.code, msg.reason), false);
        break;

      case 'pong':
        break;

      default:
        break;
    }
  }

  /* 错误码各有文案。口令错与报文非法必须能区分，否则用户不知道该改哪一样。 */
  /* Each code gets its own text. A wrong password and a malformed message must be
     distinguishable, or the user cannot tell what to fix. */
  function rejectText(code, reason) {
    switch (code) {
      case 'AUTH_FAILED':
        return '房间口令不正确';
      case 'ROOM_FULL':
        return '房间已满员';
      case 'DUPLICATE_USER':
        return '这个名字已在房间里，请换一个用户名称';
      case 'INVALID_ARGUMENT':
        return '请求不合法：' + (reason || '请检查填写内容');
      case 'BAD_LAYOUT':
      case 'BAD_DIRECTION':
        return '协商报文不合规：' + (reason || code);
      case 'ZLM_ERROR':
        return '媒体面出错：' + (reason || '请稍后重试');
      case 'ROOM_NOT_FOUND':
        return '房间已不存在';
      default:
        return reason || ('入会失败：' + code);
    }
  }

  /* ---------------- 事件接线 ---------------- */

  joinForm.addEventListener('submit', function (event) {
    event.preventDefault();
    if (joinSubmit.disabled) return;
    var roomID = joinRoom.value;
    var userID = joinUser.value;
    var token = joinToken.value;
    joinSubmit.disabled = true;
    setStatus('正在连接…', true);
    connect(roomID, userID, token);
  });

  btnLeave.addEventListener('click', function () {
    leaveMeeting('');
  });

  /* 页面被关掉时主动 leave，让服务端立刻释放座位，而不是等读超时。 */
  /* Leaving on unload releases the Seat immediately instead of waiting for the read
     timeout to expire. */
  window.addEventListener('pagehide', function () {
    if (session && session.ws && session.ws.readyState === WebSocket.OPEN && session.joined) {
      try { session.ws.send(JSON.stringify({ method: 'leave' })); } catch (e) { /* 无法再发 */ }
    }
  });

  revalidate();
})();
