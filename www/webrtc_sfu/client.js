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

  /* 会中提示的自动消失时间。切档失败的文案要能读完，但不能常驻盖住画面。 */
  /* How long an in-meeting notice stays. Long enough to read a failed-tier message,
     short enough not to cover the picture permanently. */
  var TOAST_TIMEOUT_MS = 6000;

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
  var meetingToast = document.getElementById('meeting-toast');
  var btnLeave = document.getElementById('btn-leave');
  var btnMic = document.getElementById('btn-mic');
  var btnCam = document.getElementById('btn-cam');
  var selectTier = document.getElementById('select-tier');
  var btnChat = document.getElementById('btn-chat');
  var chatDot = document.getElementById('chat-dot');
  var chatPanel = document.getElementById('chat-panel');
  var chatMessages = document.getElementById('chat-messages');
  var chatInput = document.getElementById('chat-input');
  var btnChatSend = document.getElementById('btn-chat-send');
  var btnChatClose = document.getElementById('btn-chat-close');
  var grid = document.getElementById('grid');
  var stageView = document.getElementById('stage-view');
  var stage = document.getElementById('stage');
  var strip = document.getElementById('strip');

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

  /*
   * 三档分辨率。数值是「长边」，比例按 16:9 推另一边，与 spec.md 第 29 条一致。
   *
   * 用 ideal 而不是 exact：exact 在不支持的设备上直接抛 OverconstrainedError，而
   * 三档的意义恰好是「能到哪档就哪档」。真正的档位裁剪由 probeTiers 从 getCapabilities
   * 读出来，这里的 ideal 只表达意图。
   *
   * Three tiers. The number is the long edge; the short edge follows 16:9.
   *
   * ideal rather than exact: exact throws OverconstrainedError on an unsupported device,
   * and the whole point of tiers is "whatever this device can do". Pruning is the job of
   * probeTiers, which reads getCapabilities; the ideal here only states intent.
   */
  var TIERS = [
    { id: '480', long: 854, width: 854, height: 480, label: '标清 480p' },
    { id: '720', long: 1280, width: 1280, height: 720, label: '高清 720p' },
    { id: '1080', long: 1920, width: 1920, height: 1080, label: '超清 1080p' }
  ];
  var DEFAULT_TIER = '720';
  var FALLBACK_TIER = '480';

  /*
   * 入会时的采集。视频按顶部档位取，因为档位选择是「我要什么分辨率」，而不取档位约束
   * 会让默认 640x480 的摄像头冒充 720p——实测确认：无约束 getUserMedia 给 640x480，
   * 而界面标签写着高清 720p，两者不一致。
   *
   * 先按 720p 试，失败就退回无约束（摄像头可能连 720p 都不给，那时仍要能入会）。
   *
   * Capture at join. Video uses the top tier, because the tier selector states a
   * resolution: without the constraints a camera defaulting to 640x480 passes itself off
   * as 720p (measured: unconstrained getUserMedia returns 640x480 while the label says
   * 720p).
   *
   * 720p is tried first, then unconstrained: a camera may not offer even 720p, and joining
   * must still succeed.
   */
  async function captureLocalMedia() {
    if (!navigator.mediaDevices || !navigator.mediaDevices.getUserMedia) {
      return { stream: null, reason: '浏览器不支持媒体采集' };
    }

    var wantVideo = videoConstraintsFor(tierById(DEFAULT_TIER));

    try {
      var stream = await navigator.mediaDevices.getUserMedia({ audio: true, video: wantVideo });
      return { stream: stream, reason: '' };
    } catch (err) {
      /* 分别再试一次：只有麦克风、只有摄像头。会议里只听仍然有用。 */
      /* Retry each alone: a voice-only or camera-only participant is still useful. */
      try {
        var audioOnly = await navigator.mediaDevices.getUserMedia({ audio: true });
        return { stream: audioOnly, reason: '摄像头不可用，已关闭视频' };
      } catch (e2) {
        /* 音频失败后再试「无约束视频」：某些环境里约束本身会导致整体拒绝，但基础流可用。
           After audio fails, retry with unconstrained video: in some environments the
           constraints themselves cause the rejection while the plain stream works. */
        try {
          var videoOnly = await navigator.mediaDevices.getUserMedia({ audio: true, video: true });
          return { stream: videoOnly, reason: '分辨率约束不被支持，已使用默认清晰度' };
        } catch (e3) {
          return { stream: null, reason: '摄像头与麦克风都不可用，以只听模式入会' };
        }
      }
    }
  }

  /*
   * 按设备能力裁剪可选档位。入会时调用一次，票面要求「探测一次」。
   *
   * 判据是 getCapabilities().height.max：只有它能告出「这个摄像头能不能到 1080p」。
   * 不能用 getSettings()：默认流是 640x480，用当前尺寸判断会把一台支持 4K 的摄像头
   * 判成只支持 480p（实测：虚拟摄像头默认 640x480，但 capabilities 声明到 3840）。
   *
   * 没有 video track（只听模式）或浏览器不给 capabilities 时返回 null，调用方据此
   * 隐藏整个控件，而不是显示一个点了没反应的档位列表。
   *
   * Prunes the tier list to what the device can do, once at join.
   *
   * The test is getCapabilities().height.max: it is the only signal that answers "can
   * this camera reach 1080p". getSettings() cannot be used — the default stream is
   * 640x480, so judging by it would rate a 4K camera as 480p-only (measured: the fake
   * device defaults to 640x480 while its capabilities announce up to 3840).
   *
   * Returns null with no video track (listen-only) or when the browser exposes no
   * capabilities, so the caller hides the whole control instead of showing a list that
   * does nothing when clicked.
   */
  function probeTiers(stream) {
    if (!stream) return null;
    var track = stream.getVideoTracks()[0];
    if (!track || typeof track.getCapabilities !== 'function') return null;

    var caps;
    try {
      caps = track.getCapabilities();
    } catch (err) {
      return null;
    }
    var maxHeight = caps && caps.height && caps.height.max;
    if (!maxHeight) return null;

    /* 高度上界按档位的短边比。留 5% 余量：很多摄像头声明 1200 这类非标准上界，严格
       比 1080 大才放行会把「实际上能出 1080」判成不能。
       Compare against the tier's short edge, with 5% slack: many cameras announce a
       non-standard ceiling such as 1200, and a strict comparison would reject a device
       that can in fact deliver 1080. */
    var tiers = TIERS.filter(function (t) { return maxHeight >= t.height * 0.95; });
    return tiers.length ? tiers : [TIERS[0]];
  }

  /* 一档对应的 getUserMedia 约束。ideal 不强制，所以设备做不到时会给出最接近的尺寸，
     实际尺寸由 verifyDelivery 核对。 */
  /* The getUserMedia constraints for one tier. ideal does not force, so an incapable
     device returns its closest size; verifyDelivery checks what was actually delivered. */
  function videoConstraintsFor(tier) {
    return {
      width: { ideal: tier.width },
      height: { ideal: tier.height },
      frameRate: { ideal: 20 }
    };
  }

  /*
   * 按档位重新取视频流。返回 { stream, track, error }：失败时 error 是给用户看的文案，
   * 调用方据此保留原档位。不在这里 stop 旧轨——切成功之后才 stop，见 applyTier。
   *
   * Re-acquires video for a tier. Returns { stream, track, error }; on failure error is a
   * user-facing message and the caller keeps the old tier. The old track is deliberately
   * not stopped here: that happens only after a successful swap, in applyTier.
   */
  async function acquireTierVideo(tier) {
    try {
      var stream = await navigator.mediaDevices.getUserMedia({
        video: videoConstraintsFor(tier),
        audio: false
      });
      return { stream: stream, track: stream.getVideoTracks()[0] || null, error: '' };
    } catch (err) {
      /* NotReadableError 是最常见的一种：摄像头被别的程序占着。把它翻译成人能读的
         一句话，而不是抛一个 DOMException.name 给用户。
         NotReadableError is the common one: another program holds the camera. Translate
         it into a sentence instead of showing a DOMException.name. */
      var text;
      if (err && (err.name === 'NotReadableError' || err.name === 'TrackStartError')) {
        text = '摄像头被其他程序占用，已保留原分辨率';
      } else if (err && (err.name === 'NotAllowedError' || err.name === 'SecurityError')) {
        text = '摄像头权限被拒绝，已保留原分辨率';
      } else if (err && err.name === 'OverconstrainedError') {
        text = '该分辨率不被摄像头支持，已保留原分辨率';
      } else {
        text = '切换分辨率失败（' + (err && err.name ? err.name : '未知错误') + '），已保留原分辨率';
      }
      return { stream: null, track: null, error: text };
    }
  }

  /* 交付尺寸是否够得上这一档。摄像头可以接受约束却仍给更小的画面，那时档位标签就是
     假的，所以要核。容差 10%：编码器与裁剪会带来几像素到几十像素的差，严格相等会误报。
     Whether the delivered size meets the tier. A camera can accept the constraints and
     still deliver less, which would make the tier label a lie, so it is checked. 10%
     tolerance: encoders and cropping make a few to a few dozen pixels of difference, and
     strict equality would report false failures. */
  function tierDelivered(tier, track) {
    var s = track.getSettings ? track.getSettings() : {};
    if (!s.width || !s.height) return false;
    var shortEdge = Math.min(s.width, s.height);
    return shortEdge >= tier.height * 0.9;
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
        return pc.addTransceiver(track, { direction: DIR_SENDONLY }).sender;
      }
      return pc.addTransceiver(mid.type, { direction: DIR_SENDONLY }).sender;
    }
    /* 下行：recvonly，不挂 track。方向由 Layout 给出，服务端会镜像成 sendonly。 */
    /* Downlink: recvonly with no track. The server mirrors it to sendonly. */
    pc.addTransceiver(mid.type, { direction: mid.direction });
    return null;
  }

  /* ---------------- 媒体控制 ---------------- */

  /*
   * 静音与关摄像头都只用 track.enabled，不摘 track、不改 SDP。
   *
   * 为什么不是 removeTrack / replaceTrack(null)：那会让 m-line 变成 inactive，媒体面
   * 的方向与 SSRC 随之变化，等价于一次重新协商，而「一次协商固定到会议结束」是本项目
   * 的地基。track.enabled = false 只是停止编码，m-line 与 SSRC 全都不动。
   *
   * 为什么要 stop 而不是 enabled：关摄像头若只设 enabled=false，最后一帧会冻在别人的
   * 屏幕上，看起来像画面卡住而不是「他关了摄像头」。所以关摄像头走 stop()，重新打开时
   * 重新取流并 replaceTrack；静音则走 enabled，因为音频不需要「画面」这个概念，且
   * 重新取麦克风有可感知的延迟与权限抖动。
   *
   * Mute and camera-off both use track.enabled only: no track removal, no SDP change.
   *
   * Not removeTrack / replaceTrack(null): that turns the m-line inactive, changing the
   * media plane's direction and SSRC, which is a renegotiation in effect — and "one
   * negotiation fixes the conference" is this project's foundation. track.enabled = false
   * only stops encoding; the m-line and SSRC do not move.
   *
   * Camera-off stops the track rather than disabling it: a disabled track leaves its last
   * frame frozen on everyone else's screen, which reads as a stalled picture rather than
   * "he turned his camera off". Re-opening re-acquires and replaces the track. Mute uses
   * enabled instead, because audio has no "last frame" and re-acquiring a microphone adds
   * perceptible delay and permission churn.
   */
  function setMicEnabled(enabled) {
    if (!session) return;
    session.micOn = enabled;
    if (session.audioTrack) session.audioTrack.enabled = enabled;
    /* 本地预览跟着静音：听自己说话没有意义，而且会回授。
       The local preview follows the mute: hearing yourself is pointless and howls. */
    if (session.localPreview) session.localPreview.muted = true;
    renderLocalTile();
    /* 顶栏必须跟着更新：aria-pressed 与按钮文字都从 session 推导，漏掉这一步会出现
       「轨道已静音但按钮仍显示麦克风」的分裂状态（实测踩到）。
       The top bar must follow: aria-pressed and the button text are both derived from
       session, and skipping this leaves the track muted while the button still says
       "microphone" — a split state that was measured. */
    renderMediaControls();
  }

  async function setCamEnabled(enabled) {
    if (!session) return;
    if (enabled === session.camOn) return;

    if (!enabled) {
      /* 停轨而不是置 enabled=false：只有停掉才不会把最后一帧留在别人屏幕上。
         Stop the track rather than disabling it: only stopping keeps the last frame off
         everyone else's screen. */
      session.camOn = false;
      if (session.videoTrack) {
        session.videoTrack.stop();
        session.videoTrack = null;
      }
      /* 上行 sender 里仍留着这条已停的 track。置为 null 会让 m-line 变 inactive，
         所以改用 replaceTrack(null) 之外的办法：保留 sender 不动，等重新开摄像头时
         replaceTrack 换上新轨。中间这段时间上行发的是空帧，正是「关了摄像头」。
         The uplink sender still holds the stopped track. Nulling the sender would make
         the m-line inactive, so the sender is left alone and replaceTrack swaps in a new
         track when the camera comes back. In between, the uplink sends nothing, which is
         exactly what "camera off" means. */
      renderLocalTile();
      return;
    }

    /* 重新打开：先在旧档位取流，成功后 replaceTrack 换上。失败要可见，不能静默。
       取流前旧轨已经不存在（关摄像头时 stop 掉了），所以这里不需要先停。
       Re-open: acquire at the current tier, then replaceTrack. A failure must be visible.
       There is no old track to stop first — camera-off stopped it. */
    var tier = session.tier || DEFAULT_TIER;
    var acquired = await acquireTierVideo(tierById(tier));
    if (!acquired.track) {
      showToast(acquired.error);
      return;
    }
    await swapVideoTrack(acquired.track, acquired.stream);
    session.camOn = true;
    renderLocalTile();
  }

  /* 把新 video track 换进上行 sender。replaceTrack 不产生 SDP，是切档与重开摄像头
     共用的唯一路径。

     localStream 必须由「当前音轨 + 当前视频轨」重建，不能直接用新取到的那条视频流：
     那条流只有视频，直接覆盖会让麦克风从 localStream 里消失，退会时 stop 不到它，
     摄像头/麦克风指示灯就一直亮着（实测确认过这条路径会导致音轨泄漏）。

     Swaps a new video track into the uplink sender. replaceTrack produces no SDP and is
     the single path shared by a tier switch and a camera re-open.

     localStream is rebuilt from "current audio track + current video track" rather than
     replaced with the freshly acquired stream: that one carries video only, so overwriting
     would drop the microphone out of localStream, leave it unstoppable at departure, and
     keep the device indicator lit (measured: this path leaks the audio track). */
  async function swapVideoTrack(newTrack, newStream) {
    if (session.videoSender) {
      await session.videoSender.replaceTrack(newTrack);
    }
    if (session.videoTrack) session.videoTrack.stop();
    session.videoTrack = newTrack;

    var tracks = [];
    if (session.audioTrack) tracks.push(session.audioTrack);
    tracks.push(newTrack);
    session.localStream = new MediaStream(tracks);
    /* 新取到的这条流只借它的轨，容器本身不用了；停容器的轨会连带停掉 newTrack，
       所以不能 stop 它。 */
    /* The acquired stream only lends its track; the container is discarded. Stopping its
       tracks would stop newTrack too, so it is left alone. */
    void newStream;
  }

  function tierById(id) {
    for (var i = 0; i < TIERS.length; i++) {
      if (TIERS[i].id === id) return TIERS[i];
    }
    return TIERS[1];
  }

  /* 默认 720p，设备不支持时回落到它支持的最高档（480p 档是最后的兜底）。
     票面要求「默认落在 720p，不支持时回落到 480p」，而中间档位（只有 480p 与 1080p）
     取最高可用的那一档更符合直觉。
     Defaults to 720p and falls back to the highest supported tier when absent; the
     480p tier is the last resort. The ticket says "720p by default, 480p when absent";
     for the in-between case (480p and 1080p only) the highest available is the sensible
     choice. */
  function pickInitialTier(tiers) {
    if (!tiers || !tiers.length) return null;
    for (var i = 0; i < tiers.length; i++) {
      if (tiers[i].id === DEFAULT_TIER) return DEFAULT_TIER;
    }
    if (tiers.length === 1) return tiers[0].id;
    var hasFallback = false;
    for (var j = 0; j < tiers.length; j++) {
      if (tiers[j].id === FALLBACK_TIER) hasFallback = true;
    }
    return hasFallback && tiers.length === 2 ? FALLBACK_TIER : tiers[tiers.length - 1].id;
  }

  /* 把媒体的当前状态画到顶栏控件上。三个控件共用一个函数，因为它们的可点性互相依赖：
     没有麦克风时静音键无意义，没有档位时下拉无意义。 */
  /* Paints the current media state onto the top bar. One function for all three, because
     their enabled-ness depends on each other: a mute button means nothing with no
     microphone, and a select means nothing with no tiers. */
  function renderMediaControls() {
    if (!session) return;

    /* 麦克风：没有音轨就禁用并说明。aria-pressed 表达「已静音」，读屏据此播报。
       Microphone: disabled with no audio track, and aria-pressed carries "muted" so a
       screen reader announces the state. */
    btnMic.disabled = !session.audioTrack;
    btnMic.classList.toggle('on', !session.micOn);
    btnMic.setAttribute('aria-pressed', session.micOn ? 'false' : 'true');
    btnMic.querySelector('.meeting-btn-text').textContent = session.micOn ? '麦克风' : '已静音';

    /* 摄像头：没有视频轨就禁用。关掉之后按钮保持可点，用户要能再打开。
       Camera: disabled with no video track. Once off the button stays clickable so the
       user can turn it back on. */
    btnCam.disabled = !session.tiers;
    btnCam.classList.toggle('on', !session.camOn);
    btnCam.setAttribute('aria-pressed', session.camOn ? 'false' : 'true');
    btnCam.querySelector('.meeting-btn-text').textContent = session.camOn ? '摄像头' : '摄像头关';

    /* 档位：选项由能力裁剪，当前档位选中。没有档位就整个隐藏，而不是给一个空下拉。
       Tiers: options pruned by capability, current tier selected. No tiers means the whole
       control is hidden rather than left as an empty select. */
    var field = selectTier.closest('.meeting-field');
    if (!session.tiers || !session.tiers.length) {
      if (field) field.hidden = true;
      return;
    }
    if (field) field.hidden = false;
    selectTier.textContent = '';
    session.tiers.forEach(function (tier) {
      var option = document.createElement('option');
      option.value = tier.id;
      option.textContent = tier.label;
      selectTier.appendChild(option);
    });
    if (session.tier) selectTier.value = session.tier;
    /* 摄像头关着时档位只是「下次打开用哪档」，谈不上切换失败，仍可选。
       With the camera off the tier only says "what to use next time", so it stays
       selectable. */
    selectTier.disabled = false;
  }

  /*
   * 切换档位。
   *
   * 顺序是「停旧轨 → 取新流 → 换轨」，而不是「取新流 → 换轨 → 停旧轨」。后者看起来
   * 更安全（失败时旧轨还在），但在单摄像头设备上做不到：旧轨占着摄像头，新的
   * getUserMedia 会被硬件降级。实测确认——旧 720p 轨活着时请求 1920x1080 只能拿到
   * 1280x720，先停旧轨再请求才拿得到 1920x1080。
   *
   * 代价是取流失败时没有旧轨可用，必须回滚：按原档位重新取一次。如果连回滚都失败，
   * 摄像头就真的不可用了，那时退回「摄像头关」并说明，这是唯一诚实的表示。
   *
   * Switches tier.
   *
   * The order is "stop old, acquire, swap" rather than "acquire, swap, stop old". The
   * latter looks safer (the old track survives a failure) but cannot work on a
   * single-camera device: the old track holds the camera and the new getUserMedia gets
   * downgraded by the hardware. Measured — with a live 720p track, asking for 1920x1080
   * yields 1280x720; only after stopping it does 1920x1080 arrive.
   *
   * The cost is that a failed acquisition leaves no track, so it must roll back by
   * re-acquiring at the previous tier. If even that fails the camera is genuinely unusable,
   * and falling back to "camera off" with an explanation is the only honest state.
   */
  async function applyTier(tierID) {
    if (!session) return false;
    var previous = session.tier || DEFAULT_TIER;

    if (!session.camOn) {
      /* 摄像头关着时只记下选择，等重新打开时按新档位取流。开关本身不改档位状态。
         With the camera off, only record the choice; re-opening acquires at the new tier.
         Toggling does not change tier state. */
      session.tier = tierID;
      return true;
    }

    var tier = tierById(tierID);

    /* 先停旧轨让出摄像头。停之前先记下 sender 上挂的是哪条，回滚时要用。
       Release the camera by stopping the old track first, remembering what the sender
       holds so the rollback can restore it. */
    var hadTrack = session.videoTrack;
    if (hadTrack) hadTrack.stop();

    var acquired = await acquireTierVideo(tier);

    /* 交付尺寸不符也算失败：摄像头接受了约束却给更小的画面，档位标签就是假的。
       A short delivery is a failure too: the camera took the constraints and gave less,
       which makes the tier label a lie. */
    if (acquired.track && !tierDelivered(tier, acquired.track)) {
      var got = acquired.track.getSettings ? acquired.track.getSettings() : {};
      acquired.stream.getTracks().forEach(function (t) { t.stop(); });
      acquired = { track: null, stream: null,
                   error: '摄像头无法交付 ' + tier.label + '（实际 ' +
                          (got.width || '?') + '×' + (got.height || '?') + '）' };
    }

    if (!acquired.track) {
      var rolledBack = await rollbackTier(previous);
      /* 回滚成功才可以说「已保留原分辨率」。回滚也失败时摄像头已经关掉，必须说清楚，
         否则用户会以为还有画面。文案里的「保留」由这里决定，不由 acquireTierVideo 决定。
         Only a successful rollback may claim the old resolution was kept. A failed one
         has already turned the camera off and must say so, or the user believes there is
         still a picture. Whether "kept" applies is decided here, not in acquireTierVideo. */
      var reason = acquired.error.replace('已保留原分辨率', '').replace(/，$/, '');
      showToast(rolledBack ? reason : reason + '，摄像头已关闭');
      return false;
    }

    await swapVideoTrack(acquired.track, acquired.stream);
    session.tier = tierID;
    renderLocalTile();
    showToast('');
    return true;
  }

  /*
   * 档位回滚：按原档位重新取流。旧轨已经停掉，所以这不是「恢复」而是「重取」。
   *
   * 重取失败时把状态置为摄像头关，并把提示改成明确的失败。留着 camOn = true 而实际上
   * 没有轨会让界面显示一个不存在的画面。
   *
   * Rolls the tier back by re-acquiring at the previous tier. The old track is already
   * stopped, so this is a re-acquire, not a restore.
   *
   * If even that fails the camera is off and the caller says so. Leaving camOn = true with
   * no track would show a picture that does not exist.
   */
  async function rollbackTier(previousID) {
    var previous = tierById(previousID);
    var acquired = await acquireTierVideo(previous);
    if (acquired.track && tierDelivered(previous, acquired.track)) {
      await swapVideoTrack(acquired.track, acquired.stream);
      /* 回滚路径必须自己重画：applyTier 只在成功时重画，而这条路径不经过它。早先漏了
         这一步，窗格仍引用着旧 srcObject，看起来像摄像头坏了（实测：轨是 live，但
         video 元素上挂的还是已 ended 的那条）。
         The rollback path repaints on its own: applyTier only repaints on success and this
         path does not go through it. Earlier this step was missing and the tile kept the
         old srcObject, which looks like a broken camera (measured: the track was live while
         the video element still held the ended one). */
      renderLocalTile();
      return true;
    }
    if (acquired.stream) acquired.stream.getTracks().forEach(function (t) { t.stop(); });
    session.camOn = false;
    session.videoTrack = null;
    renderLocalTile();
    return false;
  }

  /* ---------------- 聊天 ---------------- */

  /*
   * 聊天状态。未读的判定全部在 SfuChat 里（纯函数、有单测），这里只持有它返回的状态
   * 并据此画界面。把「何时算已读」写在这里会变成一个没人能验证的布尔表达式。
   *
   * Chat state. Every unread decision lives in SfuChat (pure, unit-tested); this only holds
   * what it returns and paints accordingly. Inlining "when does this count as read" here
   * would produce a boolean expression nobody can verify.
   */
  var chatState = SfuChat.initialState();

  /* 渲染未读的两种表现：按钮上的红点与页面标题前缀。两者永远同进同退，因为它们读的是
     同一个 chatState.unread。
     Renders the two faces of unread: the dot on the button and the title prefix. They always
     move together because both read the same chatState.unread. */
  function renderChatState() {
    if (!session) return;

    chatDot.hidden = !SfuChat.showsDot(chatState);
    document.title = SfuChat.titleFor(chatState, session.roomID || '会议');

    var open = chatState.open === 'open';
    chatPanel.classList.toggle('open', open);
    chatPanel.setAttribute('aria-hidden', open ? 'false' : 'true');
    btnChat.setAttribute('aria-expanded', open ? 'true' : 'false');
  }

  function appendMessage(from, text, isSelf) {
    var item = document.createElement('div');
    item.className = 'chat-msg' + (isSelf ? ' self' : '');

    /* 显示发送者名字，取自服务端覆盖后的 from。本地发出的消息也用同一个名字：
       否则自己发的话在自己界面上没有署名，看起来像系统消息。
       Show the sender's name, taken from the server-overwritten from. A locally sent message
       uses the same name; otherwise your own line has no attribution and reads like a system
       notice. */
    var who = document.createElement('span');
    who.className = 'chat-msg-who';
    who.textContent = from;
    item.appendChild(who);

    var body = document.createElement('span');
    body.className = 'chat-msg-body';
    /* textContent，不是 innerHTML：对端送来的文本绝不能当 HTML 解析。这是最直接的
       XSS 面，而 textContent 顺带把换行也原样保留了。
       textContent, never innerHTML: text from a peer must never be parsed as HTML. That is
       the most direct XSS surface, and textContent also preserves newlines as-is. */
    body.textContent = text;
    item.appendChild(body);

    chatMessages.appendChild(item);
    /* 只在用户已经在看面板时滚到底。面板关着时滚动没有意义，而且会在打开时把位置
       弄到一个意料之外的地方。
       Scroll to the bottom only while the user is already looking at the panel. Scrolling
       while it is closed means nothing and would land the view somewhere unexpected on open. */
    if (chatState.open === 'open') chatMessages.scrollTop = chatMessages.scrollHeight;
  }

  function sendChat() {
    if (!session) return;

    var payload = SfuChat.outgoing(chatInput.value);
    if (!payload) {
      /* 空白不发送，也不报错：按 Enter 在空输入框里是很自然的动作。超长则要说一声，
         否则用户会以为发出去了。
         Blank is not sent and not an error: pressing Enter in an empty box is natural.
         Oversized gets a word, or the user believes it went out. */
      if (chatInput.value.trim() !== '') {
        showToast('消息过长（上限 ' + SfuChat.MAX_TEXT_LENGTH + ' 字），未发送');
      }
      return;
    }

    if (!session.chatChannel || session.chatChannel.readyState !== 'open') {
      /* 通道没就绪时明确说一声。静默丢弃是最糟的失败方式：用户以为发了，对方没收到。
         Say so when the channel is not ready. Silently dropping is the worst failure mode: the
         user believes it was sent and the other side never sees it. */
      showToast('聊天通道尚未就绪，消息未发送');
      return;
    }

    try {
      session.chatChannel.send(JSON.stringify(payload));
    } catch (err) {
      showToast('发送失败：' + (err && err.message ? err.message : '通道已关闭'));
      return;
    }

    /* 本地立即上屏。服务端不回显自己的消息（它只广播给别人），所以等回显等于永远看不到
       自己说了什么。名字用 session.userID，与服务端会填的 from 是同一个值。
       Echo locally at once. The server does not reflect your own message (it only broadcasts to
       others), so waiting for an echo means never seeing what you said. The name is
       session.userID, the same value the server would put in from. */
    appendMessage(session.userID, payload.text, true);
    chatInput.value = '';
    chatInput.style.height = 'auto';
  }

  function openChat() {
    chatState = SfuChat.openPanel(chatState);
    renderChatState();
    chatInput.focus();
  }

  function closeChat() {
    chatState = SfuChat.closePanel(chatState);
    renderChatState();
  }

  function toggleChat() {
    if (chatState.open === 'open') closeChat();
    else openChat();
  }

  /* 收到一条 datachannel 文本。解析与筛选在 SfuChat.parseIncoming（纯函数、有单测），
     这里只负责进列表与未读状态。
     One datachannel text arrives. Parsing and filtering live in SfuChat.parseIncoming (pure,
     unit-tested); this only appends and updates unread. */
  function receiveChat(raw) {
    var message = SfuChat.parseIncoming(raw);
    /* 丢弃要在状态机之前：一条坏消息不该点亮红点，否则用户点开面板只看到空气。
       Drop before touching the state machine: a bad frame must not light the dot, or the user
       opens the panel to find nothing. */
    if (!message) return;

    chatState = SfuChat.receive(chatState);
    appendMessage(message.from, message.text, false);
    renderChatState();
  }

  /* ---------------- 会议内提示 ---------------- */

  var toastTimer = null;

  /* 空字符串表示清除提示。定时清除而不是让提示常驻：切档失败的信息看过一次就够，
     常驻会盖住画面。 */
  /* An empty string clears the notice. It clears on a timer rather than staying: the
     reason a tier switch failed is worth reading once, and a permanent banner covers the
     picture. */
  function showToast(text) {
    if (toastTimer) {
      clearTimeout(toastTimer);
      toastTimer = null;
    }
    if (!text) {
      meetingToast.hidden = true;
      meetingToast.textContent = '';
      return;
    }
    meetingToast.textContent = text;
    meetingToast.hidden = false;
    toastTimer = setTimeout(function () {
      meetingToast.hidden = true;
      meetingToast.textContent = '';
    }, TOAST_TIMEOUT_MS);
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

  /* 测试钩子：当前视图形状。断言「三种点击各产生预期的主舞台与胶片条成员」只能读这个：
     数 DOM 里谁在 stage 谁在 strip 会依赖元素顺序，而顺序是实现细节。
     The current view shape. Asserting "each of the three clicks yields the expected stage and
     strip" has to read this: counting DOM membership would depend on element order, which is
     an implementation detail. */
  window.__sfuTestView = function () {
    if (!session) return null;
    var tiles = visibleTiles();
    return {
      order: tiles.map(function (t) { return t.id; }),
      pinned: session.pinned,
      gridHidden: grid.hidden,
      stageViewHidden: stageView.hidden,
      stageIDs: Array.prototype.map.call(stage.children, tileIDOf),
      stripIDs: Array.prototype.map.call(strip.children, tileIDOf),
      gridIDs: Array.prototype.map.call(grid.children, tileIDOf),
      columns: grid.style.gridTemplateColumns,
      rows: grid.style.gridTemplateRows,
    };
  };

  /* 测试钩子：按身份点一个窗格，走的是真实的点击路径（事件委托），不是直接调
     renderLayout。这样断言覆盖的是「点了之后会怎样」，而不是「函数返回值是多少」。
     Clicks a tile by identity through the real delegated handler rather than calling
     renderLayout. The assertion then covers "what happens when clicked", not "what the
     function returns". */
  window.__sfuTestClickTile = function (id) {
    var element;
    if (id === 'local') element = document.querySelector('.tile[data-mid="local"]');
    else element = document.querySelector('.tile[data-seat-id="' + id + '"]');
    if (!element) return false;
    element.click();
    return true;
  };

  /* 测试钩子：聊天状态与消息列表。未读的三种转移在单测里逐条钉住，浏览器侧要验的是
     「状态有没有真的画到红点与标题上」，所以这里返回的是渲染的输入加上渲染的结果。
     Chat state and the message list. The three unread transitions are pinned in the unit suite;
     what the browser side must verify is "did the state reach the dot and the title", so this
     returns both the render inputs and their outcome. */
  window.__sfuTestChat = function () {
    if (!session) return null;
    return {
      open: chatState.open,
      focused: chatState.focused,
      unread: chatState.unread,
      dotHidden: chatDot.hidden,
      title: document.title,
      panelOpen: chatPanel.classList.contains('open'),
      messages: Array.prototype.map.call(
        chatMessages.querySelectorAll('.chat-msg'),
        function (el) {
          return {
            who: (el.querySelector('.chat-msg-who') || {}).textContent || '',
            text: (el.querySelector('.chat-msg-body') || {}).textContent || '',
            self: el.classList.contains('self'),
          };
        }),
      channelState: session.chatChannel ? session.chatChannel.readyState : null,
    };
  };

  /* 测试钩子：按服务端会发出的帧形状喂一条消息给接收路径。存在的理由是集成测试里两个
     浏览器之间的真实 datachannel 需要 ICE 连通，而沙箱里连不上（见设计文档 §9 末尾）。
     这里走的是 onmessage 会走的那条函数，只是绕开了传输层。
     Feeds one message to the receive path in the shape the server sends. It exists because a
     real datachannel between two browsers needs ICE to complete, which the sandbox cannot do
     (see the end of section 9). This calls the same function onmessage would, skipping only
     the transport. */
  window.__sfuTestReceiveChat = function (framed) {
    receiveChat(typeof framed === 'string' ? framed : JSON.stringify(framed));
  };

  /* 测试钩子：模拟焦点变化。真实焦点由 window 事件驱动，而无头浏览器里 document.hasFocus()
     的行为不稳定，断言不该依赖它。
     Simulates a focus change. Real focus is driven by window events, and document.hasFocus() is
     unreliable in headless Chromium, so assertions must not depend on it. */
  window.__sfuTestSetFocus = function (focused) {
    if (!session) return;
    chatState = SfuChat.setFocus(chatState, !!focused);
    renderChatState();
  };

  window.__sfuTestLayout = function () {
    return session ? { layout: session.layout, seatMids: session.seatMids } : null;
  };

  /* 测试钩子：媒体控制状态。断言「关摄像头必须释放设备」需要看到轨本身，而关掉之后
     video 元素的 srcObject 是空的，DOM 上读不到任何痕迹。
     Media control state. Asserting "camera off releases the device" needs the track
     itself, and once the camera is off the video element's srcObject is empty — nothing
     is observable from the DOM. */
  window.__sfuTestMediaState = function () {
    if (!session) return null;
    return {
      micOn: session.micOn,
      camOn: session.camOn,
      tier: session.tier,
      tiers: session.tiers ? session.tiers.map(function (t) { return t.id; }) : null,
      audioTrack: session.audioTrack ? session.audioTrack.readyState : null,
      videoTrack: session.videoTrack ? session.videoTrack.readyState : null,
    };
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
    /* 锁住这个 mid：真实 ontrack 可能比这次注入更晚到达（协商与 ICE 都是异步的），
       覆盖掉注入的流会让「只有音频轨」的断言变成「有视频轨」而失败（实测 1/3 概率）。
       断言要观察的是注入的那个形状，所以之后真实 track 不再改写这一路。
       Lock this mid: a real ontrack can arrive after this injection (negotiation and ICE
       are both async) and overwrite it, turning the "audio only" assertion into "has
       video" and failing (measured: 1 in 3 runs). The assertion is about the injected
       shape, so real tracks stop rewriting this mid afterwards. */
    if (!session.testLockedMids) session.testLockedMids = Object.create(null);
    session.testLockedMids[mid] = true;    var seatID = session.seatMids && session.seatMids.byMid[mid];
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
    stage.textContent = '';
    strip.textContent = '';
    grid.hidden = false;
    stageView.hidden = true;
    /* 聊天状态与消息随会话一起清掉：换房间后不该还挂着上一个房间的对话与红点。
       Chat state and messages clear with the session: a new room must not inherit the previous
       room's conversation or unread dot. */
    chatState = SfuChat.initialState();
    chatMessages.textContent = '';
    chatInput.value = '';
    chatInput.style.height = 'auto';
    chatPanel.classList.remove('open');
    chatPanel.setAttribute('aria-hidden', 'true');
    chatDot.hidden = true;
    document.title = '会议';
    showToast('');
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

    /* negotiated datachannel：id 由双方事先约定，不依赖 DCEP 打开。它同时是 offer 里
       那条 application m-line 的来源，而那条 m-line 在入会这一刻就冻结进 SDP 了。
       必须留引用：后面所有聊天都走这一条，不新建第二条连接或通道。
       A negotiated data channel: the id is agreed in advance, so no DCEP exchange is needed.
       It is also what makes the offer carry the application m-line, frozen into the SDP at
       join. The reference must be kept: all chat goes over this one, with no second
       connection or channel. */
    var chatChannel = pc.createDataChannel('chat', { negotiated: true, id: 0 });

    /* 收到的每一帧都可能是聊天或状态自报（kind 区分）。解析在 SfuChat 里做。
       Every received frame may be chat or a state report (distinguished by kind). Parsing
       happens in SfuChat. */
    chatChannel.onmessage = function (event) {
      receiveChat(event.data);
    };
    session.chatChannel = chatChannel;

    var media = await captureLocalMedia();
    if (media.reason) meetingFallback.textContent = media.reason;
    meetingFallback.hidden = !media.reason;

    var audioTrack = null;
    var videoTrack = null;
    if (media.stream) {
      audioTrack = media.stream.getAudioTracks()[0] || null;
      videoTrack = media.stream.getVideoTracks()[0] || null;
    }

    /* 上行 sender 必须留档：静音改 track.enabled，切档与重开摄像头走 replaceTrack，
       两条路径都要拿到同一对 sender，不能每次重新查 transceiver 列表——那会在
       Layout 顺序与列表顺序不一致时静默挑错一条 m-line。
       The uplink senders are kept: mute sets track.enabled, while a tier switch and a
       camera re-open call replaceTrack. Both need the same pair, and re-searching the
       transceiver list each time would silently pick the wrong m-line if its order ever
       diverged from the Layout's. */
    var audioSender = null;
    var videoSender = null;

    accept.layout.mids.forEach(function (mid) {
      var track = mid.type === TYPE_AUDIO ? audioTrack : videoTrack;
      var sender = addTransceiverFor(pc, mid, mid.kind === KIND_UPLINK ? track : null);
      if (mid.kind === KIND_UPLINK && sender) {
        if (mid.type === TYPE_AUDIO) audioSender = sender;
        else if (mid.type === TYPE_VIDEO) videoSender = sender;
      }
    });

    session.localStream = media.stream;
    session.pc = pc;
    session.layout = accept.layout;
    session.roomID = accept.room_id;
    session.userID = accept.user_id;
    session.joined = true;
    session.seatMids = buildSeatMidMap(accept.layout);

    session.audioTrack = audioTrack;
    session.videoTrack = videoTrack;
    session.audioSender = audioSender;
    session.videoSender = videoSender;
    session.micOn = !!audioTrack;
    session.camOn = !!videoTrack;

    /* 档位只在入会时探测一次。没有视频轨就没有可裁的档位，整个控件隐藏。
       Tiers are probed once, at join. With no video track there is nothing to prune, and
       the whole control is hidden. */
    session.tiers = probeTiers(media.stream);
    session.tier = pickInitialTier(session.tiers);
    renderMediaControls();

    /* 上行本地预览：静音，因为同时播放麦克风会啸叫；镜像，因为人看自己期待镜像。 */
    /* Uplink local preview: muted (playing the microphone back howls) and mirrored
       (people expect to see themselves mirrored). */
    renderLocalTile();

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

  /*
   * 本地窗格。与远端窗格共用同一套结构（video + 占位 + 名字 + 提示），只是多一个
   * mirrored 类，并且不参与 seat_update 的增删。
   *
   * 每次重画都重建元素而不是复用：本地窗格只有一个，重建的代价是几次 DOM 操作，而
   * 复用需要额外记录「上次画的是什么状态」，那份状态一旦不同步就会出现「摄像头关了
   * 但占位没出来」这类问题。远端窗格必须复用（票 05），本地不必。
   *
   * The local tile. Same structure as a remote tile (video + placeholder + name + hint)
   * plus the mirrored class, and it takes no part in seat_update add/remove.
   *
   * It is rebuilt on every repaint rather than reused: there is only one, so a rebuild
   * costs a few DOM operations, while reuse would need a record of "what was painted
   * last" — and a stale copy of that state is exactly how "camera off but no placeholder"
   * happens. Remote tiles must be reused (ticket 05); this one need not be.
   */
  /* 本地窗格常驻在 grid 的第一个位置。远端窗格由 renderSeats 增删，两者不能互相清空：
     早先版本在 renderLocalTile 里写 grid.textContent = ''，一次静音就把所有远端窗格
     拆掉了。现在只替换本地那一个节点。
     The local tile lives permanently at the front of the grid. Remote tiles are added and
     removed by renderSeats, and neither may wipe the other: an earlier version wrote
     grid.textContent = '' here, so a single mute destroyed every remote tile. Only the
     local node is replaced now. */
  function renderLocalTile() {
    if (!session) return;

    var tile = document.createElement('div');
    tile.className = 'tile mirrored';
    tile.dataset.mid = 'local';

    var video = document.createElement('video');
    video.autoplay = true;
    video.playsInline = true;
    /* 本地预览必须静音，否则自己的麦克风会回授。这不是可选项。
       The local preview must be muted, or the microphone feeds back. Not optional. */
    video.muted = true;
    if (session.camOn && session.localStream) video.srcObject = session.localStream;
    video.hidden = !session.camOn;
    tile.appendChild(video);

    var placeholder = document.createElement('div');
    placeholder.className = 'tile-placeholder';
    placeholder.textContent = initialsOf(session.userID);
    placeholder.hidden = !!session.camOn;
    tile.appendChild(placeholder);

    var meta = document.createElement('div');
    meta.className = 'tile-meta';

    var name = document.createElement('span');
    name.className = 'tile-name';
    name.textContent = session.userID + '（本地预览）';
    meta.appendChild(name);

    /* 静音状态只标在自己窗格上：别人听不到是真的，但「我按了静音」这件事需要反馈。
       The mute state is shown on your own tile only: others genuinely cannot hear you, but
       "I pressed mute" needs feedback. */
    if (!session.micOn) {
      var micBadge = document.createElement('span');
      micBadge.className = 'tile-badge muted';
      micBadge.textContent = '已静音';
      meta.appendChild(micBadge);
    }

    tile.appendChild(meta);

    var hint = document.createElement('span');
    hint.className = 'tile-hint';
    if (!session.camOn) hint.textContent = '摄像头已关';
    tile.appendChild(hint);

    /* 本地窗格在任意容器里都可能存在：未 pin 时在 grid，pin 时可能在主舞台或胶片条。
       所以按文档级查找，并且在**原父容器里**原位替换——把它搬回 grid 会让被 pin 的
       本地窗格跳一下。
       The local tile can be in any container: the grid when unpinned, the stage or strip
       when pinned. So it is found document-wide and replaced in place **within its current
       parent**; moving it back to the grid would make a pinned local preview jump. */
    var existing = document.querySelector('.tile[data-mid="local"]');
    if (existing && existing.parentNode) {
      existing.parentNode.replaceChild(tile, existing);
    } else {
      grid.insertBefore(tile, grid.firstChild);
    }

    session.localPreview = video;
    renderLayout();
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
    /* 被测试锁住的 mid 不接受真实 track，见 __sfuTestRemoteStream。 */
    /* A locked mid ignores real tracks; see __sfuTestRemoteStream. */
    if (isLockedMid(mid)) return;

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

  /* 某个 mid 是否被测试锁住。锁只由 __sfuTestRemoteStream 设立，生产路径永不设置，
     所以这是一个恒为假的分支——它的存在是为了让「注入的流不被真实流覆盖」可断言。 */
  /* Whether a mid is locked by a test. Only __sfuTestRemoteStream sets a lock; the
     production path never does, so this branch is always false there — it exists so that
     "the injected stream is not overwritten by a real one" is assertable. */
  function isLockedMid(mid) {
    return !!(session && session.testLockedMids && session.testLockedMids[mid]);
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
    renderLayout();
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
        /* 被测试锁住的 mid 不重新挂真实流：注入的流是断言要观察的那个形状，任何一次
           晚到的 seat_update 都不该把它换回去（实测：断连是异步的，在途帧仍会触发这里，
           造成 1/3 概率失败）。
           A locked mid is not re-attached to the real stream: the injected one is the shape
           the assertion observes, and no late seat_update may put the real one back
           (measured: disconnecting is async, an in-flight frame still lands here and causes
           a 1-in-3 failure). */
        if (mids && mids.video_mid && !isLockedMid(mids.video_mid)) {
          attachStreamToSeat(mids.video_mid);
        }
      }

      paintTile(tile, seat.resolved === true);
    });

    renderLayout();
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
     两块位置。

     几何本身由 layout.js 的纯函数给出，这里只把它写成 CSS。列数与行数的规则（1 人
     1 列、3–4 人 2 列、5–6 人 3 列……）全部在那边，单测也在那边。
     Only visible tiles count: a hidden tile still occupies a grid cell, and not excluding
     it would leave two empty slots in a single-person room.

     The geometry itself comes from layout.js's pure functions; this only writes it as CSS.
     The column and row rules all live over there, and so do the unit tests. */
  function relayoutGrid() {
    var visible = visibleTiles();
    var geometry = SfuLayout.gridFor(visible.length);
    grid.style.gridTemplateColumns = 'repeat(' + geometry.columns + ', minmax(0, 1fr))';
    grid.style.gridTemplateRows = 'repeat(' + geometry.rows + ', minmax(0, 1fr))';
  }

  /*
   * 可见窗格的身份与元素，按渲染顺序（本地在前）。
   *
   * 不能只扫 grid.children：pin 之后窗格被搬进主舞台与胶片条，网格是空的。所以身份
   * 来源是 session.tiles（远端）加上本地预览，元素从任意一个容器里找。
   *
   * The visible tiles' identities and elements in render order (local first).
   *
   * grid.children is not enough: once pinned, tiles live in the stage and strip and the grid
   * is empty. Identities therefore come from session.tiles (remote) plus the local preview,
   * and each element is looked up wherever it currently sits.
   */
  function visibleTiles() {
    var result = [];

    var local = document.querySelector('.tile[data-mid="local"]');
    if (local && !local.hidden) result.push({ id: 'local', element: local });

    Object.keys(session.tiles).forEach(function (seatID) {
      var element = session.tiles[seatID].element;
      if (element.hidden) return;
      result.push({ id: seatID, element: element });
    });

    return result;
  }

  function tileIDOf(element) {
    if (element.dataset.mid === 'local') return 'local';
    return element.dataset.seatId || '';
  }

  /*
   * 按 pin 状态把窗格放到网格、主舞台或胶片条。
   *
   * 窗格元素是**移动**而不是重建：从文档里摘下再插回去，<video> 的 srcObject 与播放
   * 位置都保留（HTML 规范如此，只有 load() 才会重置）。重建会丢掉已挂的流，而流是
   * 缓存在 session.remoteStreams 里的，重建后要重新 attach，多一条会出错的路径。
   *
   * 三种视图都由 layout.js 的 viewFor 算出来，这里不判断，只执行。因此「被 pin 者
   * 离开自动还原」不需要额外分支：id 不在可见集合里，viewFor 就返回网格。
   *
   * Places tiles into the grid, the stage, or the strip according to the pin state.
   *
   * Tiles are *moved*, never rebuilt: detaching and re-inserting an element keeps a
   * <video>'s srcObject and playback position (per the HTML spec, only load() resets it).
   * Rebuilding would drop the attached stream, which is cached in session.remoteStreams,
   * adding a path that can go wrong.
   *
   * All three views come from layout.js's viewFor; this only executes them. So "unpin when
   * the pinned person leaves" needs no extra branch: an id absent from the visible set makes
   * viewFor return the grid.
   */
  function renderLayout() {
    if (!session) return;

    var tiles = visibleTiles();
    var byID = Object.create(null);
    var order = [];
    tiles.forEach(function (t) {
      byID[t.id] = t.element;
      order.push(t.id);
    });

    var view = SfuLayout.viewFor(order, session.pinned);
    session.pinned = view.pinned;

    if (view.grid) {
      stageView.hidden = true;
      grid.hidden = false;
      /* 网格里按 order 重排一次：pin 期间搬走的元素要回到网格，原位置已经在它后面了。
         每次都按 order 重排而不是「插回记下的下标」，因为下标会随增删失效。
         Reorder inside the grid once: elements that left for the stage must come back, and
         their old slot is behind something else now. Reordering by order every time beats
         "insert back at the recorded index", because recorded indices go stale.
         appendChild 对已在 grid 里的元素是移动，不是复制。 */
      /* appendChild on an element already in the grid moves it, never copies it. */
      order.forEach(function (id) { grid.appendChild(byID[id]); });
      relayoutGrid();
      return;
    }

    /* pin 状态：网格让位给主舞台 + 胶片条。网格里的元素先全部摘出去，避免同一个
       <video> 同时存在于两处。
       Pinned: the grid yields to the stage plus strip. Every element leaves the grid first so
       one <video> is never in two places at once. */
    grid.hidden = true;
    stageView.hidden = false;

    stage.textContent = '';
    strip.textContent = '';
    stage.appendChild(byID[view.stage]);
    view.strip.forEach(function (id) { strip.appendChild(byID[id]); });

    /* 主舞台只有一个窗格，它是 flex 里撑满的那个；胶片条是一行横向列表，列数按成员数。
       网格此时是隐藏的，所以不再算网格几何——算了也不会显示，只会让下一份断言读到
       一个与当前视图无关的列数。
       The stage holds one tile that fills the flex area; the strip is a single horizontal
       row whose column count follows its members. The grid is hidden now, so its geometry is
       no longer computed: it would not show, and it would only make the next assertion read a
       column count unrelated to what is on screen. */
    strip.style.gridTemplateColumns = 'repeat(' + Math.max(1, view.strip.length) + ', minmax(0, 1fr))';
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
                seatMids: null,
                testLockedMids: null,
                /* 媒体控制状态。这里只存「当前是什么」，不存「应该是什么」，没有第二份
                   真相。 */
                /* Media control state: what is currently true, never what should be. There
                   is no second source of truth. */
                audioTrack: null, videoTrack: null,
                audioSender: null, videoSender: null,
                localPreview: null,
                micOn: true, camOn: true,
                tier: null, tiers: null,
                /* 被 pin 的窗格身份，纯本地状态：不进信令，退出重进不复原。
                   The pinned tile's identity. Purely local: never signalled, never restored
                   on rejoin. */
                pinned: null,
                /* 聊天通道。整场会议只有一条，见 startMeeting。
                   The chat channel. There is exactly one for the whole meeting; see
                   startMeeting. */
                chatChannel: null };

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
        /* 入会时把聊天状态归零并同步一次标题：上一个房间可能留了未读前缀。
           Reset chat on admission and sync the title once: the previous room may have left an
           unread prefix behind. */
        chatState = SfuChat.initialState();
        document.title = SfuChat.titleFor(chatState, msg.room_id);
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

  btnChat.addEventListener('click', function () {
    if (!session) return;
    toggleChat();
  });

  btnChatClose.addEventListener('click', function () {
    if (!session) return;
    closeChat();
    /* 焦点回到按钮：关闭后焦点留在已隐藏的输入框里会让键盘用户困住。
       Return focus to the button: leaving it inside a hidden textarea traps keyboard users. */
    btnChat.focus();
  });

  btnChatSend.addEventListener('click', function () {
    sendChat();
  });

  chatInput.addEventListener('keydown', function (event) {
    /* Enter 发送，Shift+Enter 换行（票面要求）。检查 isComposing：中文输入法用 Enter
       确认候选词时不能顺手把半截拼音发出去——这是最容易漏的一条，而它只在真实输入法
       下出现。
       Enter sends, Shift+Enter breaks the line (as the ticket asks). isComposing is checked
       so an IME confirming a candidate with Enter does not send half a pinyin syllable — the
       easiest rule to miss, and it only shows up with a real input method. */
    if (event.key !== 'Enter') return;
    if (event.shiftKey) return;
    if (event.isComposing) return;
    event.preventDefault();
    sendChat();
  });

  /* 输入框随内容长高，封顶在一个上限，超过就滚动。多行消息在固定 38px 的单行框里看不全。
     The box grows with its content up to a cap, then scrolls: a multi-line message is
     invisible in a fixed 38px single-line field. */
  chatInput.addEventListener('input', function () {
    chatInput.style.height = 'auto';
    chatInput.style.height = Math.min(chatInput.scrollHeight, 120) + 'px';
  });

  /*
   * 焦点与可见性都算「用户在看」。只用 focus 不够：切到别的窗口时 window 仍有 focus，
   * document.hasFocus() 才会变假；而切到同一个浏览器窗口的另一个标签页时连 hasFocus()
   * 都可能仍为真，visibilitychange 才是可靠的那个信号。两个都接，任一为假即视为失焦。
   *
   * Both focus and visibility count as "the user is looking". focus alone is not enough:
   * switching to another window leaves the window focused while document.hasFocus() turns
   * false, and switching to another tab in the same window can leave even hasFocus() true,
   * where visibilitychange is the reliable signal. Both are wired; either being false counts
   * as blurred.
   */
  function syncFocus() {
    if (!session) return;
    var focused = document.hasFocus() && document.visibilityState === 'visible';
    chatState = SfuChat.setFocus(chatState, focused);
    renderChatState();
  }

  window.addEventListener('focus', syncFocus);
  window.addEventListener('blur', syncFocus);
  document.addEventListener('visibilitychange', syncFocus);

  /*
   * pin 的点击。用事件委托挂在会议屏上，一处覆盖三种点击：网格里的窗格、主舞台、胶片条
   * 里的窗格。三者的差别只在「身份」，而身份由最近的 [data-seat-id] / [data-mid="local"]
   * 提供——这也正是 layout.js 的 nextPinned 需要的全部输入。
   *
   * 点击不区分「点的是哪块区域」：主舞台与窗格是同一个元素（pin 时窗格被移进主舞台），
   * 所以「点主舞台」在 DOM 上就是「点那个窗格」。区分它们的成本是一层包装元素，收益是
   * 零——nextPinned 已经用「点的就是被 pin 的那个」表达了还原。
   *
   * Pin clicks. Delegated on the meeting screen so one listener covers all three: a tile in
   * the grid, the stage, and a tile in the strip. They differ only in identity, which the
   * nearest [data-seat-id] / [data-mid="local"] supplies — exactly nextPinned's input.
   *
   * Clicks do not distinguish "which region": the stage and the tile are one element (pinned,
   * the tile moves into the stage), so "clicking the stage" is "clicking that tile" in the
   * DOM. A wrapper element could separate them, at the cost of a node for no gain —
   * nextPinned already reads "clicking the pinned one" as unpinning.
   */
  meetingScreen.addEventListener('click', function (event) {
    if (!session) return;
    /* 顶栏、提示条与聊天面板不参与 pin：它们里的按钮点一下不该改变布局。
       The top bar, notice and chat panel take no part in pinning: a click on their controls
       must not change the layout. */
    if (event.target.closest('.meeting-top, .meeting-toast, .chat-panel')) return;

    var tile = event.target.closest('.tile');
    if (!tile || tile.hidden) return;

    var id = tileIDOf(tile);
    if (!id) return;

    session.pinned = SfuLayout.nextPinned(session.pinned, id);
    renderLayout();
  });

  btnMic.addEventListener('click', function () {
    if (!session || !session.audioTrack) return;
    setMicEnabled(!session.micOn);
  });

  btnCam.addEventListener('click', function () {
    if (!session || !session.tiers) return;
    /* 切摄像头是异步的（关是同步的，开要重新取流）。禁用按钮避免连点两次并发取流，
       取流失败时 finally 会恢复。 */
    /* Toggling the camera is async (off is sync, on re-acquires). The button is disabled
       to stop a double click from running two acquisitions; finally restores it, so a
       failure does not leave it stuck. */
    btnCam.disabled = true;
    setCamEnabled(!session.camOn).finally(function () {
      renderMediaControls();
    });
  });

  selectTier.addEventListener('change', function () {
    if (!session) return;
    var target = selectTier.value;
    if (target === session.tier) return;
    selectTier.disabled = true;
    applyTier(target).finally(function () {
      renderMediaControls();
      /* applyTier 在失败时不会改 session.tier，所以这里把下拉拨回真实档位，否则界面
         会显示一个并未生效的档位。
         applyTier leaves session.tier alone on failure, so the select is moved back to the
         real tier; otherwise the UI would show a tier that never took effect. */
      if (session.tier) selectTier.value = session.tier;
      selectTier.disabled = false;
    });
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
