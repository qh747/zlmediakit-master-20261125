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

  /* 下行 track 按 mid 索引并留档，但这一期不创建窗格。
     *
     * 判定「这个座位有人」需要 seat_update（它的 user_id 是唯一权威来源），那是票 05
     * 的职责。用 track.muted 当判据是错的：实测确认空座位的 track 在 ontrack 那一刻
     * muted 就是 false（初值如此，只有收到包之后又断流才会变 true），所以按它建窗格
     * 会让单人房间出现两个黑块。
     *
     * 因此这里只记录，不渲染：票 05 按 seat_update 建窗格，再把这里留档的 stream 挂上去。
     *
     * Downlink tracks are indexed by mid and kept, but no tile is created here.
     *
     * Deciding "this Seat has a person" needs seat_update, whose user_id is the only
     * authority; that is ticket 05. track.muted is the wrong test: a vacant Seat's
     * track is already muted === false at ontrack time (that is the initial value; it
     * only turns true after packets arrive and then stop), so building tiles from it
     * put two black rectangles in a single-person room.
     *
     * So this only records. Ticket 05 creates tiles from seat_update and attaches the
     * stream kept here.
     */
  function bindRemoteTrack(event) {
    var mid = event.transceiver && event.transceiver.mid;
    if (!mid) return;

    session.remoteStreams[mid] = event.streams[0] || new MediaStream([event.track]);
    window.__sfuTrackInfo[mid] = {
      kind: event.track.kind,
      muted: event.track.muted,
    };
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
                remoteStreams: Object.create(null) };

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
        /* 这一期只用来知道「有几个下行窗格」，媒体绑定由 ontrack 按 mid 完成。
           窗格渲染与占位在票 05。 */
        /* This iteration only needs the downlink count; media binding is done by
           ontrack keyed on mid. Tile rendering and placeholders are ticket 05. */
        session.seats = msg.seats;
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
