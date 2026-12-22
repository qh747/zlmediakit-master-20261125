/*
 * webroom 会议前端：信令、协商与窗格绑定。
 *
 * 两条约束决定了整个文件的形状：
 *
 * 1. **一次协商固定到会议结束。** 入会时按 Layout 建好全部 transceiver 与
 *    datachannel，此后换人、静音、关摄像头、切换分辨率都不得再产生 SDP。
 *    这条约束是座位可以换人的前提：mid 稳定，服务端才能把另一颗源绑到同一个
 *    mid 上，前端只换 srcObject。
 * 2. **mid 由浏览器按 transceiver 创建顺序分配，连续且从 0 开始。** 因此必须严格
 *    按 Layout 的数组顺序建 transceiver，不能跳、不能换序。浏览器按创建顺序发 mid，跳一个就会空一号。
 *
 * Two constraints shape this file:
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
  /* 口令不沿用 IDPattern：房间名可以有 - 和 _，口令只能是字母或数字，4–32 位。
     The password does not reuse IDPattern. Room names may contain - and _;
     the password is letters or digits only, 4–32 characters. */
  var TOKEN_PATTERN = /^[A-Za-z0-9]+$/;
  var MIN_TOKEN_LEN = 4;
  var MAX_TOKEN_LEN = 32;

  /* 保活：服务端的 ReadTimeout 是 75 秒，30 秒一次的 ping 让连接不会因空闲被断。 */
  /* Keepalive: the server's ReadTimeout is 75s, so a 30s ping keeps the socket alive. */
  var PING_INTERVAL_MS = 30000;

  /* 入会闹钟，两段各这么久。第一段等套接字打开；打开后重新计时，第二段等 join_accept。
     任一段到点都告诉用户，而不是让按钮停在「正在连接…」。 */
  /* Join timer. Each phase lasts this long. The first waits for the socket to open;
     once it opens the clock starts over and the second waits for join_accept.
     Either phase tells the user, instead of leaving the button on "connecting…". */
  var CONNECT_TIMEOUT_MS = 10000;

  /* 屏幕共享采集约束：只限帧率 15fps，不请求宽高上限。浏览器对屏幕采集的宽高约束
     只做等比降采样、绝不上采样，留着它会让守规矩的浏览器在采集端就把原画压掉；
     分辨率封顶交给发送端的编码参数。 */
  /* Share capture constraints: cap the frame rate at 15fps only and request no width
     or height. Browsers only downscale screen-capture size constraints and never
     upscale, so keeping them would let a compliant browser shrink 原画 at capture
     time; the resolution cap belongs to the sender's encoding parameters. */
  var SHARE_VIDEO_CONSTRAINTS = {
    frameRate: { ideal: 15, max: 15 }
  };
  var SHARE_VIDEO_MAX_FRAMERATE = SHARE_VIDEO_CONSTRAINTS.frameRate.max;
  var SHARE_VIDEO_MIN_FRAMERATE = 5;
  /* 共享画质三档：高清、超清、原画。数值是发送端编码的绝对上限与码率；采集只限
     帧率、不再请求宽高，所以原画能把整块屏幕按原生分辨率发出去。原画没有分辨率
     上限，等比回退倍数为 1；共享者从悬浮层选档，每路共享默认从超清起。 */
  /* The three share quality tiers: 高清, 超清, 原画. The numbers are the sender's
     absolute cap and bitrate; capture only caps the frame rate and no longer
     requests a size, so 原画 can send the whole screen at its native resolution.
     原画 has no resolution cap and its relative fallback is always 1; the sharer
     picks from the hover overlay and every share starts at 超清. */
  var SHARE_TIERS = [
    { id: '720', width: 1280, height: 720, maxBitrate: 1200000, label: '高清' },
    { id: '1080', width: 1920, height: 1080, maxBitrate: 2500000, label: '超清' },
    { id: 'original', width: null, height: null, maxBitrate: 6000000, label: '原画' }
  ];
  var DEFAULT_SHARE_TIER = '1080';

  function shareTierById(id) {
    for (var i = 0; i < SHARE_TIERS.length; i++) {
      if (SHARE_TIERS[i].id === id) return SHARE_TIERS[i];
    }
    for (var j = 0; j < SHARE_TIERS.length; j++) {
      if (SHARE_TIERS[j].id === DEFAULT_SHARE_TIER) return SHARE_TIERS[j];
    }
    return SHARE_TIERS[0];
  }

  /* 档位有没有分辨率上限只看 width/height 是否都给；原画两栏为空即无上限。 */
  /* Whether a tier caps resolution comes from width and height both being present;
     原画 leaves both empty and therefore has no cap. */
  function shareTierHasResolutionCap(tier) {
    return !!(tier && tier.width && tier.height);
  }
  /* 共享画面缩放平移：双击在点击处步进 4 倍或复位、上限 8 倍、有界平移这三条
     照 Nextcloud Talk；滚轮灵敏度、双击 tap 的时间/距离阈值与拖拽阈值是这里
     选定的手势参数。 */
  /* Share zoom/pan: the click-point 4x double-click step/reset, the 8x cap and
     bounded panning follow Nextcloud Talk; the wheel sensitivity, double-tap
     time/distance thresholds and the drag threshold are gesture parameters chosen
     here. */
  var SHARE_ZOOM_MIN = 1;
  var SHARE_ZOOM_MAX = 8;
  var SHARE_ZOOM_DOUBLE_CLICK_SCALE = 4;
  var SHARE_ZOOM_WHEEL_SENSITIVITY = 0.0015;
  var SHARE_ZOOM_DRAG_THRESHOLD = 5;
  var SHARE_ZOOM_DOUBLE_TAP_MS = 350;
  var SHARE_ZOOM_DOUBLE_TAP_DISTANCE = 30;
  /* 触屏双击 tap 由页面自己识别；浏览器随后仍可能补发兼容鼠标的 dblclick，
     这段时间内忽略它，保证一次双 tap 只切换一次。 */
  /* A touch double tap is recognised by the page itself; browsers may still emit a
     compatibility mouse dblclick right after it, so ignore that for this window and
     let one double tap toggle exactly once. */
  var SHARE_TOUCH_MOUSE_GUARD_MS = 700;

  /* 会中提示的自动消失时间。切档失败和禁麦说明共用这一条，5 秒够读完，再久会盖住画面。 */
  /* How long the one in-meeting notice stays. Tier failures and Host-mute share it:
     5 seconds is enough to read, and longer would cover the picture. */
  var TOAST_TIMEOUT_MS = 5000;

  /* 浏览器控制台日志。不写文件；F12 里用 [webroom] 过滤即可。
     信令带回来的 reason 可能含查询密钥，写控制台之前先抹掉。
     Browser console logging. No files; filter F12 on [webroom].
     A reason from the signaling service may carry a query secret, so it is
     redacted before it reaches the console. */
  function redactQuerySecrets(text) {
    if (!text) return text;
    return String(text).replace(/(^|[?&\s])(hook_secret|secret)(=|%3[Dd])[^&\s]*/gi, function (_m, pre, key, eq) {
      return pre + key + eq + 'redacted';
    });
  }

  function webroomLog(level, event, detail) {
    var fn = console[level] || console.log;
    if (detail && typeof detail.reason === 'string') {
      detail = Object.assign({}, detail, { reason: redactQuerySecrets(detail.reason) });
    }
    if (detail === undefined) fn.call(console, '[webroom]', event);
    else fn.call(console, '[webroom]', event, detail);
  }

  /* ---------------- DOM ---------------- */

  var joinScreen = document.getElementById('join-screen');
  var meetingScreen = document.getElementById('meeting-screen');
  var joinForm = document.getElementById('join-form');
  var joinSubmit = document.getElementById('join-submit');
  var joinStatus = document.getElementById('join-status');
  var joinRoom = document.getElementById('join-room');
  var joinUser = document.getElementById('join-user');
  var joinToken = document.getElementById('join-token');
  var joinTokenEye = document.getElementById('join-token-eye');
  var btnInvite = document.getElementById('btn-invite');
  /* 最近一次点「链接」准备写入剪贴板的 URL。弹出层已经去掉，钩子只读这个和提示条。 */
  /* The URL the last「链接」click tried to copy. There is no popover; the hook
     reads this and the toast. */
  var lastInviteURL = '';
  var meetingRoomName = document.getElementById('meeting-room-name');
  var meetingToast = document.getElementById('meeting-toast');
  var meetingToastText = document.getElementById('meeting-toast-text');
  var meetingToastClose = document.getElementById('meeting-toast-close');
  var recordTray = document.getElementById('record-tray');
  var recordTrayCopy = document.getElementById('record-tray-copy');
  var recordTrayVideo = document.getElementById('record-tray-video');
  var recordTrayDownload = document.getElementById('record-tray-download');
  var recordTrayClose = document.getElementById('record-tray-close');
  var meetingJoining = document.getElementById('meeting-joining');
  var btnLeave = document.getElementById('btn-leave');
  var btnLabels = document.getElementById('btn-labels');
  var btnMic = document.getElementById('btn-mic');
  var btnCam = document.getElementById('btn-cam');
  var btnShare = document.getElementById('btn-share');
  var btnMicDevice = document.getElementById('btn-mic-device');
  var btnCamDevice = document.getElementById('btn-cam-device');
  var btnTier = document.getElementById('btn-tier');
  var menuPop = document.getElementById('menu-pop');
  var selectTier = document.getElementById('select-tier');
  var selectMic = document.getElementById('select-mic');
  var selectCam = document.getElementById('select-cam');
  var chatMessages = document.getElementById('chat-messages');
  var chatInput = document.getElementById('chat-input');
  var btnChatSend = document.getElementById('btn-chat-send');
  /* 无上行媒体时显示在 composer 上方的说明。见 applyChatAvailability。 */
  /* The note above the composer shown when nothing is on the uplink. See
     applyChatAvailability. */
  var chatBlocked = document.getElementById('chat-blocked');
  var grid = document.getElementById('grid');
  var stageView = document.getElementById('stage-view');
  var stage = document.getElementById('stage');
  var strip = document.getElementById('strip');

  /* 右侧常驻栏。聊天不再是浮层，而是侧栏里的一个 tab，所以「聊天开着」这件事由
     chatState.tab 记着，侧栏自己只管显示哪个面板。 */
  /* The persistent column on the right. The chat is no longer an overlay but one tab of
     that column, so "the chat is showing" lives in chatState.tab and the column itself
     only decides which pane to display. */
  var sidebar = document.getElementById('sidebar');
  var sidebarResizer = document.getElementById('sidebar-resizer');
  var tabPeople = document.getElementById('tab-people');
  var tabChat = document.getElementById('tab-chat');
  var panePeople = document.getElementById('pane-people');
  var paneChat = document.getElementById('pane-chat');
  var peopleList = document.getElementById('people-list');
  var peopleCount = document.getElementById('people-count');
  var chatTabDot = document.getElementById('chat-tab-dot');
  var viewSeg = document.querySelector('.view-seg');
  var btnViewGrid = document.getElementById('btn-view-grid');
  var btnViewFocus = document.getElementById('btn-view-focus');
  /* 右上角「已加入时长」的时间文本。锚点和走时逻辑见 join_accept 分支。 */
  /* The time text of the top-bar joined-duration pill. Its anchor and tick live in the
     join_accept branch. */
  var meetingDurationText = document.getElementById('meeting-duration-text');
  var btnSidebarClose = document.getElementById('btn-sidebar-close');
  var btnSidebarOpen = document.getElementById('btn-sidebar-open');
  var sidebarHandleDot = document.getElementById('sidebar-handle-dot');

  /* 第一次 seat_update 前：藏网格/主舞台，显示「正在进入会议…」。
     Before the first seat_update: hide grid/stage and show "entering…". */
  function showEnteringOverlay() {
    grid.hidden = true;
    stageView.hidden = true;
    if (meetingJoining) meetingJoining.hidden = false;
  }

  /*
   * 侧栏默认收起，由视频区右上角的标签打开；宽屏展开为停靠列，窄屏（≤900px）展开为
   * 从右侧滑出的抽屉。sidebarOpen 统一表示「当前是否展开」，收起态添加 collapsed 类。
   *
   * The column starts collapsed and opens from the tab at the tile area's top-right: docked
   * on wide screens, a slide-in drawer at 900px and below. sidebarOpen means "currently
   * expanded" in both layouts; the collapsed state carries the collapsed class.
   */
  var narrowQuery = window.matchMedia('(max-width: 900px)');
  var sidebarOpen = false;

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
    if (!TOKEN_PATTERN.test(value)) return '只允许字母或数字';
    if (value.length < MIN_TOKEN_LEN || value.length > MAX_TOKEN_LEN) {
      return '口令为 4–32 位字母或数字';
    }
    return '';
  }

  /* 口令字符集与长度和服务端建会校验一致：字母或数字，4–32。房间名和用户名仍允许 - 与 _。 */
  /* The password charset and length match the server's create check: letters or
     digits, 4–32. Room and user ids still allow - and _. */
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

  /* 默认隐藏。眼睛只切换这一格的 type，不改提交按钮。 */
  /* Hidden by default. The eye only toggles this field's type. */
  joinTokenEye.addEventListener('click', function () {
    var reveal = joinToken.type === 'password';
    joinToken.type = reveal ? 'text' : 'password';
    joinTokenEye.classList.toggle('is-shown', reveal);
    joinTokenEye.setAttribute('aria-pressed', reveal ? 'true' : 'false');
    joinTokenEye.setAttribute('aria-label', reveal ? '隐藏口令' : '显示口令');
  });

  /* 三位小写字母、连字符、四位数字，例如 kqm-4821。这就是入会用的 userId。 */
  /* Three lowercase letters, a hyphen, and four digits, for example kqm-4821.
     This string is the userId used to join. */
  function randomInviteUserID() {
    var bytes = new Uint8Array(5);
    if (window.crypto && window.crypto.getRandomValues) {
      window.crypto.getRandomValues(bytes);
    } else {
      for (var i = 0; i < bytes.length; i++) bytes[i] = Math.floor(Math.random() * 256);
    }
    var letters = '';
    for (var j = 0; j < 3; j++) letters += String.fromCharCode(97 + (bytes[j] % 26));
    var n = ((bytes[3] << 8) | bytes[4]) % 10000;
    var digits = String(n);
    while (digits.length < 4) digits = '0' + digits;
    return letters + '-' + digits;
  }

  /* ?room=&token= 预填房间和口令，用户名称填一条随机 userId，可以改。没有这两个参数时不动表单。页面不自动入会。 */
  /* ?room=&token= prefills room and password and a random userId, which can
     be edited. Without those params the form is left alone. The page does
     not join by itself. */
  function prefillJoinFromQuery() {
    var params = new URLSearchParams(window.location.search);
    if (!params.has('room') && !params.has('token')) return;
    if (params.has('room')) joinRoom.value = params.get('room') || '';
    if (params.has('token')) joinToken.value = params.get('token') || '';
    joinUser.value = randomInviteUserID();
    revalidate();
  }
  prefillJoinFromQuery();

  function setStatus(text, isInfo) {
    joinStatus.textContent = text;
    joinStatus.classList.toggle('info', !!isInfo);
  }

  /* ---------------- 媒体采集 ---------------- */

  /*
   * 三档分辨率。数值是「长边」，比例按 16:9 推另一边。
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
      /* 整取失败后逐级降试：先只取麦克风，再只取摄像头，最后去掉档位约束整取一次。
         哪一路设备还能取到，就带着哪一路入会。 */
      /* The combined attempt failed, so fall back one level at a time: mic only, then
         camera only, then both without the tier constraint. Whichever side still
         captures is the side the user joins with. */
      try {
        var audioOnly = await navigator.mediaDevices.getUserMedia({ audio: true });
        return { stream: audioOnly, reason: '摄像头不可用，已关闭视频' };
      } catch (e2) {
        /* 麦克风单取失败不代表摄像头也取不到：麦克风常只是被别的程序占用，画面还能上会。 */
        /* A failed mic does not mean the camera fails too: the mic is often merely held
           by another program while the camera still works. */
        try {
          var cameraOnly = await navigator.mediaDevices.getUserMedia({ video: true });
          return { stream: cameraOnly, reason: '麦克风不可用，已关闭麦克风' };
        } catch (e3) {
          /* 最后去掉档位约束再整取一次：某些环境里约束本身会导致拒绝，基础流却可用。 */
          /* Last, retry both without the tier constraint: in some environments the
             constraints themselves cause the rejection while the plain stream works. */
          try {
            var plain = await navigator.mediaDevices.getUserMedia({ audio: true, video: true });
            return { stream: plain, reason: '分辨率约束不被支持，已使用默认清晰度' };
          } catch (e4) {
            return { stream: null, reason: '摄像头与麦克风都不可用，以只听模式入会' };
          }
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
    /* Host-muted 的麦克风不在这条「只改 enabled」的路上：上行当时换成了静音轨，
       再打开要先把原来的轨换回去。底栏保持可点，所以这不是禁用。 */
    /* A Host-muted mic is not this enabled-only path: the uplink was replaced
       with a silent track, and turning it on puts the real track back. The dock
       stays clickable, so this is not a disabled control. */
    if (enabled && session.hostMutedAudio) {
      return restoreHostMutedMic();
    }
    session.micOn = enabled;
    if (session.audioTrack) session.audioTrack.enabled = enabled;
    /* 本地预览跟着静音：听自己说话没有意义，而且会回授。
       The local preview follows the mute: hearing yourself is pointless and howls. */
    if (session.localPreview) session.localPreview.muted = true;
    renderLocalTile();
    renderSidebar();
    /* 顶栏必须跟着更新：aria-pressed 与按钮文字都从 session 推导，漏掉这一步会出现
       「轨道已静音但按钮仍显示麦克风」的分裂状态（实测踩到）。
       The top bar must follow: aria-pressed and the button text are both derived from
       session, and skipping this leaves the track muted while the button still says
       "microphone" — a split state that was measured. */
    renderMediaControls();
    /* 静音状态要广播出去：别人据此把你的窗格从说话高亮里排除。
       Broadcast the mute state: others exclude your tile from the speech highlight with it. */
    sendSelfState();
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
      renderSidebar();
      /* 底栏跟 camOn 走：Host 恢复与自点共用这条路径，不能只靠 click.finally。
         The dock follows camOn: Host restore and a self click share this path, so it
         cannot rely on click.finally alone. */
      renderMediaControls();
      sendSelfState();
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
    /* 新摄像头已经在 sender 里，黑画布可以停。Host-muted 到这里就算自己解开了。 */
    /* The new camera is in the sender, so the black canvas can stop. Host-muted
       is lifted here by the Member themselves. */
    session.hostMutedVideo = false;
    stopBlackVideoTrack();
    session.camOn = true;
    renderLocalTile();
    renderSidebar();
    renderMediaControls();
    sendSelfState();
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

  /* 初始档位怎么选：默认档在，取默认档；只剩一档，取那一档；恰好剩两档且其中一档
     是 480（比如只剩 480 与 1080）时，取 480——报不出 720 的设备先落在稳的一档，
     要不要往上走由用户自己选；其余没有默认档的情形取最高一档。
     How the initial tier is picked: the default when present; the only tier when
     there is just one; 480 when exactly two tiers remain and one of them is 480
     (480 and 1080 only, say) — a device that cannot report 720 starts on the
     safe tier and climbing is the user's choice; every other case without the
     default takes the highest. */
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
    /* 开启：图标整体绿色。关掉：图标整体红色。没有音轨是禁用，不涂红。
       Live: the icon itself is green. Off: the icon itself is red. No audio track is
       disabled and stays uncoloured. */
    btnMic.disabled = !session.audioTrack;
    btnMic.classList.toggle('live', !!session.audioTrack && session.micOn);
    btnMic.classList.toggle('off', !!session.audioTrack && !session.micOn);
    btnMic.setAttribute('aria-pressed', session.micOn ? 'false' : 'true');
    btnMic.title = !session.audioTrack ? '麦克风不可用'
      : (session.micOn ? '关闭麦克风' : '打开麦克风');
    btnMic.querySelector('.meeting-btn-text').textContent = session.micOn ? '麦克风' : '已静音';

    /* 摄像头：没有视频轨就禁用。关掉之后按钮保持可点，用户要能再打开。
       Camera: disabled with no video track. Once off the button stays clickable so the
       user can turn it back on. */
    btnCam.disabled = !session.tiers;
    btnCam.classList.toggle('live', !!session.tiers && session.camOn);
    btnCam.classList.toggle('off', !!session.tiers && !session.camOn);
    btnCam.setAttribute('aria-pressed', session.camOn ? 'false' : 'true');
    btnCam.title = !session.tiers ? '摄像头不可用'
      : (session.camOn ? '关闭摄像头' : '打开摄像头');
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
      acquired.stream.getTracks().forEach(function (t) { t.stop(); });
      acquired = { track: null, stream: null,
                   error: '切换到 ' + tier.id + 'p 失败，已保留原分辨率' };
    }

    if (!acquired.track) {
      var rolledBack = await rollbackTier(previous);
      /* 回滚成功才可以说「已保留原分辨率」。回滚也失败时摄像头已经关掉，必须说清楚，
         否则用户会以为还有画面。文案里的「保留」由这里决定，不由 acquireTierVideo 决定。
         Only a successful rollback may claim the old resolution was kept. A failed one
         has already turned the camera off and must say so, or the user believes there is
         still a picture. Whether "kept" applies is decided here, not in acquireTierVideo. */
      /* 成功时原文保留「已保留原分辨率」。失败时先拿掉这句，再写摄像头已关闭。 */
      /* On success the original sentence keeps 「已保留原分辨率」. On failure that
         claim is removed and the toast says the camera is off. */
      var stripped = acquired.error.replace('已保留原分辨率', '').replace(/，$/, '');
      showToast(rolledBack ? acquired.error : stripped + '，摄像头已关闭');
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
    renderSidebar();
    renderMediaControls();
    sendSelfState();
    return false;
  }

  /* ---------------- 聊天 ---------------- */

  /*
   * 聊天状态。未读的判定全部在 WebRoomChat 里（纯函数、有单测），这里只持有它返回的状态
   * 并据此画界面。把「何时算已读」写在这里会变成一个没人能验证的布尔表达式。
   *
   * Chat state. Every unread decision lives in WebRoomChat (pure, unit-tested); this only holds
   * what it returns and paints accordingly. Inlining "when does this count as read" here
   * would produce a boolean expression nobody can verify.
   */
  var chatState = WebRoomChat.initialState();

  /* 渲染未读的表现：侧栏聊天 tab 上的点、收起标签上的点与页面标题前缀。三者永远同进
     同退，因为它们读的是同一个 chatState.unread。
     Renders unread on the sidebar chat tab, the collapsed tab and the page-title prefix.
     They always move together because all three read the same chatState.unread. */
  function renderChatState() {
    if (!session) return;

    var unread = WebRoomChat.showsDot(chatState);
    chatTabDot.hidden = !unread;
    if (sidebarHandleDot) sidebarHandleDot.hidden = !unread;
    document.title = WebRoomChat.titleFor(chatState, session.roomID || '会议');

    /* 聊天面板不再是浮层，所以用 hidden 切换而不是 transform 滑出：侧栏本来就在布局
       里，「关着不占宽度」那条理由已经不存在了。 */
    /* The chat pane is no longer an overlay, so it is toggled with hidden rather than
       sliding out on a transform: the column is already in the layout and the old reason
       for the transform ("closed, it costs no width") no longer applies. */
    var onChat = chatState.tab === 'chat';
    paneChat.hidden = !onChat;
    panePeople.hidden = onChat;
    tabChat.setAttribute('aria-selected', onChat ? 'true' : 'false');
    tabPeople.setAttribute('aria-selected', onChat ? 'false' : 'true');
  }

  /* 链接段画成的 <a>。点击不导航：把 URL 复制到剪贴板并提示去浏览器打开——在会议页里
     点开跳走会把人带出会议，复制把「去不去、什么时候去」留给用户自己。复制走邀请链接
     同一条 copyText 路径：备用复制必须在本次点击里同步做完，等剪贴板的 Promise 回来时
     用户手势已结束，execCommand 会被拒绝。rel 让右键或中键打开时不把本页的地址与
     window 交给目标站点。
     The <a> a URL segment becomes. The click never navigates: it copies the URL and says
     to open it in a browser — following it from the meeting page would walk the user out
     of the meeting, while copying leaves "whether and when" to the user. The copy rides
     the same copyText path as the invite link: the fallback must finish inside this
     click, because by the time the clipboard Promise settles the user gesture is over and
     execCommand gets refused. rel keeps a right-click or middle-click open from handing
     this page's address and window to the target. */
  function chatLink(url) {
    var link = document.createElement('a');
    /* 固定类名给样式表挂主题色用。没有类名时浏览器拿默认的蓝色下划线，暗色主题下
       这一串链接像是从别的页面粘进来的。
       A fixed class name so the stylesheet can hang the theme colour on it. Without one the
       browser's default blue underline makes the link look pasted in from another page. */
    link.className = 'chat-link';
    link.href = url;
    link.rel = 'noopener noreferrer';
    link.textContent = url;
    link.addEventListener('click', function (event) {
      event.preventDefault();
      copyText(url).then(function () {
        showToast('链接已复制，请在浏览器打开');
      }, function () {
        showToast('复制失败');
      });
    });
    return link;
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
    /* 切段在 WebRoomChat.splitLinks（纯函数、有单测），这里只按段建节点：文本段是文本
       节点，链接段交给 chatLink。两条路的字都经 textContent 落进 DOM，绝不
       innerHTML——对端送来的文本不能当 HTML 解析，这是最直接的 XSS 面；切段保证
       链接段以 http:// 或 https:// 开头，href 因此不会是 javascript: 这类伪协议。
       段拼回来与原文逐字一致，界面上的字一个不多、一个不少，换行也照旧。
       Splitting lives in WebRoomChat.splitLinks (pure, unit-tested); this only builds a node
       per segment: a text node for text, chatLink for a URL. Both paths put the
       characters into the DOM through textContent, never innerHTML — text from a peer
       must not be parsed as HTML, the most direct XSS surface; and a URL segment is
       guaranteed to start with http:// or https://, so href can never carry a javascript:
       pseudo-protocol. The segments join back to the exact text, so not one character on
       screen changes and newlines stay as they were. */
    var segments = WebRoomChat.splitLinks(text);
    for (var i = 0; i < segments.length; i += 1) {
      var seg = segments[i];
      if (seg.url) {
        body.appendChild(chatLink(seg.text));
      } else {
        body.appendChild(document.createTextNode(seg.text));
      }
    }
    item.appendChild(body);

    chatMessages.appendChild(item);
    /* 只在用户已经在看面板时滚到底。面板关着时滚动没有意义，而且会在打开时把位置
       弄到一个意料之外的地方。
       Scroll to the bottom only while the user is already looking at the panel. Scrolling
       while it is closed means nothing and would land the view somewhere unexpected on open. */
    if (chatState.tab === 'chat') chatMessages.scrollTop = chatMessages.scrollHeight;
  }

  /*
   * 聊天能不能发出去。
   *
   * 判据是**首次推流**，不是"此刻有没有 track"。服务端的 ring 在首个 RTP 包到达时创建，
   * 之后一直存在：入会时拿到过 track 就已经建好了 ring，用户随后关摄像头（videoTrack 置
   * null，走 track.stop()）或静音都不会销毁它，聊天照常能发。
   *
   * 反过来说，入会时一条 track 都没有，上行 m-line 虽然存在（sendonly，无 track 合法）
   * 却永远不产生 RTP 包，ring 永远不创建，此后每条聊天都在
   * WebRtcRoomPeer::OnSctpAssociationMessageReceived 里被丢弃 —— 只留一行 WarnL。
   * 用户看得到别人的消息，自己的发不出去，且毫无提示。
   *
   * 所以标记记在 session.chatBlocked 上，入会时定一次，不在每次发送时重算：
   * 重算会把"关了摄像头"误判成"发不了聊天"。
   *
   * 上面的闩定是第一个判据，通道状态是第二个：通道没开（还在握手，或开过又断）消息
   * 同样发不出去，入口随之禁用并写明原因。开闭由 onopen/onclose/onerror 落进
   * session.chatChannelOpen（见 setChatChannelOpen），这里只读不重算，刷新由通道事件做。
   *
   * 没有会话时按默认可发送回答：控件随退会复位回可用，真正拦住发送的是 sendChat 里
   * !session 那一道门。
   *
   * Whether chat can be delivered.
   *
   * The test is whether the member ever published, not whether a track exists right now. The
   * server creates the ring when the first RTP packet arrives and keeps it, so a track at join
   * time is enough: turning the camera off afterwards (videoTrack set to null via
   * track.stop()) or muting does not destroy the ring, and chat keeps working.
   *
   * Conversely, joining with no track at all leaves the uplink m-lines in place (sendonly
   * without a track is legal) but they never emit an RTP packet, the ring is never created, and
   * every message is dropped in WebRtcRoomPeer::OnSctpAssociationMessageReceived with just
   * a WarnL line. The user sees everyone else's messages, cannot send their own, and is told
   * nothing.
   *
   * The flag is therefore latched once at join (session.chatBlocked) rather than recomputed per
   * send: recomputing would mistake "camera off" for "cannot chat".
   *
   * The latch above is the first test; the channel state is the second: with the channel not
   * open (still handshaking, or open and then dropped) chat cannot go out either, and the
   * entry disables with the reason shown. onopen/onclose/onerror land that state in
   * session.chatChannelOpen (see setChatChannelOpen); this only reads it, the channel events
   * do the refreshing.
   *
   * Without a session the answer is the default, sendable: the controls reset to usable on
   * departure, and the !session guard in sendChat is what actually stops a send.
   */
  function canSendChat() {
    if (!session) return true;
    return !session.chatBlocked && !!session.chatChannelOpen;
  }

  /*
   * 通道开闭落进 session 并刷新聊天可用性。onopen、onclose、onerror 三个回调只差一个
   * 布尔值，共用这一份逻辑；比对通道本身，是挡住上一场会话的通道在关掉时把新会话刚
   * 恢复的入口又按下去。
   *
   * The channel's open or closed lands in the session and refreshes chat availability. The
   * onopen, onclose and onerror callbacks differ only in the boolean, so they share this one
   * path; comparing the channel itself keeps a closing channel from the previous meeting from
   * pushing the new session's entry back down right after it recovered.
   */
  function setChatChannelOpen(channel, open) {
    if (!session || session.chatChannel !== channel) return;
    session.chatChannelOpen = open;
    applyChatAvailability();
  }

  /* 把「发不出聊天」变成看得见的状态：输入框与发送按钮禁用，上方写一句。没有麦和摄像头
     时是「您无法发送消息，但可正常接收消息。」；通道没开是另一句。前者优先。可发送时清掉。
     Turn "cannot chat" into a visible state: the input and send button are disabled and one
     sentence sits above them. No mic and no camera says you cannot send but can still
     receive. A closed channel has its own sentence. The first wins. When sending is
     possible the note is cleared and the controls return. */
  function applyChatAvailability() {
    var allowed = canSendChat();
    chatInput.disabled = !allowed;
    btnChatSend.disabled = !allowed;
    if (allowed) {
      chatBlocked.textContent = '';
      chatBlocked.hidden = true;
      return;
    }
    chatBlocked.hidden = false;
    /* 走到这里 session 必然还在：canSendChat 对空 session 放行，那种情况上面已提前返回。 */
    /* session is necessarily alive here: canSendChat passes an empty session through, and
       that case returned above. */
    chatBlocked.textContent = session.chatBlocked
      ? '您无法发送消息，但可正常接收消息。'
      : '聊天通道尚未建立或已断开，输入与发送已禁用。';
  }

  function sendChat() {
    if (!session) return;

    /* 无上行媒体或通道未开时消息发不出去。输入框已禁用，这里再判一次是因为 Enter 键的
       keydown 也可能在禁用状态下被合成事件触发。没有麦和摄像头时只写一句失败；通道没开
       仍点名通道，两种失败用户能做的事不一样。
       With nothing on the uplink, or the channel not open, the message cannot be delivered.
       The box is already disabled; this guards again because a synthetic keydown can still
       fire. No mic and no camera is one short failure; a closed channel still names the
       channel. The two failures leave the user different things to do. */
    if (!canSendChat()) {
      showToast(session.chatBlocked ? '消息发送失败'
                                    : '聊天通道尚未就绪，消息未发送');
      return;
    }

    var payload = WebRoomChat.outgoing(chatInput.value);
    if (!payload) {
      /* 空白不发送，也不报错：按 Enter 在空输入框里是很自然的动作。超长则要说一声，
         否则用户会以为发出去了。
         Blank is not sent and not an error: pressing Enter in an empty box is natural.
         Oversized gets a word, or the user believes it went out. */
      if (chatInput.value.trim() !== '') {
        showToast('消息过长（上限 ' + WebRoomChat.MAX_TEXT_LENGTH + ' 字），未发送');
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

  /*
   * 切到某个面板。聊天搬进侧栏之后，「聊天是不是开着」就是「侧栏选中哪个面板」，
   * 所以这里只有一种动作：切到某个面板。页签在展开的侧栏里，先由视频区右上角的标签
   * 把收起状态的侧栏展开。
   *
   * Switch to a pane. Once the chat moved into the column, "is the chat showing" is
   * "which pane is the column showing", so there is only one action here: switch panes.
   * The tabs live inside the expanded column, opened from the top-right tab when collapsed.
   */
  function selectSidebarTab(tab) {
    chatState = WebRoomChat.selectTab(chatState, tab);
    renderChatState();
    if (tab === 'chat') chatInput.focus();
  }

  function isNarrow() {
    return narrowQuery.matches;
  }

  /* 把 sidebarOpen 写成侧栏的类：收起态 collapsed 在宽屏隐藏整列，open 在窄屏把抽屉
     滑入；打开标签只在收起时可见。 */
  /* Write sidebarOpen onto the column's classes: collapsed hides the docked column on wide
     screens, open slides the drawer in on narrow ones; the tab shows only while collapsed. */
  function applySidebarState() {
    sidebar.classList.toggle('collapsed', !sidebarOpen);
    sidebar.classList.toggle('open', sidebarOpen);
    if (btnSidebarOpen) btnSidebarOpen.hidden = sidebarOpen;
  }

  function openSidebar() {
    sidebarOpen = true;
    applySidebarState();
    /* 窗格区宽度变了，列数要重排。 */
    /* The tile area width changed, so the column count must be recomputed. */
    if (session && session.seatsReady) renderLayout();
  }

  /*
   * 收起侧栏。**同时把选中态退回参会者页**：侧栏收起的时候聊天页不在屏幕上，
   * 留着「聊天开着」会让新消息被当成已读，而用户其实根本没看见。
   *
   * Collapse the column. The selected pane goes back to participants at the same time:
   * with the column collapsed the chat pane is not on screen, and leaving "the chat is
   * showing" would make new messages count as read while the user cannot see them.
   */
  function closeSidebar() {
    sidebarOpen = false;
    applySidebarState();
    if (chatState.tab === 'chat') selectSidebarTab('people');
    if (session && session.seatsReady) renderLayout();
  }

  /* 共享网页内放大会隐藏整列侧栏：进入前记下侧栏展开状态与选中的页签，并把聊天页签
     退回参会者，免得看不见的聊天被当成已读吞掉未读；退出时原样恢复，聊天重新可见后
     未读按正常的打开规则消费。 */
  /* In-page share zoom hides the whole column: remember its expanded state and selected
     pane first and move the chat tab back to participants so a hidden chat cannot swallow
     unread messages. Leaving zoom restores both; a chat that becomes visible again consumes
     unread under the normal open rule. */
  function enterShareZoom() {
    if (!session || session.shareZoom || !effectiveShareOwner()) return;
    session.shareZoomReturn = { open: sidebarOpen, tab: chatState.tab };
    if (chatState.tab === 'chat') selectSidebarTab('people');
    session.shareZoom = true;
  }

  function exitShareZoom() {
    if (!session || !session.shareZoom) return;
    session.shareZoom = false;
    var saved = session.shareZoomReturn || null;
    session.shareZoomReturn = null;
    meetingScreen.classList.remove('share-zoom');
    if (!saved) return;
    if (sidebarOpen !== !!saved.open) {
      sidebarOpen = !!saved.open;
      applySidebarState();
    }
    if (saved.open && saved.tab === 'chat' && chatState.tab === 'people') {
      chatState = WebRoomChat.selectTab(chatState, 'chat');
      renderChatState();
    }
  }

  /* 收到一条 datachannel 文本。解析与筛选在 WebRoomChat.parseIncoming（纯函数、有单测），
     这里只负责进列表与未读状态。
     One datachannel text arrives. Parsing and filtering live in WebRoomChat.parseIncoming (pure,
     unit-tested); this only appends and updates unread. */
  function receiveChat(raw) {
    var message = WebRoomChat.parseIncoming(raw);
    /* 丢弃要在状态机之前：一条坏消息不该点亮红点，否则用户点开面板只看到空气。
       Drop before touching the state machine: a bad frame must not light the dot, or the user
       opens the panel to find nothing. */
    if (!message) return;

    chatState = WebRoomChat.receive(chatState);
    appendMessage(message.from, message.text, false);
    renderChatState();
  }

  /* ---------------- 说话检测 ---------------- */

  /*
   * 说话高亮。判定全在 WebRoomSpeech 里（滞回、静默超时、主舞台抢占与锁定），这里只做三件
   * 事：从每路远端音频流算 RMS、按固定节奏喂给状态机、把结果画成描边。
   *
   * Speaking highlights. Every decision lives in WebRoomSpeech (hysteresis, silence timeout, stage
   * takeover and lockout); this only computes RMS from each remote audio stream, feeds the
   * machine on a fixed cadence, and paints the result as outlines.
   */
  var speechState = WebRoomSpeech.initial();

  /*
   * 每个远端音频流的分析节点，键是 seat_id。AudioContext 一个会议只有一个：多开会浪费
   * 硬件资源，且 Chrome 对同时存在的 context 数量有上限。
   *
   * An analysis node per remote audio stream, keyed by seat_id. One AudioContext for the whole
   * meeting: several waste hardware and Chrome caps how many may exist at once.
   */
  var audioContext = null;

  /*
   * 分析节奏。50ms（20Hz）是折中：更密只是更费 CPU，更疏会让「200ms 内响应」变得勉强。
   * FFT 取 256：只需要一个总体 RMS，不需要频率分辨率，而 fftSize 越小每帧越便宜。
   *
   * 20Hz. Denser only costs CPU; sparser makes the sub-200ms response marginal. fftSize 256:
   * only an overall RMS is needed, no frequency resolution, and a smaller fftSize is cheaper per
   * frame.
   */
  var SPEECH_TICK_MS = 50;

  /* 懒建 AudioContext。无视频、只听、或浏览器不给 WebAudio 时返回 null，调用方据此跳过。
     不在这里 new AudioContext() 是因为它在某些浏览器里需要用户手势，提前建会得到一个
     suspended 的 context 且不报错。
     Lazily created. Returns null with listen-only mode or no WebAudio, and the caller skips
     accordingly. Not created eagerly because some browsers require a user gesture, which would
     yield a suspended context without an error. */
  function ensureAudioContext() {
    if (audioContext) return audioContext;
    var Ctor = window.AudioContext || window.webkitAudioContext;
    if (!Ctor) return null;
    try {
      audioContext = new Ctor();
    } catch (err) {
      return null;
    }
    return audioContext;
  }

  /*
   * 为某个座位的远端音频流挂一个分析器。
   *
   * 音频元素被隐藏但仍在播放：不使用 audio 元素播远端声音的话，用户什么都听不到。
   * 分析用的 AnalyserNode 接在同一个 source 上，不额外接 destination——接上会把自己
   * 听到的声音再放一遍，产生回声。
   *
   * Attaches an analyser to a Seat's remote audio stream.
   *
   * The audio element is hidden but still plays: without it the user hears nothing. The
   * AnalyserNode hangs off the same source and does not connect to destination — connecting it
   * would play the sound back a second time and echo.
   */
  function attachSpeechAnalyser(seatID, stream) {
    var context = ensureAudioContext();
    if (!context || !stream) return;
    var track = stream.getAudioTracks()[0];
    if (!track || track.readyState === 'ended') return;

    var entry = session.speech && session.speech[seatID];
    if (entry && entry.track === track) return;
    if (entry) detachSpeechAnalyser(seatID);

    try {
      var source = context.createMediaStreamSource(stream);
      var analyser = context.createAnalyser();
      analyser.fftSize = 256;
      analyser.smoothingTimeConstant = 0.3;
      source.connect(analyser);
      /* 不 connect 到 destination：见上，会回声。 */
      /* Not connected to destination: see above, it echoes. */
      if (!session.speech) session.speech = Object.create(null);
      session.speech[seatID] = {
        source: source,
        analyser: analyser,
        track: track,
        buffer: new Float32Array(analyser.fftSize),
      };
    } catch (err) {
      /* 某些实现（例如流里的音频轨已结束）会让 createMediaStreamSource 抛。描边缺失
         不该影响会议，静默跳过。 */
      /* Some implementations throw from createMediaStreamSource (an ended audio track, for
         one). A missing outline must not affect the meeting, so skip quietly. */
    }
  }

  function detachSpeechAnalyser(seatID) {
    if (!session || !session.speech) return;
    var entry = session.speech[seatID];
    if (!entry) return;
    try {
      if (entry.source) entry.source.disconnect();
      if (entry.analyser) entry.analyser.disconnect();
    } catch (err) { /* 已断开 */ }
    delete session.speech[seatID];
  }

  /*
   * 一帧 RMS。时域数据的均方根就是音量，不需要 FFT 后的频域数据。
   * time-domain RMS is the volume; the frequency-domain data is not needed.
   */
  function rmsOf(entry) {
    entry.analyser.getFloatTimeDomainData(entry.buffer);
    var sum = 0;
    for (var i = 0; i < entry.buffer.length; i++) {
      sum += entry.buffer[i] * entry.buffer[i];
    }
    return Math.sqrt(sum / entry.buffer.length);
  }

  /*
   * 采样一次并重画描边。
   *
   * 参与者的筛选在这里做，因为两件事只有调用方知道：谁被静音了（session 里的状态），
   * 以及本人是哪一位。状态机自己也检查 muted，但那是第二道防线。
   *
   * Samples once and repaints the outlines. The participant filter is applied here because two
   * facts only the caller knows: who is muted (session state) and which one is you. The machine
   * checks muted too, as a second line of defence.
   */
  function tickSpeech() {
    if (!session || !session.pc) return;
    var levels = [];

    if (session.speech) {
      Object.keys(session.speech).forEach(function (seatID) {
        var entry = session.speech[seatID];
        if (!entry || !entry.track || entry.track.readyState === 'ended') {
          /* 轨没了就拆掉：留着会让一个走了的人永远占着一个分析器，而且 RMS 恒为 0
             但对象还在，看起来像「设备静音」。 */
          /* A dead track is detached: keeping it leaves a departed person holding an analyser,
             and RMS would be a constant 0 while the object persists, looking like a muted
             device. */
          detachSpeechAnalyser(seatID);
          return;
        }
        /* 静音者的 RMS 不采：对方静音时设备可能仍在送环境噪声。 */
        /* A muted participant's RMS is not sampled: the device may still send room noise. */
        var occupant = session.occupants[seatID];
        var muted = false;
        if (occupant && session.mutedUsers) muted = !!session.mutedUsers[occupant];
        levels.push({ id: seatID, rms: rmsOf(entry), muted: muted });
      });
    }

    /* 本人不参与：自己说话时自己的窗格不该亮，那只会分散注意力，而且本地预览本来就有
       自己的反馈。本地窗格用 'local' 作 id，这里不把它放进 levels 即可。
       Yourself takes no part: your own tile lighting up only distracts, and the local preview
       already gives feedback. The local tile's id is 'local', and simply not adding it to
       levels is enough. */
    speechState = WebRoomSpeech.update(speechState, levels, performance.now());
    paintSpeaking();
  }

  /*
   * 把说话状态画到描边上。
   *
   * 主舞台上的窗格用更强的高亮（它本来就在大窗里），网格与胶片条里的用细描边。同一个
   * `is-speaking` 类，强度交给 CSS 按容器区分——在 JS 里分两套类名会让「谁在说话」出现
   * 两份真相。
   *
   * Paints speech state onto outlines. The stage tile gets a stronger ring (it is already the
   * big tile) while grid and strip tiles get a thin one. One `is-speaking` class, with strength
   * left to CSS per container — two class names in JS would make "who is speaking" a duplicate
   * source of truth.
   */
  function paintSpeaking() {
    if (!session) return;
    var speaking = WebRoomSpeech.speakingIDs(speechState);
    var byID = Object.create(null);
    speaking.forEach(function (id) { byID[id] = true; });

    Object.keys(session.tiles).forEach(function (seatID) {
      session.tiles[seatID].element.classList.toggle('is-speaking', !!byID[seatID]);
    });
  }

  function startSpeechLoop() {
    if (!session || session.speechTimer) return;
    session.speechTimer = setInterval(tickSpeech, SPEECH_TICK_MS);
  }

  function stopSpeechLoop() {
    if (session && session.speechTimer) {
      clearInterval(session.speechTimer);
      session.speechTimer = null;
    }
    speechState = WebRoomSpeech.initial();
  }

  /* ---------------- 静音状态自报 ---------------- */

  /*
   * 收到别人的状态自报。这张表只用来判断「谁静音了所以不参与说话高亮」，不用它决定
   * 任何远端画面或声音——那些是 seat_update 与 track 的事。
   *
   * A received state report from someone else. This table only answers "who is muted and
   * therefore takes no part in the speech highlight"; it decides nothing about remote pictures
   * or sound, which belong to seat_update and the tracks.
   */
  function receiveState(raw) {
    if (!session) return;
    var state = WebRoomChat.parseState(raw);
    if (!state) return;
    if (!session.mutedUsers) session.mutedUsers = Object.create(null);
    if (!session.videoMuted) session.videoMuted = Object.create(null);
    session.mutedUsers[state.from] = state.audioMuted;
    /* 摄像头列读的是同一帧里的 video_muted。只记麦克风会让名单里的摄像头永远开着。 */
    /* The camera column reads video_muted from the same frame. Keeping only the
       microphone leaves the camera looking on. */
    session.videoMuted[state.from] = state.videoMuted;
    renderSidebar();
    /* 远端轨的「禁/恢复」档位读同一帧：晚于名单刷新就没道理。 */
    /* The remote rails' "mute/restore" labels read the same frame: lagging the
       list would be incoherent. */
    syncRailLabels();
    /* video_muted 也驱动远端 Tile 的占位：Host-muted 上行仍可能挂着黑画布轨，
       不重画就会把黑帧当成「有画面」显示出来。 */
    /* video_muted also drives the remote Tile placeholder: a Host-muted uplink may
       still carry a black canvas track, and skipping a repaint would show that black
       frame as "there is a picture". */
    paintTilesForUser(state.from);
  }

  /* 按 user_id 重画其占用的远端 Tile。state 帧到了只知道人，不知道 seat。 */
  /* Repaint the remote Tile(s) occupied by a user_id. A state frame names the person,
     not the Seat. */
  function paintTilesForUser(userID) {
    if (!session || !userID || !session.tiles) return;
    Object.keys(session.tiles).forEach(function (seatID) {
      if (session.occupants[seatID] !== userID) return;
      var tile = session.tiles[seatID];
      paintTile(tile, tile.element.dataset.resolved === 'true');
    });
  }

  /*
   * 把自己的静音状态广播出去。
   *
   * 通道没开时静默跳过：状态是「补充信息」，丢了不会让人听不见，而弹一条提示会打扰
   * 用户按下静音这个动作。聊天发送失败要提示，因为那条消息会真的丢失。
   *
   * Broadcasts your own mute state. A closed channel is skipped silently: state is supplementary
   * and losing it costs nothing audible, while a notice would interrupt the very action of
   * muting. A failed chat message is announced because that text is genuinely lost.
   */
  function sendSelfState() {
    if (!session) return;
    var audioMuted = !session.micOn;
    var videoMuted = !session.camOn;
    session.lastSelfState = WebRoomChat.outgoingState(audioMuted, videoMuted);
    /* 信令进程读不到 DataChannel 的 state。同一份麦/镜标志再走一条 WebSocket，
       录制门闩才有「最近一次自报」可读。不新增 DataChannel kind。 */
    /* The signaling process never sees the DataChannel state frame. The same
       mic/camera flags go out on a WebSocket too, so the record gate has a
       recent report. No new DataChannel kind. */
    if (session.joined && session.ws && session.ws.readyState === WebSocket.OPEN) {
      sendFrame({
        method: 'publish_state',
        audio_muted: audioMuted,
        video_muted: videoMuted,
      });
    }
    if (!session.chatChannel || session.chatChannel.readyState !== 'open') return;
    try {
      session.chatChannel.send(JSON.stringify(session.lastSelfState));
    } catch (err) { /* 通道在发送瞬间关闭，无补救动作 */ }
  }

  /* ---------------- 连接质量 ---------------- */

  /*
   * 质量点的刷新节奏。5 秒一次：丢包率是缓变量，更密只是更费 CPU 且读数更抖；更疏则
   * 网络刚变差时红点迟迟不变。
   *
   * The dot's refresh cadence. Once per 5 seconds: packet loss changes slowly, denser sampling
   * only costs CPU and jitters the reading, sparser leaves a red dot stale after the network
   * degrades.
   */
  var QUALITY_TICK_MS = 5000;

  /*
   * 取一次全部统计并为每个窗格更新质量点。
   *
   * 远端窗格只看**入站**报告，按 mid 精确匹配（见 WebRoomQuality.inboundFor）：顺序随
   * Layout 变，mid 稳定。流还没到时该 mid 没有报告，质量保持 unknown —— 这正是票面
   * 要求的「未知而不是差」。
   *
   * 自己这一路（票 04）例外：自己没有自己的入站（自己的流是上行），改用 webroom 经 RTCP
   * RR 报回来的 remote-inbound 判，方向相反、含义同向，判据在 quality.js 头注释。
   *
   * Takes one stats snapshot and updates every tile's dot.
   *
   * Remote tiles read **inbound** reports only, matched by mid (see WebRoomQuality.inboundFor):
   * order follows the Layout while mid is stable. Before a stream arrives its mid has no
   * report and the quality stays unknown — exactly the "unknown rather than poor" the
   * ticket requires.
   *
   * The local stream (ticket 04) is the exception: you have no inbound of your own (your
   * stream is the uplink), so it is graded from the remote-inbound the webroom reports back via
   * RTCP RR — reversed direction, same meaning; the criteria live in the quality.js header.
   */
  /* getStats() 的 RTCStatsReport 转数组。三处共用（pc 全集 + 两个 sender 域），各写
     一份 forEach 只是重复。 */
  /* An RTCStatsReport to a plain array. Shared by three callers (the whole-PC set and
     the two sender scopes); a forEach each would be the same shape three times. */
  function statsToArray(result) {
    var out = [];
    result.forEach(function (report) { out.push(report); });
    return out;
  }

  async function tickQuality() {
    if (!session || !session.pc) return;
    var reports;
    try {
      reports = statsToArray(await session.pc.getStats());
    } catch (err) {
      return;
    }
    /* 请求期间可能已经退会：session 被置空后继续写窗格会抛。 */
    /* The meeting may have been left during the await; writing tiles with a null session
       would throw. */
    if (!session || !session.seatMids) return;

    Object.keys(session.tiles).forEach(function (seatID) {
      var mids = session.seatMids.bySeat[seatID];
      if (!mids) return;
      var tile = session.tiles[seatID];

      /* 视频优先：用户看着的画面就是视频流，音频丢包对「画面是否流畅」帮助不大。没有
         视频报告时退回音频报告，而不是直接判 unknown —— 有的设备只推音频。 */
      /* Video first: the picture the user watches is the video stream, and audio loss says
         little about smoothness. With no video report it falls back to audio rather than
         declaring unknown — some devices publish audio only. */
      var report = mids.video_mid ? WebRoomQuality.inboundFor(reports, mids.video_mid) : null;
      if (!report) report = mids.audio_mid ? WebRoomQuality.inboundFor(reports, mids.audio_mid) : null;

      var level = WebRoomQuality.fromInbound(report);
      paintQuality(tile, level);
    });

    /* 自己这一路（票 07 返工）：首选 sender 域统计——RTCRtpSender.getStats() 只含这个
       sender 的 outbound 与它配好的 remote-inbound，不靠 mid 两跳匹配，缺 mid/localId
       字段的引擎不再永远 unknown。视频优先音频兜底，与远端窗格同一取舍；sender.getStats
       不可用或两域都无报告时，回落 pc 全集的 mid 匹配路径。 */
    /* The local stream (ticket 07 rework): the sender scope first — RTCRtpSender.getStats()
       carries just this sender's outbound and its pre-linked remote-inbound, no mid two-hop
       matching, so engines that lack mid/localId fields stop grading unknown forever.
       Video first, audio as the fallback, the same trade-off as the remote tiles; when
       sender.getStats is missing or both scopes come up empty, fall back to the whole-PC
       mid match. */
    var selfReport = null;
    var selfSession = session;
    try {
      if (session.videoSender && session.videoSender.getStats) {
        selfReport = WebRoomQuality.remoteInboundOfSender(statsToArray(await session.videoSender.getStats()));
      }
    } catch (err) { selfReport = null; }
    /* 麦的兜底单包一层 try：视频域抛异常不能把它一并吞掉——「视频优先音频兜底」的合同
       是逐路的。 */
    /* The audio fallback gets a try of its own: a throwing video scope must not swallow
       it too — the "video first, audio as the fallback" contract is per stream. */
    try {
      if (!selfReport && session.audioSender && session.audioSender.getStats) {
        selfReport = WebRoomQuality.remoteInboundOfSender(statsToArray(await session.audioSender.getStats()));
      }
    } catch (err) { selfReport = null; }
    /* await 期间退会或换会（入会重赋 session）：旧 sender 的报告写进新会话会错档一拍。
       置空也一并拦下——身份变了这一 tick 就不写。 */
    /* Left or rejoined during the await (a join reassigns session): a report from the
       old senders written into the new session misgrades it for a tick. The null-out is
       stopped the same way — a changed identity skips this tick. */
    if (session !== selfSession) return;
    if (!selfReport && session.layout && session.layout.mids) {
      var selfVideoMid = '';
      var selfAudioMid = '';
      session.layout.mids.forEach(function (m) {
        if (!m || m.kind !== KIND_UPLINK) return;
        if (m.type === 'video') selfVideoMid = m.mid;
        else if (m.type === 'audio') selfAudioMid = m.mid;
      });
      selfReport = selfVideoMid ? WebRoomQuality.remoteInboundFor(reports, selfVideoMid) : null;
      if (!selfReport) selfReport = selfAudioMid ? WebRoomQuality.remoteInboundFor(reports, selfAudioMid) : null;
    }
    session.selfQualityLevel = WebRoomQuality.fromRemoteInbound(selfReport);

    /* 侧栏里的质量列跟着一起更新。侧栏只在布局重排时重画，而质量每 5 秒变一次，
       所以这里必须自己叫一次——否则名单里的档位会一直停在布局重排那一刻的值。
       The column's quality column is updated here too. The column is only repainted on a
       layout change while the quality moves every five seconds, so it has to ask for a
       repaint itself — otherwise the listed level stays frozen at whatever it was when the
       layout last changed. */
    renderSidebar();
  }

  /*
   * 画一枚质量点。
   *
   * 三档 + unknown 各一个类名，颜色交给 CSS。title 与 aria-label 都设：一个只有颜色的
   * 圆点对色觉障碍与读屏用户等于没有信息。
   *
   * Paints one quality dot. Each of the three levels plus unknown has a class name, with colour
   * left to CSS. Both title and aria-label are set: a coloured circle alone carries no
   * information for colour-blind or screen-reader users.
   */
  function paintQuality(tile, level) {
    if (!tile.quality) return;
    tile.quality.className = 'tile-quality ' + level;
    /* 档位记在窗格对象上，别让渲染层再从 className 里反解一遍——类名是给人看的样式，
       不是给程序读的字段。
       The level is kept on the tile object so the renderer never has to parse it back out
       of the class name: a class name is a styling detail for people, not a field for
       code. */
    tile.qualityLevel = level;
    var label = WebRoomQuality.labelFor(level);
    tile.quality.title = label;
    tile.quality.setAttribute('aria-label', label);
  }

  function startQualityLoop() {
    if (!session || session.qualityTimer) return;
    session.qualityTimer = setInterval(tickQuality, QUALITY_TICK_MS);
    /* 立刻取一次：等 5 秒再显示第一枚点，用户会以为控件坏了。 */
    /* Take one at once: waiting 5 seconds for the first dot reads as a broken control. */
    tickQuality();
  }

  function stopQualityLoop() {
    if (session && session.qualityTimer) {
      clearInterval(session.qualityTimer);
      session.qualityTimer = null;
    }
  }

  /* ---------------- 设备选择 ---------------- */

  /*
   * 记住上次的选择。用 localStorage：它按 origin 隔离，正好是「同一个会议页面」的范围，
   * 且不随会话结束消失。
   *
   * Remember the last choice in localStorage: isolated per origin, exactly the scope of "this
   * meeting page", and it survives the session.
   */
  var DEVICE_STORE_KEY = 'webroom.devices';

  function readRememberedDevices() {
    try {
      var raw = window.localStorage.getItem(DEVICE_STORE_KEY);
      if (!raw) return { audio: null, video: null };
      var parsed = JSON.parse(raw);
      return {
        audio: parsed && typeof parsed.audio === 'string' ? parsed.audio : null,
        video: parsed && typeof parsed.video === 'string' ? parsed.video : null,
      };
    } catch (err) {
      /* localStorage 在隐私模式下可能抛。记不住选择不是错误，用默认即可。 */
      /* localStorage can throw in private mode. Failing to remember is not an error; the
         default will do. */
      return { audio: null, video: null };
    }
  }

  function rememberDevice(kind, deviceId) {
    try {
      var current = readRememberedDevices();
      current[kind] = deviceId || null;
      window.localStorage.setItem(DEVICE_STORE_KEY, JSON.stringify(current));
    } catch (err) { /* 同上 */ }
  }

  /*
   * 刷新两个设备下拉框。
   *
   * 每个下拉的第一项是「系统默认」，其 value 为空串。它不是一个设备，而是「不指定」——
   * 用户选了它等于把选择权交回系统。
   *
   * Refreshes both device dropdowns. The first entry of each is "system default" with an empty
   * value: not a device but "unspecified", handing the choice back to the system.
   */
  async function refreshDeviceList() {
    if (!session || !navigator.mediaDevices || !navigator.mediaDevices.enumerateDevices) return;

    var listed;
    try {
      listed = await navigator.mediaDevices.enumerateDevices();
    } catch (err) {
      return;
    }
    if (!session) return;

    var remembered = readRememberedDevices();

    fillDeviceSelect(selectMic, WebRoomDevices.ofKind(listed, 'audioinput'),
      remembered.audio, '麦克风');
    fillDeviceSelect(selectCam, WebRoomDevices.ofKind(listed, 'videoinput'),
      remembered.video, '摄像头');

    /* 没有音频轨就藏起麦克风设备：权限被拒时列表里往往还有设备，不能只看列表。
       自己静音时轨还在，按钮仍在。摄像头设备在入会时就没有视频轨，或列表里已经
       没有摄像头时藏起。自己关掉摄像头后按钮还留着。 */
    /* Hide the mic device when there is no audio track: a denied permission
       often still lists devices, so the list alone is not enough. Muting keeps
       the track, so the button stays. Hide the camera device when join had no
       video track, or when the list has no cameras. Turning the camera off
       later leaves the button. */
    var micField = selectMic.closest('.meeting-field');
    var camField = selectCam.closest('.meeting-field');
    if (micField) micField.hidden = !session.audioTrack;
    if (camField) {
      camField.hidden = !!session.joinedWithoutVideo ||
        WebRoomDevices.ofKind(listed, 'videoinput').length === 0;
    }
  }

  function fillDeviceSelect(select, devices, rememberedID, kindLabel) {
    var decision = WebRoomDevices.resolve(rememberedID, devices);

    select.textContent = '';

    var fallbackOption = document.createElement('option');
    fallbackOption.value = '';
    fallbackOption.textContent = '系统默认';
    select.appendChild(fallbackOption);

    devices.forEach(function (device, index) {
      var option = document.createElement('option');
      option.value = device.deviceId;
      /* label 为空时给一个可辨的序号：未授权时浏览器会把 label 也留空，而此时
         enumerateDevices 的条目仍然可用。 */
      /* A numbered label when label is empty: before permission browsers leave it blank while
         the entry is still usable. */
      option.textContent = device.label || (kindLabel + ' ' + (index + 1));
      select.appendChild(option);
    });

    if (decision.state === 'kept') select.value = decision.deviceId;
    else select.value = '';

    /* 记住的设备不在了：这里就提示并更新记忆，不等 getUserMedia 失败。等到那时已经
       分不清是「设备没了」还是「被别的程序占着」。 */
    /* The remembered device is gone: say so and update the memory here rather than waiting for
       getUserMedia to fail, at which point "gone" and "held by another program" are
       indistinguishable. */
    if (WebRoomDevices.needsNotice(decision)) {
      showToast(WebRoomDevices.noticeFor(decision, kindLabel));
      rememberDevice(kindLabel === '麦克风' ? 'audio' : 'video', null);
    }
  }

  /*
   * 切换麦克风。走重新取流 + replaceTrack，不产生 SDP。
   *
   * 只取 audio：视频设备没变，重取视频会顺带把摄像头重新打开一次，而用户可能正是为了
   * 省电才关着它。
   *
   * Switches the microphone through re-acquire + replaceTrack, producing no SDP.
   *
   * Audio only: the video device has not changed, and re-acquiring video would reopen the
   * camera as a side effect — which the user may have deliberately turned off to save power.
   */
  async function switchMic(deviceId) {
    if (!session) return;
    if (!session.audioSender) {
      showToast('当前没有可切换的麦克风');
      return;
    }

    var constraints = WebRoomDevices.constraintsFor('audio', deviceId, null);
    var stream;
    try {
      stream = await navigator.mediaDevices.getUserMedia({ audio: constraints });
    } catch (err) {
      /* 失败要说清是哪颗设备。静默改回旧设备会让用户以为切成功了。 */
      /* Say which device failed. Silently reverting leaves the user believing the switch
         worked. */
      showToast('切换麦克风失败：' + (err && err.message ? err.message : '设备不可用'));
      return;
    }
    if (!session) {
      stream.getTracks().forEach(function (t) { t.stop(); });
      return;
    }

    var track = stream.getAudioTracks()[0];
    if (!track) {
      showToast('切换麦克风失败：设备没有音频轨');
      return;
    }

    try {
      await session.audioSender.replaceTrack(track);
    } catch (err) {
      /* 替换失败也要停掉新取的流：它是这次切换新开的设备，留着不停，
         麦克风指示灯会一直亮着。 */
      /* The freshly acquired stream is stopped even on a failed replace: it is
         the device this switch just opened, and leaving it running keeps the
         microphone indicator lit. */
      stream.getTracks().forEach(function (t) { t.stop(); });
      showToast('切换麦克风失败：' + (err && err.message ? err.message : '替换轨道失败'));
      return;
    }
    if (session.audioTrack) session.audioTrack.stop();
    session.audioTrack = track;
    /* 静音状态跟着新设备走：切设备不该顺手把用户静音。
       The mute state follows the new device: switching must not silently unmute. */
    track.enabled = session.micOn;
    /* 切设备不能把 Host-muted 的静音轨换成真麦克风。真轨留着，等底栏再打开时换回。 */
    /* Switching devices must not replace the Host-muted silent track with the
       real microphone. The real track stays, and the dock puts it back. */
    if (session.hostMutedAudio) {
      track.enabled = false;
      await replaceUplinkWithSilence();
    }
    session.localStream = rebuildLocalStream();
    rememberDevice('audio', track.getSettings ? track.getSettings().deviceId : deviceId);
    refreshDeviceList();
  }

  /*
   * 切换摄像头。与切档共用 swapVideoTrack，因此 localStream 的重建规则只有一份。
   * Switches the camera, sharing swapVideoTrack with a tier change so localStream is rebuilt in
   * exactly one place.
   */
  async function switchCam(deviceId) {
    if (!session) return;
    if (!session.videoSender) {
      showToast('当前没有可切换的摄像头');
      return;
    }

    var tier = tierById(session.tier || DEFAULT_TIER);
    var constraints = WebRoomDevices.constraintsFor('video', deviceId, tier);

    var stream;
    try {
      stream = await navigator.mediaDevices.getUserMedia({ video: constraints });
    } catch (err) {
      showToast('切换摄像头失败：' + (err && err.message ? err.message : '设备不可用'));
      return;
    }
    if (!session) {
      stream.getTracks().forEach(function (t) { t.stop(); });
      return;
    }

    var track = stream.getVideoTracks()[0];
    if (!track) {
      showToast('切换摄像头失败：设备没有视频轨');
      return;
    }

    /* 用户按了「关摄像头」时换设备不该把画面打开。这时只换 sender 里那条轨（它本来就
       停着），然后立刻把新轨停掉，保持「关」的语义。
       When the user has the camera off, switching devices must not turn the picture on. The
       sender's track is swapped (it is stopped anyway) and the new one is stopped at once,
       preserving "off". */
    var wasOn = session.camOn;
    try {
      await session.videoSender.replaceTrack(track);
    } catch (err) {
      track.stop();
      showToast('切换摄像头失败：' + (err && err.message ? err.message : '替换轨道失败'));
      return;
    }
    if (session.videoTrack) session.videoTrack.stop();
    session.videoTrack = track;
    if (!wasOn) {
      track.stop();
      session.camOn = false;
      /* 摄像头本来就关着时换设备会把 sender 里的黑画布换掉。Host-muted 还在的话补回去。 */
      /* Switching devices while the camera is off replaces whatever the sender
         held. If Host-muted is still in effect, put the black canvas back. */
      if (session.hostMutedVideo) await replaceUplinkWithBlack();
    }
    session.localStream = rebuildLocalStream();
    rememberDevice('video', track.getSettings ? track.getSettings().deviceId : deviceId);
    if (wasOn) renderLocalTile();
    refreshDeviceList();
  }

  /* localStream 由当前两条轨重建。必须重建而不是用新取到的流：那条流只有一半，
     直接覆盖会漏掉另一半的设备（见 swapVideoTrack 的注释）。
     localStream is rebuilt from the current two tracks. It must be rebuilt rather than replaced
     with the freshly acquired stream, which carries only half and would drop the other device
     (see swapVideoTrack). */
  function rebuildLocalStream() {
    var tracks = [];
    if (session && session.audioTrack) tracks.push(session.audioTrack);
    if (session && session.videoTrack) tracks.push(session.videoTrack);
    return tracks.length ? new MediaStream(tracks) : null;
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
    if (!meetingToast) return;
    /* 只写文字节点。写到容器上会把关闭按钮一起抹掉，× 也会混进读屏和测试钩子。 */
    /* Write the text node only. Writing the container would erase the close button
       and mix the × into the screen reader and the test hook. */
    if (!text) {
      meetingToast.hidden = true;
      if (meetingToastText) meetingToastText.textContent = '';
      return;
    }
    if (meetingToastText) meetingToastText.textContent = text;
    meetingToast.hidden = false;
    toastTimer = setTimeout(function () { showToast(''); }, TOAST_TIMEOUT_MS);
  }

  /* 写入 host_user_id 的唯一入口。prev 为空是第一次入会，当时还没有上一任，
     自己当 Host 不提示；重复快照里 prev 与 next 相同，也不提示。 */
  /* The only write of host_user_id. An empty prev is first join, when there was
     no previous Host, so being Host stays quiet. A repeat has prev === next. */
  function applyHostUserID(nextHost) {
    if (!session) return;
    var prev = session.hostUserID || '';
    var next = nextHost || '';
    var became = !!(session.joined && next && next === session.userID && prev && prev !== next);
    session.hostUserID = next;
    if (became) showToast('你已成为会议主持人');
  }

  /* 别人禁麦时给用户看的那一句。关麦、关摄像头，或两样一起，各有一句。 */
  /* The sentence shown when someone else mutes you. Mic, camera, or both
     each get their own line. */
  function hostMuteTipTextFor(audio, video) {
    var what = audio && video ? '麦克风和摄像头' : (audio ? '麦克风' : '摄像头');
    return 'Host 已禁止你的' + what + '（可自行再打开）';
  }

  /* 别人恢复麦或摄像头时给用户看的那一句。关着的那一路才写进句子。 */
  /* The sentence shown when someone else turns your mic or camera back on.
     Only the track that was off is named. */
  function hostRestoreTipTextFor(audio, video) {
    var what = audio && video ? '麦克风和摄像头' : (audio ? '麦克风' : '摄像头');
    return 'Host 已恢复你的' + what;
  }

  function dismissHostMuteTip() {
    showToast('');
  }

  function showHostMuteTip(audio, video) {
    showToast(hostMuteTipTextFor(audio, video));
  }

  function showHostRestoreTip(audio, video) {
    showToast(hostRestoreTipTextFor(audio, video));
  }

  function ensureSilentAudioTrack() {
    if (!session) return null;
    if (session.silentAudioTrack && session.silentAudioTrack.readyState === 'live') {
      return session.silentAudioTrack;
    }
    var AudioCtx = window.AudioContext || window.webkitAudioContext;
    if (!AudioCtx) return null;
    try {
      var ctx = new AudioCtx();
      var dest = ctx.createMediaStreamDestination();
      var osc = ctx.createOscillator();
      var gain = ctx.createGain();
      gain.gain.value = 0;
      osc.connect(gain);
      gain.connect(dest);
      osc.start();
      if (ctx.resume) ctx.resume();
      var track = dest.stream.getAudioTracks()[0] || null;
      session.silentAudioContext = ctx;
      session.silentOscillator = osc;
      session.silentAudioTrack = track;
      return track;
    } catch (err) {
      return null;
    }
  }

  function paintBlackCanvas() {
    if (!session || !session.blackCanvas) return;
    var g = session.blackCanvas.getContext('2d');
    if (!g) return;
    g.fillStyle = '#000';
    g.fillRect(0, 0, session.blackCanvas.width, session.blackCanvas.height);
  }

  function ensureBlackVideoTrack() {
    if (!session) return null;
    if (session.blackVideoTrack && session.blackVideoTrack.readyState === 'live') {
      return session.blackVideoTrack;
    }
    try {
      var canvas = document.createElement('canvas');
      canvas.width = 160;
      canvas.height = 90;
      if (!canvas.captureStream) return null;
      session.blackCanvas = canvas;
      paintBlackCanvas();
      var stream = canvas.captureStream(5);
      var track = stream.getVideoTracks()[0] || null;
      session.blackVideoTrack = track;
      /* 部分浏览器对静止 canvas 只出首帧；定时重画保证上行持续是黑帧而不是冻住的旧画面。 */
      /* Some browsers emit only the first frame from a still canvas; a redraw keeps the
         uplink black instead of a frozen earlier picture. */
      if (!session.blackCanvasTimer) {
        session.blackCanvasTimer = setInterval(paintBlackCanvas, 200);
      }
      return track;
    } catch (err) {
      session.blackCanvas = null;
      return null;
    }
  }

  function stopBlackVideoTrack() {
    if (!session) return;
    if (session.blackCanvasTimer) {
      clearInterval(session.blackCanvasTimer);
      session.blackCanvasTimer = null;
    }
    if (!session.blackVideoTrack) {
      session.blackCanvas = null;
      return;
    }
    var track = session.blackVideoTrack;
    session.blackVideoTrack = null;
    session.blackCanvas = null;
    try { track.stop(); } catch (err) { /* 已经停了 */ }
  }

  function releaseHostMuteMedia() {
    if (!session) return;
    stopBlackVideoTrack();
    if (session.silentOscillator) {
      try { session.silentOscillator.stop(); } catch (err) { /* 已经停了 */ }
      session.silentOscillator = null;
    }
    if (session.silentAudioTrack) {
      try { session.silentAudioTrack.stop(); } catch (err) { /* 已经停了 */ }
      session.silentAudioTrack = null;
    }
    if (session.silentAudioContext) {
      try { session.silentAudioContext.close(); } catch (err) { /* 已经关了 */ }
      session.silentAudioContext = null;
    }
  }

  function replaceUplinkWithSilence() {
    if (!session || !session.audioSender || !session.audioSender.replaceTrack) {
      return Promise.resolve();
    }
    var silent = ensureSilentAudioTrack();
    if (!silent) return Promise.resolve();
    return Promise.resolve(session.audioSender.replaceTrack(silent));
  }

  function replaceUplinkWithBlack() {
    if (!session || !session.videoSender || !session.videoSender.replaceTrack) {
      return Promise.resolve();
    }
    var black = ensureBlackVideoTrack();
    if (!black) return Promise.resolve();
    return Promise.resolve(session.videoSender.replaceTrack(black)).then(function () {
      releaseRealVideoTrack();
      if (!session) return;
      session.localStream = rebuildLocalStream();
    }, function () {
      /* 换黑画布失败时也停掉真实摄像头，避免界面已经显示关闭、上行却还在出画面。 */
      /* If the black canvas cannot be installed, still stop the real camera so
         the uplink does not keep publishing after the dock shows it off. */
      releaseRealVideoTrack();
    });
  }

  function releaseRealVideoTrack() {
    if (!session || !session.videoTrack || session.videoTrack === session.blackVideoTrack) return;
    try { session.videoTrack.stop(); } catch (err) { /* 已经停了 */ }
    session.videoTrack = null;
  }

  function publishHostMuteTracks(audio, video) {
    var jobs = [];
    if (audio) jobs.push(replaceUplinkWithSilence());
    if (video) jobs.push(replaceUplinkWithBlack());
    return Promise.all(jobs).then(function () {
      if (!session) return;
      renderLocalTile();
      renderSidebar();
      renderMediaControls();
      sendSelfState();
    }, function () {
      if (!session) return;
      renderLocalTile();
      renderSidebar();
      renderMediaControls();
      sendSelfState();
    });
  }

  /* 收到 host_mute 之后：被点名的轨换成静音或黑画布，底栏仍可点，并广播现有的
     state。提示自己会消失；麦和摄像头要等这个人再打开。 */
  /* After host_mute: the named uplink becomes silence or a black canvas, the
     dock shows off, and the existing state report goes out. The tip goes away
     on its own; the mic and camera wait for this person to turn them on. */
  function applyHostMute(audio, video, notify) {
    if (!session || (!audio && !video)) return;
    if (audio) {
      session.hostMutedAudio = true;
      session.micOn = false;
      if (session.audioTrack) session.audioTrack.enabled = false;
    }
    if (video) {
      session.hostMutedVideo = true;
      session.camOn = false;
    }
    /* 别人发来的禁麦才写 Host 那句。自己点的传入 false，改由点击处写短句，避免两条叠在一起。 */
    /* Only a mute that arrived from someone else uses the Host sentence. A self click
       passes false and writes its own short line, so the two do not stack. */
    if (notify !== false) showHostMuteTip(audio, video);
    renderLocalTile();
    renderSidebar();
    renderMediaControls();
    sendSelfState();
    return publishHostMuteTracks(audio, video);
  }

  /*
   * 收到 host_unmute 之后：Host 把点名的轨收回（票 05）。判据是「当前关着」——不管这
   * 关是 Host 造成的还是成员自己关的，恢复语义是对座位媒体的对称控制；开着时是无操作，
   * 重复恢复不能把状态改乱。开关本身走既有路径：setMicEnabled(true) 在 Host-muted 时
   * 自动路由 restoreHostMutedMic，setCamEnabled(true) 重取流并清 hostMutedVideo，两
   * 条路都自己广播 publish_state。恢复提示等这两条 job 结束：取流失败不能声称已恢复。
   *
   * After host_unmute: the Host takes the named tracks back (ticket 05). The test is
   * "currently off" — whoever turned it off, the restore is symmetric control over a
   * seat's media; already on is a no-op, so a repeated restore cannot scramble state. The
   * toggles reuse the existing paths: setMicEnabled(true) routes to restoreHostMutedMic
   * when Host-muted, setCamEnabled(true) re-acquires and clears hostMutedVideo, and both
   * broadcast publish_state on their own. The restore tip waits for those jobs: a failed
   * acquire must not claim the tracks came back.
   */
  function applyHostUnmute(audio, video) {
    if (!session || (!audio && !video)) return Promise.resolve();
    var restoreAudio = audio && !session.micOn;
    var restoreVideo = video && !session.camOn;
    var jobs = [];
    /* 每条 job 自己吞掉拒绝：摄像头 replaceTrack 失败不能连累已恢复的麦，
       提示只看最终 micOn/camOn。 */
    /* Each job swallows its own rejection: a camera replaceTrack failure must not
       cancel a mic that already came back; the tip reads final micOn/camOn. */
    if (restoreAudio) {
      jobs.push(Promise.resolve(setMicEnabled(true)).catch(function () {}));
    }
    if (restoreVideo) {
      jobs.push(Promise.resolve(setCamEnabled(true)).catch(function () {}));
    }
    if (!jobs.length) return Promise.resolve();
    return Promise.all(jobs).then(function () {
      if (!session) return;
      var audioOk = restoreAudio && session.micOn;
      var videoOk = restoreVideo && session.camOn;
      if (audioOk || videoOk) showHostRestoreTip(!!audioOk, !!videoOk);
    });
  }

  function restoreHostMutedMic() {
    if (!session) return Promise.resolve();
    var track = session.audioTrack;
    if (!track || track.readyState !== 'live' || !session.audioSender || !session.audioSender.replaceTrack) {
      showToast('打开麦克风失败');
      return Promise.resolve();
    }
    track.enabled = true;
    return Promise.resolve(session.audioSender.replaceTrack(track)).then(function () {
      if (!session) return;
      session.hostMutedAudio = false;
      session.micOn = true;
      renderLocalTile();
      renderSidebar();
      renderMediaControls();
      sendSelfState();
    }, function () {
      track.enabled = false;
      showToast('打开麦克风失败');
    });
  }

  function readHostMuteProbe() {
    if (!session) return null;
    var camLabel = btnCam.querySelector('.meeting-btn-text');
    var micLabel = btnMic.querySelector('.meeting-btn-text');
    return {
      tipVisible: !!(meetingToast && !meetingToast.hidden),
      tipText: meetingToastText ? meetingToastText.textContent : '',
      autoDismissArmed: !!toastTimer,
      micOn: session.micOn,
      camOn: session.camOn,
      hostMutedAudio: !!session.hostMutedAudio,
      hostMutedVideo: !!session.hostMutedVideo,
      state: session.lastSelfState || null,
      dockMicDisabled: btnMic.disabled,
      dockCamDisabled: btnCam.disabled,
      dockMicOn: btnMic.classList.contains('live'),
      dockCamOn: btnCam.classList.contains('live'),
      dockMicLabel: micLabel ? micLabel.textContent : '',
      dockCamLabel: camLabel ? camLabel.textContent : '',
      invitePopover: !!document.getElementById('invite-pop'),
    };
  }

  /* ---------------- 会话 ---------------- */

  var session = null;

  /* 已加入时长按整分钟向下取整，小时不封顶：61 秒显示 00:01，90 分钟显示 01:30。
     The joined duration floors to whole minutes with unbounded hours: 61 seconds reads
     00:01 and 90 minutes reads 01:30. */
  function formatElapsedHM(ms) {
    var minutes = Math.floor(ms / 60000);
    var hours = Math.floor(minutes / 60);
    var mm = minutes % 60;
    return (hours < 10 ? '0' : '') + hours + ':' + (mm < 10 ? '0' : '') + mm;
  }

  /* 每次从锚点重算，不做累加：后台标签页被节流时，间隔回调晚到也不会走偏。
     Recomputed from the anchor on every tick instead of accumulating, so a throttled
     background tab whose interval fires late still shows the right minutes. */
  function renderElapsedDuration() {
    if (!session || !session.joinedAt) return;
    meetingDurationText.textContent = formatElapsedHM(Date.now() - session.joinedAt);
  }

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
  window.__webroomNegotiationCount = 0;
  window.__webroomTrackInfo = {};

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
  window.__webroomTestSeatUpdate = function (seatsOrMsg) {
    if (!session) return;
    var seats = seatsOrMsg;
    /* 旧钩子只喂 seats 数组。带 host_user_id 的整帧走同一条渲染，这样徽标不用另开钩子。 */
    /* The old hook feeds a seats array. A whole frame that also carries host_user_id
       takes the same render path, so the badge does not need a hook of its own. */
    if (seatsOrMsg && !Array.isArray(seatsOrMsg)) {
      seats = seatsOrMsg.seats || [];
      if (Object.prototype.hasOwnProperty.call(seatsOrMsg, 'host_user_id')) {
        applyHostUserID(seatsOrMsg.host_user_id);
      }
      /* 整帧快照。缺 recording_user_id 就是当前没有录制，停录之后字段会被省掉；
         recording_share 只在 Host 帧出现，表示录的是当前 Share 而不是 Uplink。 */
      /* A whole snapshot. A missing recording_user_id means nothing is recording;
         stop omits the field. recording_share appears only in Host frames and marks
         the active recording as the current Share rather than an Uplink. */
      session.recordingUserID = seatsOrMsg.recording_user_id || '';
      session.recordingShare = seatsOrMsg.recording_share === true;
      applyShareUpdateFromServer(seatsOrMsg.share_user_id || '', seatsOrMsg.share_resolved === true);
    }
    renderSeats(seats || []);
    if (seatsOrMsg && !Array.isArray(seatsOrMsg)) showRecordTray(seatsOrMsg.record_file);
  };

  /* 测试钩子：某个座位对应哪条 video mid。断言要验证「resolved 翻转会重新尝试挂流」，
     而挂流目标由 Layout 决定，测试不该自己重算一遍这份映射。
     Returns the video mid for a Seat. The assertion for "a resolved flip retries the
     attach" needs the attach target, and the test must not recompute the mapping. */
  window.__webroomTestSeatVideoMid = function (seatID) {
    if (!session || !session.seatMids) return null;
    var entry = session.seatMids.bySeat[seatID];
    return entry ? entry.video_mid : null;
  };

  /* 测试钩子：Layout 里第一个下行座位号。测试不该假设座位号：Layout 只装「除本人外」
     的座位，本人那一号不在其中，写死会得到一个不存在的座位。
     The first downlink Seat in the Layout. A test must not assume a seat number: a
     Layout only carries Seats other than the recipient's own, so a hard-coded number
     can name a Seat that is not there. */
  window.__webroomTestFirstDownlinkSeat = function () {
    if (!session || !session.seatMids) return null;
    var keys = Object.keys(session.seatMids.bySeat);
    return keys.length ? keys[0] : null;
  };

  /* 测试钩子：当前视图形状。断言「三种点击各产生预期的主舞台与胶片条成员」只能读这个：
     数 DOM 里谁在 stage 谁在 strip 会依赖元素顺序，而顺序是实现细节。
     The current view shape. Asserting "each of the three clicks yields the expected stage and
     strip" has to read this: counting DOM membership would depend on element order, which is
     an implementation detail. */
  window.__webroomTestView = function () {
    if (!session) return null;
    var tiles = visibleTiles();
    return {
      order: tiles.map(function (t) { return t.id; }),
      pinned: session.pinned,
      gridHidden: grid.hidden,
      stageViewHidden: stageView.hidden,
      viewSwitchHidden: viewSeg.hidden,
      stageIDs: Array.prototype.map.call(stage.children, tileIDOf),
      stripIDs: Array.prototype.map.call(strip.children, tileIDOf),
      gridIDs: Array.prototype.map.call(grid.children, tileIDOf),
      columns: grid.style.gridTemplateColumns,
      rows: grid.style.gridTemplateRows,
      hostUserID: session.hostUserID || '',
      recordingUserID: session.recordingUserID || '',
      recordingShare: !!session.recordingShare,
      shareUserID: session.shareUserID || '',
      shareResolved: !!session.shareResolved,
      shareZoom: !!session.shareZoom,
      fullscreen: isShareFullscreen(),
      shareOwner: effectiveShareOwner(),
      recordingCapsule: (function () {
        var text = document.querySelector('.tile-recording .badge-text');
        return text ? text.textContent : '';
      })(),
      /* 录制标记贴在被录的那个人的窗格上。钩子报这个人的 user_id，空表示没在录。 */
      /* The recording mark sits on the recorded person's tile. The hook reports
         that user_id, empty when nothing is recording. */
      recordingTile: (function () {
        var mark = document.querySelector('.tile-recording');
        if (!mark || !session) return '';
        var tile = mark.closest('.tile');
        if (!tile) return '';
        if (tile.dataset.mid === 'local') return session.userID || '';
        return (session.occupants && session.occupants[tile.dataset.seatId]) || '';
      })(),
      /* 转让按钮只在本地 Host 的悬停轨上，且不在自己的 Tile 上。hidden 的轨不算。 */
      /* Transfer buttons exist only on the local Host's hover rail, and not on
         their own Tile. A hidden rail does not count. */
      transferTargets: Array.prototype.map.call(
        document.querySelectorAll('.tile-rail:not([hidden]) .tile-transfer'),
        function (button) { return button.dataset.userId || ''; }),
      /* 转让按钮在录制中变灰但仍可点：aria-disabled 表示灰，HTML disabled 会把点击吃掉。 */
      /* Transfer buttons go grey while recording but stay clickable: aria-disabled
         is the grey state, because HTML disabled would swallow the click. */
      transferControls: Array.prototype.map.call(
        document.querySelectorAll('.tile-rail:not([hidden]) .tile-transfer'),
        function (button) {
          return {
            userId: button.dataset.userId || '',
            disabled: !!button.disabled,
            blocked: button.getAttribute('aria-disabled') === 'true',
            label: button.textContent || '',
          };
        }),
      /* 录制按钮同样只算看得见的轨。非 Host 的轨是 hidden，这里就是空的。 */
      /* Record buttons count only on a visible rail. A non-Host's rail is
         hidden, so this list is empty. */
      recordControls: Array.prototype.map.call(
        document.querySelectorAll('.tile-rail:not([hidden]) .tile-record'),
        function (button) {
          return {
            userId: button.dataset.userId || '',
            disabled: !!button.disabled,
            label: button.textContent || '',
          };
        }),
      /* 禁麦和禁摄跟转让同一条轨，而且只在别人的 Tile 上。 */
      /* Mute audio and mute video share the transfer rail, and only on
         someone else's Tile. */
      muteAudioTargets: Array.prototype.map.call(
        document.querySelectorAll('.tile-rail:not([hidden]) .tile-mute-audio'),
        function (button) { return button.dataset.userId || ''; }),
      muteVideoTargets: Array.prototype.map.call(
        document.querySelectorAll('.tile-rail:not([hidden]) .tile-mute-video'),
        function (button) { return button.dataset.userId || ''; }),
    };
  };

  /* 测试钩子：按身份点一个窗格，走的是真实的点击路径（事件委托），不是直接调
     renderLayout。这样断言覆盖的是「点了之后会怎样」，而不是「函数返回值是多少」。
     Clicks a tile by identity through the real delegated handler rather than calling
     renderLayout. The assertion then covers "what happens when clicked", not "what the
     function returns". */
  window.__webroomTestClickTile = function (id) {
    var element;
    if (id === 'local') element = document.querySelector('.tile[data-mid="local"]');
    else if (id === 'share') element = document.querySelector('.tile[data-mid="share"]');
    else element = document.querySelector('.tile[data-seat-id="' + id + '"]');
    if (!element) return false;
    element.click();
    return true;
  };

  /* 测试钩子：共享状态与独立节点。断言要看本地预览、共享 PC、隐藏声音元素和
     占位文案是否摆对，不必去猜内部字段名。 */
  /* Test hook for share state and detached nodes: assertions can check local preview,
     the share PC, hidden audio and placeholder text without guessing fields. */
  window.__webroomTestShare = function () {
    if (!session) return null;
    var owner = effectiveShareOwner();
    return {
      owner: owner,
      localActive: !!session.shareLocalActive,
      serverUserID: session.shareUserID || '',
      resolved: !!session.shareResolved,
      pendingTxn: session.shareTxn || '',
      hasPc: !!session.sharePc,
      hasStream: !!session.shareStream,
      hasTile: !!session.shareTile,
      shareTier: session.shareTier || '',
      hasAudio: !!session.shareAudio,
      audioHasStream: !!(session.shareAudio && session.shareAudio.srcObject),
      audioMuted: session.shareAudio ? !!session.shareAudio.muted : null,
      shareHasAudio: !!session.shareHasAudio,
      tileHidden: session.shareTile ? !!session.shareTile.element.hidden : null,
      videoHidden: session.shareTile ? !!session.shareTile.video.hidden : null,
      videoMuted: session.shareTile ? !!session.shareTile.video.muted : null,
      tileLabel: session.shareTile ? session.shareTile.label.textContent : '',
      tileHint: session.shareTile ? session.shareTile.hint.textContent : '',
      inTiles: !!(session.shareTile && session.tiles && session.tiles.share),
      zoom: !!session.shareZoom,
      fullscreen: isShareFullscreen(),
      zoomScale: session.shareTile ? (session.shareTile.zoomScale || 1) : 1,
      zoomX: session.shareTile ? (session.shareTile.zoomX || 0) : 0,
      zoomY: session.shareTile ? (session.shareTile.zoomY || 0) : 0,
      overlay: (function () {
        var tile = session.shareTile;
        if (!tile || !tile.actions) return null;
        var style = window.getComputedStyle(tile.actions);
        return {
          hidden: !!tile.actions.hidden,
          opacity: style.opacity,
          pointerEvents: style.pointerEvents,
          inTile: !!tile.element && tile.element.contains(tile.actions),
          stopHidden: !tile.stopButton || !!tile.stopButton.hidden,
          stopText: tile.stopButton ? tile.stopButton.textContent.trim() : '',
          recordHidden: !tile.recordButton || !!tile.recordButton.hidden,
          recordText: tile.recordButton ? tile.recordButton.textContent.trim() : '',
          recordDisabled: !tile.recordButton || !!tile.recordButton.disabled,
          fullscreenHidden: !tile.fullscreenButton || !!tile.fullscreenButton.hidden,
          fullscreenText: tile.fullscreenButton ? tile.fullscreenButton.textContent.trim() : '',
          fullscreenAria: tile.fullscreenButton ? tile.fullscreenButton.getAttribute('aria-label') : '',
          fullscreenPressed: tile.fullscreenButton ? tile.fullscreenButton.getAttribute('aria-pressed') : '',
          fullscreenLabel: tile.fullscreenButton ? tile.fullscreenButton.title : '',
          muteHidden: !tile.muteButton || !!tile.muteButton.hidden,
          muteText: tile.muteButton ? tile.muteButton.textContent.trim() : '',
          mutePressed: tile.muteButton ? tile.muteButton.getAttribute('aria-pressed') : '',
          resolutionHidden: !tile.resolutionButton || !!tile.resolutionButton.hidden,
        };
      })(),
    };
  };

  /* 测试钩子：聊天状态与消息列表。未读的三种转移在单测里逐条钉住，浏览器侧要验的是
     「状态有没有真的画到红点与标题上」，所以这里返回的是渲染的输入加上渲染的结果。
     Chat state and the message list. The three unread transitions are pinned in the unit suite;
     what the browser side must verify is "did the state reach the dot and the title", so this
     returns both the render inputs and their outcome. */
  window.__webroomTestChat = function () {
    if (!session) return null;
    return {
      tab: chatState.tab,
      focused: chatState.focused,
      unread: chatState.unread,
      tabDotHidden: chatTabDot.hidden,
      handleDotHidden: sidebarHandleDot ? sidebarHandleDot.hidden : true,
      title: document.title,
      panelOpen: !paneChat.hidden,
      messages: Array.prototype.map.call(
        chatMessages.querySelectorAll('.chat-msg'),
        function (el) {
          var body = el.querySelector('.chat-msg-body');
          return {
            who: (el.querySelector('.chat-msg-who') || {}).textContent || '',
            text: (body || {}).textContent || '',
            self: el.classList.contains('self'),
            /* 正文里画出来的链接段。href 用 getAttribute 读：DOM 的 .href 属性会把地址
               补全成绝对地址，断言要的是写进去的原样。color 读计算样式，用来钉住链接
               用的是主题的强调色，而不是浏览器默认的蓝。
               The link segments painted in the body. href is read with getAttribute: the
               DOM's .href property resolves the address to an absolute one, and the
               assertion wants the raw text that went in. color is the computed style, which
               pins the link to the theme's accent colour rather than the browser default
               blue. */
            links: body ? Array.prototype.map.call(
              body.querySelectorAll('a'),
              function (a) {
                return {
                  text: a.textContent,
                  href: a.getAttribute('href'),
                  className: a.className,
                  color: window.getComputedStyle(a).color,
                };
              }) : [],
          };
        }),
      channelState: session.chatChannel ? session.chatChannel.readyState : null,
      /* 无上行媒体或通道未开时输入被禁用。断言要能区分两种原因，说明文案就是凭据。
         The composer is disabled when nothing is on the uplink or the channel is not open.
         Assertions must be able to tell the two reasons apart, and the note text is the
         evidence. */
      inputDisabled: chatInput.disabled,
      sendDisabled: btnChatSend.disabled,
      blockedNote: chatBlocked.hidden ? '' : chatBlocked.textContent,
    };
  };

  /* 测试钩子：把通道开闭拨到指定位。沙箱里 ICE 连不完，通道停在 connecting，
     onopen/onclose 不会自己发生；这里调的是回调共用的同一个函数，让浏览器套件能把
     聊天入口摆到「通道已开」或「通道已断」再断言。
     Test hook: flip the channel to open or closed. ICE cannot complete in the sandbox, so
     the channel stays in connecting and onopen/onclose never fire on their own; this calls
     the same function the handlers share, letting the browser suite place the chat entry in
     "channel open" or "channel dropped" before asserting. */
  window.__webroomTestSetChatChannelOpen = function (open) {
    if (session && session.chatChannel) setChatChannelOpen(session.chatChannel, open);
  };

  /* 测试钩子：已经发出的协议帧数（不含 ping）。 */
  window.__webroomTestWsSent = function () {
    return sentFrames;
  };

  /* 测试钩子：按服务端会发出的帧形状喂一条消息给接收路径。存在的理由是集成测试里两个
     浏览器之间的真实 datachannel 需要 ICE 连通，而沙箱里连不上。
     这里走的是 onmessage 会走的那条函数，只是绕开了传输层。
     Feeds one message to the receive path in the shape the server sends. It exists because a
     real datachannel between two browsers needs ICE to complete, which the sandbox cannot do.
     This calls the same function onmessage would, skipping only
     the transport. */
  window.__webroomTestReceiveChat = function (framed) {
    receiveChat(typeof framed === 'string' ? framed : JSON.stringify(framed));
  };

  /*
   * 测试钩子：侧栏的状态。断言要能回答「名单里有谁」「谁静音了」「网络质量是几档」
   * 「窄窗口下抽屉开没开」，所以这里把名单按行读出来，而不是让人去数 DOM。
   *
   * The column's state. Assertions need to answer "who is on the list", "who is muted",
   * "what quality level" and "is the drawer open on a narrow window", so the rows are read
   * out here instead of making the test count DOM nodes.
   */
  window.__webroomTestSidebar = function () {
    if (!session) return null;
    return {
      tab: chatState.tab,
      narrow: isNarrow(),
      drawerOpen: sidebarOpen,
      open: sidebarOpen,
      collapsed: !sidebarOpen,
      peopleCount: peopleCount.textContent,
      rows: Array.prototype.map.call(
        peopleList.querySelectorAll('.people-row'),
        function (row) {
          var name = row.querySelector('.people-name');
          var mic = row.querySelector('.people-mic');
          var cam = row.querySelector('.people-cam');
          var quality = row.querySelector('.people-icon[data-quality]');
          return {
            id: row.dataset.id || '',
            name: name ? name.textContent : '',
            text: row.textContent || '',
            self: !!row.querySelector('.people-you'),
            host: !!row.querySelector('.host-badge'),
            muted: !!(mic && mic.classList.contains('off')),
            cameraOff: !!(cam && cam.classList.contains('off')),
            quality: quality ? quality.dataset.quality : null,
          };
        }),
    };
  };

  /* 测试钩子：模拟焦点变化。真实焦点由 window 事件驱动，而无头浏览器里 document.hasFocus()
     的行为不稳定，断言不该依赖它。
     Simulates a focus change. Real focus is driven by window events, and document.hasFocus() is
     unreliable in headless Chromium, so assertions must not depend on it. */
  window.__webroomTestSetFocus = function (focused) {
    if (!session) return;
    chatState = WebRoomChat.setFocus(chatState, !!focused);
    renderChatState();
  };

  /* 测试钩子：说话检测的输入输出。滞回的迁移在单测里逐条钉住；浏览器侧要验的是
     「静音的人不被高亮」这条端到端是否成立，所以这里既能喂 RMS，也能读描边。
     Speech-detection input and output. The hysteresis transitions are pinned in the unit suite;
     what the browser side verifies is the end-to-end "a muted participant is not highlighted",
     so this both feeds RMS and reads the outlines. */
  window.__webroomTestSpeech = function () {
    if (!session) return null;
    return {
      highlight: speechState.highlight,
      speaking: WebRoomSpeech.speakingIDs(speechState),
      voices: Object.keys(speechState.voices).map(function (id) {
        return { id: id, speaking: speechState.voices[id].speaking };
      }),
    };
  };

  /* 喂一帧 RMS 给说话检测。直接改 speechState 而不是走分析器：真实 RMS 需要一个真的
     音频轨与 AudioContext，而沙箱里 ICE 建不起来，没有下行音频。
     Feeds one frame of RMS to speech detection. It writes speechState rather than going through
     the analyser, which would need a real audio track and AudioContext — ICE cannot complete in
     the sandbox, so there is no downlink audio. */
  window.__webroomTestFeedSpeech = function (levels, now) {
    if (!session) return null;
    speechState = WebRoomSpeech.update(speechState, levels || [], now == null ? performance.now() : now);
    paintSpeaking();
    return window.__webroomTestSpeech();
  };

  /* 测试钩子：某个座位被静音了没有。用于确认 state 自报真的进了 mutedUsers。 */
  /* Whether a Seat's occupant is recorded as muted; confirms a state report reached mutedUsers. */
  window.__webroomTestMutedUser = function (userID) {
    if (!session || !session.mutedUsers) return null;
    return session.mutedUsers[userID] === true;
  };

  /*
   * 测试钩子：按**静音表**筛一遍再喂给状态机，走的是 tickSpeech 里那段筛选。
   *
   * 与 __webroomTestFeedSpeech 的区别就是这一点：那个直接喂 levels，绕过筛选，只能验状态机；
   * 这个先按 session.mutedUsers 与 currentOccupants 过滤，能验「票面要求静音者不被高亮」
   * 这条端到端是否成立。
   *
   * Filters by the mute table before feeding the machine, exactly as tickSpeech does. The
   * difference from __webroomTestFeedSpeech is that one point: that hook feeds levels directly,
   * bypassing the filter, so it can only test the machine; this one filters by
   * session.mutedUsers and the current occupants first, so it can test the end-to-end
   * "a muted participant is not highlighted".
   */
  window.__webroomTestFeedSpeechFiltered = function (seatLevels, now) {
    if (!session) return null;
    var levels = [];
    (seatLevels || []).forEach(function (item) {
      var occupant = session.occupants[item.id] || null;
      var muted = !!(occupant && session.mutedUsers && session.mutedUsers[occupant]);
      levels.push({ id: item.id, rms: item.rms, muted: muted });
    });
    speechState = WebRoomSpeech.update(speechState, levels, now == null ? performance.now() : now);
    paintSpeaking();
    return window.__webroomTestSpeech();
  };

  /* 测试钩子：喂一条 state 自报，走 onmessage 会调的那个函数。 */
  /* Feeds one state report through the function onmessage would call. */
  window.__webroomTestReceiveState = function (framed) {
    receiveState(typeof framed === 'string' ? framed : JSON.stringify(framed));
  };

  /* 测试钩子：每个窗格的质量点。断言要验的是「未知不等于差」与「按 mid 取数」，
     前者只能读渲染结果。
     Each tile's quality dot. The assertions cover "unknown is not poor" and "picked by mid";
     the first is only observable in the rendering. */
  window.__webroomTestQuality = function () {
    if (!session) return null;
    var out = {};
    Object.keys(session.tiles).forEach(function (seatID) {
      var dot = session.tiles[seatID].quality;
      out[seatID] = {
        className: dot ? dot.className : null,
        label: dot ? dot.getAttribute('aria-label') : null,
        hasAudio: !!session.tiles[seatID].audio,
        audioHidden: session.tiles[seatID].audio
          ? session.tiles[seatID].audio.hidden : null,
        hasAnalyser: !!(session.speech && session.speech[seatID]),
      };
    });
    return out;
  };

  /* 测试钩子：直接设一枚质量点，绕开 getStats（沙箱里没有真实流水，拿不到入站报告）。 */
  /* Sets one dot directly, bypassing getStats (no real flow exists in the sandbox, so no inbound
     report does either). */
  window.__webroomTestPaintQuality = function (seatID, level) {
    if (!session || !session.tiles[seatID]) return false;
    paintQuality(session.tiles[seatID], level);
    return true;
  };

  /* 测试钩子：设备下拉的内容与选中值。回落决策在单测里逐条钉住，这里验它有没有真的
     落到界面上。
     The device dropdowns' contents and selection. The fallback decision is pinned in the unit
     suite; this checks whether it actually reached the UI. */
  window.__webroomTestDevices = function () {
    if (!session) return null;
    var micField = selectMic.closest('.meeting-field');
    var camField = selectCam.closest('.meeting-field');
    return {
      micOptions: Array.prototype.map.call(selectMic.options, function (o) {
        return { value: o.value, label: o.textContent };
      }),
      camOptions: Array.prototype.map.call(selectCam.options, function (o) {
        return { value: o.value, label: o.textContent };
      }),
      micValue: selectMic.value,
      camValue: selectCam.value,
      micHidden: micField ? micField.hidden : null,
      camHidden: camField ? camField.hidden : null,
    };
  };

  /* 测试钩子：按记忆重刷一次设备下拉。回落决策在单测里逐条钉住，这里验它有没有真的
     落到界面上——包括记忆被清掉与提示出现。
     Refreshes the dropdowns from the remembered choice. The fallback decision is pinned in the
     unit suite; this verifies it reached the UI, including the memory being cleared and the
     notice appearing. */
  window.__webroomTestRefreshDevices = function () {
    return refreshDeviceList();
  };

  /* 测试钩子：本次会议的 RTCPeerConnection。offer 大小的构成（m-line 数、候选行数）只能
     从这里读，而「为什么沙箱里的 offer 比真机小」正是要回答的问题。
     The meeting's RTCPeerConnection. The make-up of the offer size (m-line count, candidate
     lines) is only readable here, and "why the sandbox offer is smaller than a real one" is
     exactly the question to answer. */
  window.__webroomTestPc = function () {
    return session ? session.pc : null;
  };

  /* 测试钩子：本次会议 offer 的 SDP 字节数。票 10 要求记录一次实测大小，作为后续再调
     `[http] maxReqSize` 的依据——这个数决定了满员时会不会被请求体上限掐断。
     The byte length of this meeting's offer SDP. Ticket 10 requires one measured figure as the
     basis for any later change to [http] maxReqSize: this number decides whether a full room
     hits the request-body cap. */
  window.__webroomTestOfferBytes = function () {
    if (!session || !session.pc || !session.pc.localDescription) return null;
    /* SDP 是 ASCII，所以字节数与字符数相同；用 Blob 取真实字节数，不靠假设。 */
    /* An SDP is ASCII, so bytes and characters coincide; Blob gives the real byte count instead
       of assuming it. */
    return new Blob([session.pc.localDescription.sdp]).size;
  };

  window.__webroomTestLayout = function () {
    return session ? { layout: session.layout, seatMids: session.seatMids } : null;
  };

  /* 入会表单上能看见的口令状态。眼睛、placeholder、提交按钮、以及入会屏有没有邀请链接。
     Observable join-form state: the eye, the placeholder, the submit button, and
     whether the join screen has an invite link. */
  window.__webroomTestJoinForm = function () {
    return {
      tokenType: joinToken.type,
      tokenPlaceholder: joinToken.placeholder,
      tokenShown: joinToken.type === 'text',
      room: joinRoom.value,
      user: joinUser.value,
      token: joinToken.value,
      submitText: joinSubmit.textContent,
      submitClass: joinSubmit.className,
      inviteOnJoin: !!joinScreen.querySelector('#btn-invite, #invite-pop, #btn-invite-copy, [data-invite]')
    };
  };

  /* 最近一次复制的邀请链接和当前提示条。没有弹出层。
     The last invite URL copied, and the current toast. There is no popover. */
  window.__webroomTestInvite = function () {
    return {
      url: lastInviteURL,
      toast: (meetingToast && !meetingToast.hidden && meetingToastText)
        ? meetingToastText.textContent : '',
      popover: !!document.getElementById('invite-pop')
    };
  };

  /* 已加入时长的接缝：塞入假经过时间、立刻重画并返回当前文本；没入会时返回 null。
     Joined-duration seam: feed a fake elapsed time, repaint at once, and return the
     current text; null outside a meeting. */
  window.__webroomTestElapsed = function (ms) {
    if (!session || !session.joinedAt) return null;
    session.joinedAt = Date.now() - ms;
    renderElapsedDuration();
    return meetingDurationText.textContent;
  };

  /* Host-muted 的接缝：标题下提示的出现和关掉、以及底栏自己再打开。
     apply 立刻能读到提示和麦镜状态；restore 要等 replaceTrack，所以返回 Promise。
     expire 走和自动消失同一个函数。 */
  /* Host-muted seam: the tip under the title, dismissing it, and turning the
     mic or camera back on from the dock. apply can be read at once; restore
     waits for replaceTrack, so it returns a Promise. expire uses the same
     function as the auto-dismiss timer. */
  window.__webroomTestHostMute = function (cmd) {
    if (!session) return null;
    cmd = cmd || {};
    /* install 只给没有摄像头的接缝塞一条假轨，好观察 replaceTrack 和自己再打开。 */
    /* install only feeds a fake track to a seam that has no camera, so
       replaceTrack and self-restore can be observed. */
    if (cmd.action === 'install') {
      if (cmd.audioTrack) session.audioTrack = cmd.audioTrack;
      if (cmd.audioSender) session.audioSender = cmd.audioSender;
      if (cmd.videoTrack) session.videoTrack = cmd.videoTrack;
      if (cmd.videoSender) session.videoSender = cmd.videoSender;
      if (cmd.tiers) session.tiers = cmd.tiers;
      if (cmd.micOn != null) session.micOn = !!cmd.micOn;
      if (cmd.camOn != null) session.camOn = !!cmd.camOn;
      return readHostMuteProbe();
    }
    if (cmd.action === 'apply') {
      applyHostMute(!!cmd.audio, !!cmd.video);
      return readHostMuteProbe();
    }
    if (cmd.action === 'dismiss' || cmd.action === 'expire') {
      dismissHostMuteTip();
      return readHostMuteProbe();
    }
    if (cmd.action === 'restore') {
      var jobs = [];
      if (cmd.audio) {
        jobs.push(session.hostMutedAudio ? restoreHostMutedMic() : Promise.resolve(setMicEnabled(true)));
      }
      if (cmd.video) jobs.push(setCamEnabled(true));
      return Promise.all(jobs).then(function () { return readHostMuteProbe(); });
    }
    return readHostMuteProbe();
  };

  /* 测试钩子：媒体控制状态。断言「关摄像头必须释放设备」需要看到轨本身，而关掉之后
     video 元素的 srcObject 是空的，DOM 上读不到任何痕迹。
     Media control state. Asserting "camera off releases the device" needs the track
     itself, and once the camera is off the video element's srcObject is empty — nothing
     is observable from the DOM. */
  window.__webroomTestMediaState = function () {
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
  window.__webroomTestDisconnect = function () {
    if (!session) return;
    if (session.pingTimer) {
      clearInterval(session.pingTimer);
      session.pingTimer = null;
    }
    if (session.ws) {
      session.ws.onclose = null;
      session.ws.onerror = null;
      try { session.ws.close(); } catch (e) { /* 已关；already closed */ }
      session.ws = null;
    }
  };

  /* 测试钩子：关掉套接字，但留下 onclose。上面那个钩子会先摘掉 onclose，好让渲染断言
     停掉推送时人不被送回入会屏。这条要走真实的断开退会，所以不能摘。
     Closes the socket but leaves onclose in place. The hook above detaches onclose so a
     rendering assertion can stop pushes without sending the user back to the join screen.
     This one must take the real disconnect path, so onclose stays. */
  window.__webroomTestDropSocket = function () {
    if (!session || !session.ws) return false;
    try { session.ws.close(); } catch (e) {
      /* 已经关掉了。 */
      /* Already closed. */
    }
    return true;
  };

  /* 测试钩子：把一帧信令喂给真实的分发函数。存在的理由：还没入会时收到 error 帧
     这件事在真实服务上造不出来——入会前的失败回的是 join_reject，不是 error——
     而这条处置不能悄悄变。喂进来的帧必须保持服务端写出 error 帧的原样形状。
     A test hook that feeds one frame to the real dispatcher. It exists because
     "an error frame arrives before admission" cannot be produced against the
     real service — a pre-admission failure answers join_reject, never error —
     yet that disposition must not silently change. What is fed in must keep
     the exact frame shape the server writes for an error. */
  window.__webroomTestSignal = function (msg) {
    if (!session) return false;
    handleSignal(msg);
    return true;
  };

  /* 测试钩子：经客户端发帧的真实路径发一帧，用来绕过界面直接验证协议层拒绝
     （重复 share_start、未协商时发 share_start）。 */
  /* A test hook that sends one frame through the client's real send path, so
     tests can bypass the UI and exercise protocol-level refusals (a repeated
     share_start, or a share_start before negotiation). */
  window.__webroomTestSend = function (frame) {
    if (!session || !session.ws || session.ws.readyState !== WebSocket.OPEN) return false;
    sendFrame(frame);
    return true;
  };

  /* 测试钩子：直接把一条流当成某个 mid 的下行流。存在的理由是「resolved 由真变假时
     必须清掉画面」这条断言要先有画面才能观察，而在 ICE 建不起来的环境里真实下行流永远
     不会出现。断言的对象是占位的取舍，不是包从哪来。
     A test hook that installs a stream as a mid's downlink stream. It exists because
     "a false resolution must clear the picture" can only be observed once a picture
     exists, and in an environment where ICE cannot complete a real downlink never
     arrives. What is under test is the placeholder decision, not where packets come
     from. */
  window.__webroomTestRemoteStream = function (mid, stream) {
    if (!session) return;
    session.remoteStreams[mid] = stream;
    /* 锁住这个 mid：真实 ontrack 可能比这次注入更晚到达（协商与 ICE 都是异步的），
       覆盖掉注入的流会让「只有音频轨」的断言变成「有视频轨」而失败（实测 1/3 概率）。
       断言要观察的是注入的那个形状，所以之后真实 track 不再改写这一路。
       Lock this mid: a real ontrack can arrive after this injection (negotiation and ICE
       are both async) and overwrite it, turning the "audio only" assertion into "has
       video" and failing (measured: 1 in 3 runs). The assertion is about the injected
       shape, so real tracks stop rewriting this mid afterwards. */
    if (!session.testLockedMids) session.testLockedMids = Object.create(null);
    session.testLockedMids[mid] = true;
    if (isShareMid(mid)) {
      syncShareVisuals();
      if (session.seatsReady) renderLayout();
      return;
    }
    var seatID = session.seatMids && session.seatMids.byMid[mid];
    if (!seatID) return;
    attachStreamToSeat(mid);
    var tile = session.tiles[seatID];
    if (tile) paintTile(tile, tile.element.dataset.resolved === 'true');
  };

  function resetSession() {
    if (!session) return;
    if (session.pingTimer) clearInterval(session.pingTimer);
    if (session.elapsedTimer) clearInterval(session.elapsedTimer);
    if (session.shareAudioTimer) clearInterval(session.shareAudioTimer);
    /* 两个循环必须先停：它们持有 session 引用，退会后还会跑一次 tick，
       那时 session 已空，会抛。 */
    /* The loops stop first: they hold a session reference and would run one more tick after
       departure, when session is null, and throw. */
    stopSpeechLoop();
    stopQualityLoop();
    /* AudioContext 也必须关：Chrome 对同时存在的 context 数量有上限，反复入会不关会
       最终 new 不出来，描边永久失效且不报错。 */
    /* The AudioContext must close too: Chrome caps how many may exist at once, and repeated
       joins without closing would eventually fail to create one — outlines permanently dead and
       no error raised. */
    if (audioContext) {
      try { audioContext.close(); } catch (err) { /* 已关闭 */ }
      audioContext = null;
    }
    if (session.pc) session.pc.close();
    if (session.ws) {
      session.ws.onclose = null;
      session.ws.close();
    }
    releaseHostMuteMedia();
    dismissHostMuteTip();
    /* 菜单浮层也随会话一起关：它挂在会议屏里，退会只是把整块屏藏住，浮层里的旧菜单项
       和三个设备按钮的展开态都还留着，重入会时原样重现。
       The menu popover closes with the session too: it lives inside the meeting screen,
       so leaving only hides the whole screen while the popover's old items and the three
       device buttons' expanded state survive — and rejoin reproduced them as they were. */
    closeMenu();
    if (session.localStream) {
      session.localStream.getTracks().forEach(function (t) { t.stop(); });
    }
    meetingScreen.classList.remove('share-zoom');
    cleanupLocalShareMedia();
    removeShareElements();
    session = null;
    renderShareButton();
  }

  function leaveMeeting(reason) {
    /* 退会把入会闹钟一起拆掉。取流或协商还挂着时闹钟不该再响，否则会用超时文案盖掉这次原因。 */
    /* Leaving cancels the join timer too. It must not fire while capture or negotiation
       is still pending, or the timeout text would replace this reason. */
    if (session && session.cancelConnectTimer) session.cancelConnectTimer();
    if (session && session.ws && session.ws.readyState === WebSocket.OPEN && session.joined) {
      try { session.ws.send(JSON.stringify({ method: 'leave' })); } catch (e) { /* 连接已在关 */ }
    }
    var roomID = session ? session.roomID : '';
    webroomLog('info', 'leave', { room: roomID, reason: reason || '' });
    resetSession();
    grid.textContent = '';
    stage.textContent = '';
    strip.textContent = '';
    grid.hidden = false;
    stageView.hidden = true;
    if (meetingJoining) meetingJoining.hidden = true;
    /* 聊天状态与消息随会话一起清掉：换房间后不该还挂着上一个房间的对话与红点。
       Chat state and messages clear with the session: a new room must not inherit the previous
       room's conversation or unread dot. */
    chatState = WebRoomChat.initialState();
    chatMessages.textContent = '';
    chatInput.value = '';
    chatInput.style.height = 'auto';
    /* 侧栏也一起复位：换房间后不该还挂着上一个房间的参会者名单，抽屉也不该留着开着。 */
    /* The column resets too: a new room must not inherit the previous room's participant
       list, and the drawer must not be left open. */
    peopleList.textContent = '';
    peopleCount.textContent = '';
    paneChat.hidden = true;
    panePeople.hidden = false;
    /* 每次退会都回到入会默认：侧栏收起、聊天页签回到参会者，红点全清。 */
    /* Every departure returns to the admission default: column collapsed, chat tab back
       to participants, every dot cleared. */
    sidebarOpen = false;
    applySidebarState();
    chatTabDot.hidden = true;
    if (sidebarHandleDot) sidebarHandleDot.hidden = true;
    /* 聊天可用性回到默认（可发送）。resetSession 已把 session 置空，canSendChat 因此返回
       可发送；显式调用是为了让输入框与提示复位，不依赖"下次入会时总会重算"这个假设。
       Chat availability returns to its default (sendable). resetSession already cleared
       session, so canSendChat says sendable; the explicit call resets the box and the note
       rather than relying on "the next join always recomputes". */
    applyChatAvailability();
    document.title = '会议';
    showToast('');
    closeRecordTray();
    lastInviteURL = '';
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
    /* 记下发起这次入会的会话对象。取流和两次 SDP 等待期间，断线再入会会用新对象
       覆盖全局 session。只判空会把这一场的 pc 和轨写进下一场。
       Remember the session object that started this join. A disconnect and a new
       join during capture or the two SDP waits replace the global session. A
       null check alone would write this attempt's pc and tracks into the next one. */
    var mine = session;
    if (!mine) return;
    var pc = new RTCPeerConnection({ iceServers: accept.ice_servers || [] });

    /* negotiated datachannel：id 由双方事先约定，不依赖 DCEP 打开。它同时是 offer 里
       那条 application m-line 的来源，而那条 m-line 在入会这一刻就冻结进 SDP 了。
       必须留引用：后面所有聊天都走这一条，不新建第二条连接或通道。
       A negotiated data channel: the id is agreed in advance, so no DCEP exchange is needed.
       It is also what makes the offer carry the application m-line, frozen into the SDP at
       join. The reference must be kept: all chat goes over this one, with no second
       connection or channel. */
    var chatChannel = pc.createDataChannel('chat', { negotiated: true, id: 0 });

    /* 收到的每一帧都可能是聊天或状态自报（kind 区分）。一条通道两种载荷，分流在这里，
       具体解析在 WebRoomChat 里做。
       Every received frame may be chat or a state report (distinguished by kind). One channel
       carries both, so the branch lives here and the parsing in WebRoomChat. */
    chatChannel.onmessage = function (event) {
      var kind = WebRoomChat.frameKind(event.data);
      if (kind === 'chat') receiveChat(event.data);
      else if (kind === 'state') receiveState(event.data);
    };
    /* 通道打开：聊天入口恢复可用，自报状态照常补一份。 */
    /* The channel opens: the chat entry becomes usable again, and the self-state goes out
       as before. */
    chatChannel.onopen = function () {
      setChatChannelOpen(chatChannel, true);
      sendSelfState();
    };
    /* 关闭与出错都算「通道没了」：入口复禁，原因写在 composer 上方。 */
    /* Close and error both mean "the channel is gone": the entry disables again, with the
       reason above the composer. */
    chatChannel.onclose = function () { setChatChannelOpen(chatChannel, false); };
    chatChannel.onerror = function () { setChatChannelOpen(chatChannel, false); };
    mine.chatChannel = chatChannel;

    /* 这次入会自己建的 pc 和轨。身份已经换成另一场时，退会关不到它们，这里补关。
       The pc and tracks this attempt owns. A departure cannot close them once the
       session has been replaced, so close them here. */
    function dropThisAttempt(stream) {
      try { pc.close(); } catch (err) {
        /* 已经关掉了。 */
        /* Already closed. */
      }
      if (stream) stream.getTracks().forEach(function (t) { t.stop(); });
    }

    var media;
    try {
      media = await captureLocalMedia();
    } catch (err) {
      dropThisAttempt(null);
      throw err;
    }
    /* 取流要等用户授权，可能停留很久；这段时间里 error 帧或连接断开会走退会。
       人可能还停在入会屏（session 为空），也可能已经再次入会（session 是另一个对象）。
       两种都不能把这一场的 pc 和轨写进去。
       Capturing waits on the user's permission and can stay pending a long time; an error
       frame or a dropped socket can leave the meeting in that window. The person may still
       be on the join screen (session is null) or already in a new join (session is another
       object). Neither may receive this attempt's pc and tracks. */
    if (session !== mine) {
      dropThisAttempt(media && media.stream);
      return;
    }
    /* 取流失败的说明进窗格正上方那条提示，5 秒后自己消失。不写进顶栏，避免一直占着。 */
    /* A capture failure goes to the notice above the tiles and leaves after 5
       seconds. It does not stay in the top bar. */
    if (media.reason) showToast(media.reason);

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
    session.shareMids = buildShareMidMap(accept.layout);
    session.roomID = accept.room_id;
    session.userID = accept.user_id;
    session.joined = true;
    session.seatMids = buildSeatMidMap(accept.layout);

    session.audioTrack = audioTrack;
    session.videoTrack = videoTrack;
    /* 入会时没有视频轨才藏摄像头设备。自己稍后关掉摄像头也会让 videoTrack 变空，
       那个不能把设备按钮藏掉。 */
    /* The camera device is hidden only when join itself had no video track.
       Turning the camera off later also clears videoTrack, and that must not
       hide the device button. */
    session.joinedWithoutVideo = !videoTrack;
    session.audioSender = audioSender;
    session.videoSender = videoSender;
    session.micOn = !!audioTrack;
    session.camOn = !!videoTrack;
    /* 上行 track 的有无决定聊天能不能发出去，与通道是否打开无关。闩定在这里而不是每次
       发送时重算：用户随后关摄像头会让 videoTrack 变 null，重算就会误判成发不了。
       See canSendChat. Latched here rather than recomputed per send: turning the camera off
       later nulls videoTrack, and recomputing would misread that as "cannot chat". */
    session.chatBlocked = !audioTrack && !videoTrack;
    applyChatAvailability();

    /* 档位只在入会时探测一次。没有视频轨就没有可裁的档位，整个控件隐藏。
       Tiers are probed once, at join. With no video track there is nothing to prune, and
       the whole control is hidden. */
    session.tiers = probeTiers(media.stream);
    session.tier = pickInitialTier(session.tiers);
    renderMediaControls();

    /* 设备下拉与会中循环。设备列表要在这里刷一次：入会时才刚拿到权限，此前
       enumerateDevices 给出的 label 是空的。
       Device dropdowns and the in-meeting loops. The list is refreshed here because permission
       is only granted at join, and enumerateDevices leaves labels blank before that. */
    refreshDeviceList();
    startQualityLoop();

    /* 上行本地预览：静音，因为同时播放麦克风会啸叫；镜像，因为人看自己期待镜像。 */
    /* Uplink local preview: muted (playing the microphone back howls) and mirrored
       (people expect to see themselves mirrored). */
    renderLocalTile();
    /* 入会时的麦/镜状态也要报到信令，否则没人按过静音就永远没有「最近一次自报」。 */
    /* The join-time mic/camera state is reported too. Otherwise a Member who
       never toggles mute has no recent report, and the Host cannot record them. */
    sendSelfState();

    /* 下行 track 按 mid 索引，不按到达顺序。座位换人时 mid 不变，所以这里挂好的
       绑定在整个会议期间只需要换 srcObject。 */
    /* Downlink tracks are indexed by mid, never by arrival order: a Seat swap keeps
       the mid, so these bindings only ever need a new srcObject. */
    pc.ontrack = function (event) {
      bindRemoteTrack(event);
    };

    var offer = await pc.createOffer();
    /* 这两次等待期间退会会关掉 pc。人可能再次入会。承诺若仍兑现，不能往新会话上发 offer。
       这一场自己的 pc 和轨在这里再关一次：退会若已经关过，再关是空操作。
       A departure during these two waits closes the pc. The person may join again.
       A promise that still fulfills must not send the offer on the new session.
       Close this attempt's pc and tracks again here: if departure already did, closing
       again is a no-op. */
    if (session !== mine) {
      dropThisAttempt(media && media.stream);
      return;
    }
    await pc.setLocalDescription(offer);
    if (session !== mine) {
      dropThisAttempt(media && media.stream);
      return;
    }
    window.__webroomNegotiationCount += 1;
    window.__webroomTrackInfo.offerMids = accept.layout.mids.map(function (m) { return m.mid; });

    sendFrame({
      method: 'offer',
      sdp: pc.localDescription.sdp,
    });
    /* 取流期间如果已经收到 host_mute，上面会把 micOn 写成「有轨」。这里按记下的
       标记重新换轨，避免入会把 Host-muted 冲掉。 */
    /* A host_mute that arrived while media was being captured is overwritten
       when micOn is set from the new tracks. Re-apply it here so joining does
       not clear Host-muted. */
    if (session && (session.hostMutedAudio || session.hostMutedVideo)) {
      if (session.hostMutedAudio) {
        session.micOn = false;
        if (session.audioTrack) session.audioTrack.enabled = false;
      }
      if (session.hostMutedVideo) session.camOn = false;
      publishHostMuteTracks(!!session.hostMutedAudio, !!session.hostMutedVideo);
    }
  }

  /* ---------------- 屏幕共享 ---------------- */
  /* ---------------- Screen share ---------------- */

  /* 共享连接是会议之外按需建的第二条短命 RTCPeerConnection：一条视频 sendonly、
     零条或一条音频 sendonly、没有 DataChannel；会议连接不重新协商。共享画面与
     声音节点独立于 session.tiles，下一次 seat_update 不会把它们当座位窗格删掉。
     The share connection is an on-demand second short-lived RTCPeerConnection beside
     the meeting: one sendonly video, zero or one sendonly audio, no DataChannel; the
     meeting connection never renegotiates. Share picture and audio nodes are independent
     of session.tiles so the next seat_update cannot delete them as Seat tiles. */

  var SHARE_ICON_HTML = '<svg class="icon" viewBox="0 0 24 24" width="16" height="16" aria-hidden="true" fill="none" stroke="currentColor" stroke-width="1.8" stroke-linecap="round" stroke-linejoin="round"><path d="M3 16.5V6a2 2 0 0 1 2-2h14a2 2 0 0 1 2 2v12a2 2 0 0 1-2 2h-5"/><path d="M3 20.5h.01"/><path d="M3 17.5a3.5 3.5 0 0 1 3.5 3.5"/><path d="M3 14a7 7 0 0 1 7 7"/></svg>';

  var shareTxnSeq = 0;

  function nextShareTxn(prefix) {
    shareTxnSeq += 1;
    return prefix + shareTxnSeq;
  }

  function clearShareTimer() {
    if (session && session.shareTimer) {
      clearTimeout(session.shareTimer);
      session.shareTimer = null;
    }
  }

  /* 当前页面上显示的共享者：本地捕获一成功就立即算自己，不等服务端快照绕一圈；
     服务端快照确认后仍是同一个人。
     The sharer currently shown on the page: the local capture counts as self the
     moment it succeeds, without waiting for a round trip; once the server snapshot
     confirms it is still the same user. */
  function effectiveShareOwner() {
    if (!session) return '';
    if (session.shareLocalActive) return session.userID || '';
    return session.shareUserID || '';
  }

  /* 本页是否正在共享自己的屏幕：本地捕获进行中或服务端快照把自己记为共享者。
     所有「停止自己的共享」「切换停止按钮」的判断都走这里，不再各写一份。
     Whether this page is sharing its own screen: local capture is active or
     the server snapshot names this user as the sharer. Every check for
     stopping one's own share or switching the stop button goes through here. */
  function isOwnShareActive() {
    if (!session) return false;
    if (session.shareLocalActive) return true;
    return !!(session.userID && session.shareUserID === session.userID);
  }

  /* 从入会 Layout 里取 Share Slot 那对 mid。它 seat_id 为空、kind 为 share，
     既不进 seatMids 也不被当成 Seat。 */
  /* The Share Slot mid pair from the join Layout. Its seat_id is null and its kind is
     share, so it enters neither seatMids nor the Seat list. */
  function buildShareMidMap(layout) {
    var out = { videoMid: null, audioMid: null };
    if (!layout || !layout.mids) return out;
    layout.mids.forEach(function (m) {
      if (m.kind !== 'share') return;
      if (m.type === TYPE_VIDEO) out.videoMid = m.mid;
      else if (m.type === TYPE_AUDIO) out.audioMid = m.mid;
    });
    return out;
  }

  function shareMidsOf() {
    if (!session) return null;
    if (!session.shareMids) session.shareMids = buildShareMidMap(session.layout);
    return session.shareMids;
  }

  function isShareMid(mid) {
    var mids = shareMidsOf();
    return !!(mids && mid && (mid === mids.videoMid || mid === mids.audioMid));
  }

  /* 给共享按钮的 SVG 补统一的 .icon 类，避免各处各自做一次字符串替换。 */
  /* Adds the shared .icon class to an SVG string once instead of per call site. */
  function withIconClass(svg) {
    return svg.replace('<svg ', '<svg class="icon" ');
  }

  /* ---------------- 共享画面真全屏 ---------------- */
  /* ---------------- Real fullscreen for the share tile ---------------- */

  /* 浏览器真全屏的供应商前缀表：状态读取、请求/退出方法、能力开关与两类事件名都从
     这一张表派生，标准接口排在最前，随后 webkit / moz / ms。 */
  /* Vendor-prefixed fullscreen surfaces in one table: state reads, request/exit
     methods, the capability flag and both event families all derive from it; the
     standard API comes first, then webkit / moz / ms. */
  var SHARE_FULLSCREEN_VENDORS = [
    {
      elements: ['fullscreenElement'],
      request: ['requestFullscreen'],
      exit: ['exitFullscreen'],
      enabled: 'fullscreenEnabled',
      change: 'fullscreenchange',
      error: 'fullscreenerror'
    },
    {
      elements: ['webkitFullscreenElement', 'webkitCurrentFullScreenElement'],
      request: ['webkitRequestFullscreen', 'webkitRequestFullScreen'],
      exit: ['webkitExitFullscreen', 'webkitCancelFullScreen'],
      enabled: 'webkitFullscreenEnabled',
      change: 'webkitfullscreenchange',
      error: 'webkitfullscreenerror'
    },
    {
      elements: ['mozFullScreenElement'],
      request: ['mozRequestFullScreen'],
      exit: ['mozCancelFullScreen'],
      enabled: 'mozFullScreenEnabled',
      change: 'mozfullscreenchange',
      error: 'mozfullscreenerror'
    },
    {
      elements: ['msFullscreenElement'],
      request: ['msRequestFullscreen'],
      exit: ['msExitFullscreen'],
      enabled: 'msFullscreenEnabled',
      change: 'MSFullscreenChange',
      error: 'MSFullscreenError'
    }
  ];
  var SHARE_FULLSCREEN_CHANGE_EVENTS = SHARE_FULLSCREEN_VENDORS.map(function (vendor) {
    return vendor.change;
  });
  var SHARE_FULLSCREEN_ERROR_EVENTS = SHARE_FULLSCREEN_VENDORS.map(function (vendor) {
    return vendor.error;
  });

  function shareFullscreenVendorWithElement() {
    for (var i = 0; i < SHARE_FULLSCREEN_VENDORS.length; i++) {
      var names = SHARE_FULLSCREEN_VENDORS[i].elements;
      for (var j = 0; j < names.length; j++) {
        if (document[names[j]]) return SHARE_FULLSCREEN_VENDORS[i];
      }
    }
    return null;
  }

  function shareFullscreenElement() {
    var vendor = shareFullscreenVendorWithElement();
    if (!vendor) return null;
    for (var i = 0; i < vendor.elements.length; i++) {
      if (document[vendor.elements[i]]) return document[vendor.elements[i]];
    }
    return null;
  }

  function shareFullscreenFirstMethod(target, names) {
    for (var i = 0; i < names.length; i++) {
      if (typeof target[names[i]] === 'function') return names[i];
    }
    return '';
  }

  function shareFullscreenRequestMethod(element) {
    if (!element) return '';
    for (var i = 0; i < SHARE_FULLSCREEN_VENDORS.length; i++) {
      var method = shareFullscreenFirstMethod(element, SHARE_FULLSCREEN_VENDORS[i].request);
      if (method) return method;
    }
    return '';
  }

  function shareFullscreenExitMethod() {
    /* 现代浏览器通常有标准 document.exitFullscreen，但旧 Safari 等只用前缀接口，
       没有标准方法；按当前全屏元素来自哪组接口选退出入口，再逐组兜底。 */
    /* Modern browsers usually expose the standard document.exitFullscreen, but older
       Safari and similar only ship a prefixed API; pick the exit entry from the group
       that supplied the active fullscreen element, then fall back group by group. */
    var active = shareFullscreenVendorWithElement();
    if (active) {
      var method = shareFullscreenFirstMethod(document, active.exit);
      if (method) return method;
    }
    for (var i = 0; i < SHARE_FULLSCREEN_VENDORS.length; i++) {
      var fallback = shareFullscreenFirstMethod(document, SHARE_FULLSCREEN_VENDORS[i].exit);
      if (fallback) return fallback;
    }
    return '';
  }

  function shareFullscreenDisabled() {
    for (var i = 0; i < SHARE_FULLSCREEN_VENDORS.length; i++) {
      if (document[SHARE_FULLSCREEN_VENDORS[i].enabled] === false) return true;
    }
    return false;
  }

  function isShareFullscreen() {
    if (!session || !session.shareTile || !session.shareTile.element) return false;
    var active = shareFullscreenElement();
    return !!(active && (active === session.shareTile.element ||
      session.shareTile.element.contains(active)));
  }

  function exitShareFullscreenIfOwned() {
    if (!isShareFullscreen()) return;
    var method = shareFullscreenExitMethod();
    if (!method) return;
    try {
      var result = document[method]();
      if (result && typeof result.then === 'function') result.catch(function () {});
    } catch (err) {
      webroomLog('warn', 'share fullscreen exit failed', { message: err && err.message });
    }
  }

  var shareFullscreenPendingCleanup = null;

  function requestShareFullscreen() {
    if (!session || !session.shareTile || !session.shareTile.element) return;
    var tile = session.shareTile;
    var method = shareFullscreenRequestMethod(tile.element);
    if (!method || shareFullscreenDisabled()) {
      /* 没有可用的全屏入口或浏览器明确说全屏被禁用：退回既有网页内放大。 */
      /* No usable fullscreen entry or the browser says fullscreen is disabled: fall back
         to the existing in-page zoom. */
      enterShareZoom();
      renderLayout();
      return;
    }
    if (shareFullscreenPendingCleanup) shareFullscreenPendingCleanup();
    var finished = false;
    function cleanup() {
      SHARE_FULLSCREEN_ERROR_EVENTS.forEach(function (type) {
        document.removeEventListener(type, onError);
      });
      SHARE_FULLSCREEN_CHANGE_EVENTS.forEach(function (type) {
        document.removeEventListener(type, onFullscreenChange);
      });
      if (shareFullscreenPendingCleanup === cleanup) shareFullscreenPendingCleanup = null;
    }
    function fail() {
      if (finished) return;
      finished = true;
      cleanup();
      if (!session || session.shareTile !== tile) return;
      /* 旧前缀接口没有 Promise 时靠 fullscreenerror（及厂商前缀事件）告知失败：
         和拒绝、同步抛错一样退回网页内放大兜底。 */
      /* Legacy prefixed APIs without a Promise report failure through fullscreenerror
         (and the prefixed events): fall back to in-page zoom like a rejection or a
         synchronous throw does. */
      webroomLog('warn', 'share fullscreen error event', {});
      enterShareZoom();
      renderLayout();
    }
    function onError() {
      fail();
    }
    function onFullscreenChange() {
      if (finished) return;
      if (!session || session.shareTile !== tile) {
        finished = true;
        cleanup();
        return;
      }
      if (isShareFullscreen()) {
        finished = true;
        cleanup();
      }
    }
    SHARE_FULLSCREEN_ERROR_EVENTS.forEach(function (type) {
      document.addEventListener(type, onError);
    });
    SHARE_FULLSCREEN_CHANGE_EVENTS.forEach(function (type) {
      document.addEventListener(type, onFullscreenChange);
    });
    shareFullscreenPendingCleanup = cleanup;
    var result;
    try {
      result = tile.element[method]();
    } catch (err) {
      webroomLog('warn', 'share fullscreen request failed', { message: err && err.message });
      finished = true;
      cleanup();
      enterShareZoom();
      renderLayout();
      return;
    }
    if (result && typeof result.then === 'function') {
      result.then(function () {
        if (finished) return;
        finished = true;
        cleanup();
        if (!session || session.shareTile !== tile) return;
        paintShareFullscreenButton();
      }, function (err) {
        if (finished) return;
        finished = true;
        cleanup();
        if (!session || session.shareTile !== tile) return;
        webroomLog('warn', 'share fullscreen rejected', { message: err && err.message });
        /* 浏览器拒绝（例如嵌在 iframe 里没有 allowfullscreen）：退回网页内放大兜底。 */
        /* The browser refused (for example an iframe without allowfullscreen): fall back
           to in-page zoom. */
        enterShareZoom();
        renderLayout();
      });
    } else {
      if (isShareFullscreen()) {
        finished = true;
        cleanup();
      }
      paintShareFullscreenButton();
    }
  }

  /* ---------------- 共享画面缩放平移 ---------------- */
  /* ---------------- Share zoom and pan ---------------- */

  /* 缩放状态是「倍率 + 相对中心的平移像素」，以 CSS transform 落在共享 video 节点上。
     平移边界按 object-fit: contain 后实际画面尺寸与元素盒算：画面内容不会被拖到
     完全离开可视区；非 16:9 内容有留白，边界比元素盒窄。 */
  /* Zoom state is "scale plus translation in pixels from the centre", applied as a CSS
     transform on the share video node. Pan bounds use the actual picture size after
     object-fit: contain and the element box: picture content can never be dragged
     completely out of view, and non-16:9 content's letterboxing narrows the bounds
     relative to the element box. */
  function sharePictureSize(video, width, height) {
    var contentWidth = width;
    var contentHeight = height;
    if (video && video.videoWidth > 0 && video.videoHeight > 0 && width > 0 && height > 0) {
      var videoAspect = video.videoWidth / video.videoHeight;
      if (videoAspect > width / height) {
        contentWidth = width;
        contentHeight = width / videoAspect;
      } else {
        contentHeight = height;
        contentWidth = height * videoAspect;
      }
    }
    return { width: contentWidth, height: contentHeight };
  }

  function clampSharePan(tile, scale, x, y) {
    var video = tile.video;
    var width = video ? (video.clientWidth || 0) : 0;
    var height = video ? (video.clientHeight || 0) : 0;
    if ((!width || !height) && tile.element) {
      var rect = tile.element.getBoundingClientRect();
      width = rect.width;
      height = rect.height;
    }
    var content = sharePictureSize(video, width, height);
    var maxX = Math.max(0, (scale * content.width - width) / 2);
    var maxY = Math.max(0, (scale * content.height - height) / 2);
    return {
      x: Math.max(-maxX, Math.min(maxX, x)),
      y: Math.max(-maxY, Math.min(maxY, y))
    };
  }

  function applyShareZoomTransform(eased) {
    if (!session || !session.shareTile) return;
    var tile = session.shareTile;
    var video = tile.video;
    if (!video) return;
    var scale = tile.zoomScale || 1;
    var clamped = clampSharePan(tile, scale, tile.zoomX || 0, tile.zoomY || 0);
    tile.zoomX = clamped.x;
    tile.zoomY = clamped.y;
    if (video.classList) video.classList.toggle('share-zoom-ease', !!eased);
    if (scale === 1 && clamped.x === 0 && clamped.y === 0) {
      video.style.transform = 'none';
    } else {
      video.style.transform = 'translate(' + clamped.x + 'px, ' +
        clamped.y + 'px) scale(' + scale + ')';
    }
  }

  function resetShareZoomState() {
    if (!session || !session.shareTile) return;
    var tile = session.shareTile;
    tile.zoomScale = 1;
    tile.zoomX = 0;
    tile.zoomY = 0;
    tile.zoomDrag = null;
    tile.zoomPinch = null;
    tile.zoomLastTap = null;
    if (tile.zoomSuppressTimer) {
      clearTimeout(tile.zoomSuppressTimer);
      tile.zoomSuppressTimer = null;
    }
    if (tile.element) delete tile.element.dataset.dragged;
    applyShareZoomTransform(false);
  }

  function clampShareZoomScale(scale) {
    return Math.max(SHARE_ZOOM_MIN, Math.min(SHARE_ZOOM_MAX, scale));
  }

  function zoomShareAt(clientX, clientY, nextScale, eased) {
    if (!session || !session.shareTile) return;
    var tile = session.shareTile;
    var scale = tile.zoomScale || 1;
    var target = clampShareZoomScale(nextScale);
    if (target <= SHARE_ZOOM_MIN) {
      tile.zoomScale = 1;
      tile.zoomX = 0;
      tile.zoomY = 0;
      applyShareZoomTransform(eased);
      return;
    }
    if (Math.abs(target - scale) < 1e-6) return;
    var rect = tile.element.getBoundingClientRect();
    var px = clientX - (rect.left + rect.width / 2);
    var py = clientY - (rect.top + rect.height / 2);
    var tx = tile.zoomX || 0;
    var ty = tile.zoomY || 0;
    var ratio = target / scale;
    var nx = px - (px - tx) * ratio;
    var ny = py - (py - ty) * ratio;
    var clamped = clampSharePan(tile, target, nx, ny);
    tile.zoomScale = target;
    tile.zoomX = clamped.x;
    tile.zoomY = clamped.y;
    applyShareZoomTransform(eased);
  }

  function toggleShareZoomAt(clientX, clientY) {
    if (!session || !session.shareTile) return;
    var tile = session.shareTile;
    if ((tile.zoomScale || 1) > SHARE_ZOOM_MIN) {
      tile.zoomScale = 1;
      tile.zoomX = 0;
      tile.zoomY = 0;
      applyShareZoomTransform(true);
      return;
    }
    zoomShareAt(clientX, clientY, SHARE_ZOOM_DOUBLE_CLICK_SCALE, true);
  }

  function setSharePan(x, y, eased) {
    if (!session || !session.shareTile) return;
    var tile = session.shareTile;
    var clamped = clampSharePan(tile, tile.zoomScale || 1, x, y);
    tile.zoomX = clamped.x;
    tile.zoomY = clamped.y;
    applyShareZoomTransform(eased);
  }

  /* 拖拽超过阈值后的点击必须被吃掉，否则底条里的 Share 会被这次拖拽顺带提回大窗。
     标记除了被下一次点击消费，还在下一轮任务清掉：触屏拖动已经被 preventDefault 时
     浏览器通常不会再合成 click，标记不能留到之后的独立 tap 把那次点击吞掉。 */
  /* A click after a drag past the threshold has to be swallowed, or dragging Share in
     the strip would incidentally promote it. Besides being consumed by the next click,
     the flag clears on the next task: a preventDefault-ed touch drag usually synthesizes
     no click, and a stale flag must not swallow a later independent tap. */
  function suppressFollowingTileClick(element) {
    if (!element) return;
    element.dataset.dragged = '1';
    if (!session || !session.shareTile) return;
    var tile = session.shareTile;
    if (tile.zoomSuppressTimer) clearTimeout(tile.zoomSuppressTimer);
    tile.zoomSuppressTimer = setTimeout(function () {
      tile.zoomSuppressTimer = null;
      if (element.dataset.dragged === '1') delete element.dataset.dragged;
    }, 0);
  }

  function touchDistance(a, b) {
    var dx = a.clientX - b.clientX;
    var dy = a.clientY - b.clientY;
    return Math.sqrt(dx * dx + dy * dy);
  }

  function touchMidpoint(a, b, rect) {
    return {
      x: (a.clientX + b.clientX) / 2 - (rect.left + rect.width / 2),
      y: (a.clientY + b.clientY) / 2 - (rect.top + rect.height / 2)
    };
  }

  /* 拖拽的阈值与平移换算在这里统一处理，指针拖拽和单指触摸拖拽共用一份。 */
  /* The drag threshold and pan update live here once, shared by pointer drags and
     one-finger touch drags. */
  function advanceShareDrag(drag, clientX, clientY) {
    var dx = clientX - drag.x0;
    var dy = clientY - drag.y0;
    if (drag.lastX !== undefined) {
      drag.lastX = clientX;
      drag.lastY = clientY;
    }
    if (!drag.moved && Math.abs(dx) + Math.abs(dy) > SHARE_ZOOM_DRAG_THRESHOLD) {
      drag.moved = true;
    }
    if (!drag.moved) return false;
    setSharePan(drag.tx0 + dx, drag.ty0 + dy, false);
    return true;
  }

  function wireShareZoomGestures(tile, element) {
    var lastTouchDoubleTapAt = 0;

    function gestureAllowed(event) {
      if (!session || !session.shareTile || session.shareTile !== tile) return false;
      /* 手势起点落在悬浮层上的一律忽略：点停止、画质、录制、静音不触发缩放。 */
      /* A gesture starting on the hover overlay is ignored: stop, quality, record and
         mute clicks never turn into zoom gestures. */
      if (event.target && event.target.closest &&
          event.target.closest('.share-overlay')) return false;
      return true;
    }

    element.addEventListener('dblclick', function (event) {
      if (!gestureAllowed(event)) return;
      /* 触屏双 tap 已由 touchend 处理，忽略随后可能合成的鼠标 dblclick。 */
      /* Touch double taps are handled at touchend; ignore the compatibility mouse
         dblclick a browser may synthesize afterwards. */
      if (Date.now() - lastTouchDoubleTapAt < SHARE_TOUCH_MOUSE_GUARD_MS) return;
      event.preventDefault();
      toggleShareZoomAt(event.clientX, event.clientY);
    });

    element.addEventListener('wheel', function (event) {
      if (!gestureAllowed(event)) return;
      event.preventDefault();
      var scale = tile.zoomScale || 1;
      var factor = Math.exp(-event.deltaY * SHARE_ZOOM_WHEEL_SENSITIVITY);
      var clamped = clampShareZoomScale(scale * factor);
      zoomShareAt(event.clientX, event.clientY, clamped, false);
    }, { passive: false });

    element.addEventListener('pointerdown', function (event) {
      if (!gestureAllowed(event)) return;
      if (event.pointerType === 'touch') return;
      if (event.button !== undefined && event.button !== 0) return;
      if ((tile.zoomScale || 1) <= SHARE_ZOOM_MIN) return;
      tile.zoomDrag = {
        source: 'pointer',
        pointerId: event.pointerId,
        x0: event.clientX,
        y0: event.clientY,
        tx0: tile.zoomX || 0,
        ty0: tile.zoomY || 0,
        moved: false,
        element: element
      };
      try { element.setPointerCapture(event.pointerId); } catch (err) {}
    });

    function beginPinch(touches) {
      var a = touches[0];
      var b = touches[1];
      if (!a || !b) return;
      var rect = element.getBoundingClientRect();
      var mid = touchMidpoint(a, b, rect);
      var scale = tile.zoomScale || 1;
      var tx = tile.zoomX || 0;
      var ty = tile.zoomY || 0;
      var dist = touchDistance(a, b);
      if (!(dist > 0)) dist = 1;
      tile.zoomPinch = {
        dist: dist,
        scale: scale,
        anchorX: (mid.x - tx) / scale,
        anchorY: (mid.y - ty) / scale,
        moved: false
      };
      tile.zoomDrag = null;
      tile.zoomLastTap = null;
    }

    element.addEventListener('touchstart', function (event) {
      if (!gestureAllowed(event)) return;
      var touches = event.touches || [];
      if (touches.length >= 2) {
        if (event.cancelable) event.preventDefault();
        beginPinch(touches);
        return;
      }
      if (touches.length === 1) {
        var touch = touches[0];
        tile.zoomPinch = null;
        tile.zoomDrag = {
          source: 'touch',
          touchId: touch.identifier,
          x0: touch.clientX,
          y0: touch.clientY,
          lastX: touch.clientX,
          lastY: touch.clientY,
          tx0: tile.zoomX || 0,
          ty0: tile.zoomY || 0,
          moved: false
        };
      }
    }, { passive: false });

    element.addEventListener('touchmove', function (event) {
      if (!gestureAllowed(event)) return;
      var touches = event.touches || [];
      if (tile.zoomPinch && touches.length >= 2) {
        if (event.cancelable) event.preventDefault();
        var a = touches[0];
        var b = touches[1];
        var dist = touchDistance(a, b);
        var nextScale = clampShareZoomScale(
          tile.zoomPinch.scale * (dist / tile.zoomPinch.dist));
        var rect = element.getBoundingClientRect();
        var mid = touchMidpoint(a, b, rect);
        var nx = mid.x - tile.zoomPinch.anchorX * nextScale;
        var ny = mid.y - tile.zoomPinch.anchorY * nextScale;
        if (nextScale <= SHARE_ZOOM_MIN) {
          nextScale = 1;
          nx = 0;
          ny = 0;
        }
        var clamped = clampSharePan(tile, nextScale, nx, ny);
        tile.zoomScale = nextScale;
        tile.zoomX = clamped.x;
        tile.zoomY = clamped.y;
        tile.zoomPinch.moved = true;
        applyShareZoomTransform(false);
        return;
      }
      if (!tile.zoomDrag || tile.zoomDrag.source !== 'touch' || touches.length < 1) return;
      var touch = null;
      for (var i = 0; i < touches.length; i++) {
        if (touches[i].identifier === tile.zoomDrag.touchId) {
          touch = touches[i];
          break;
        }
      }
      if (!touch) touch = touches[0];
      if (advanceShareDrag(tile.zoomDrag, touch.clientX, touch.clientY)) {
        if (event.cancelable) event.preventDefault();
      }
    }, { passive: false });

    function endTouch(event, canceled) {
      if (!gestureAllowed(event)) return;
      var touches = event.touches || [];
      var changed = event.changedTouches || [];
      if (tile.zoomPinch) {
        if (touches.length >= 2) {
          beginPinch(touches);
          return;
        }
        var pinch = tile.zoomPinch;
        tile.zoomPinch = null;
        if (pinch.moved && !canceled) suppressFollowingTileClick(element);
        if (touches.length === 1) {
          var remaining = touches[0];
          tile.zoomDrag = {
            source: 'touch',
            touchId: remaining.identifier,
            x0: remaining.clientX,
            y0: remaining.clientY,
            lastX: remaining.clientX,
            lastY: remaining.clientY,
            tx0: tile.zoomX || 0,
            ty0: tile.zoomY || 0,
            moved: true
          };
        }
        tile.zoomLastTap = null;
        return;
      }
      if (!tile.zoomDrag || tile.zoomDrag.source !== 'touch') return;
      if (touches.length > 0) return;
      var drag = tile.zoomDrag;
      tile.zoomDrag = null;
      if (drag.moved) {
        if (!canceled) suppressFollowingTileClick(element);
        tile.zoomLastTap = null;
        return;
      }
      if (canceled) return;
      var end = changed.length ? changed[0] : { clientX: drag.lastX, clientY: drag.lastY };
      var x = end.clientX !== undefined ? end.clientX : drag.lastX;
      var y = end.clientY !== undefined ? end.clientY : drag.lastY;
      var now = Date.now();
      var last = tile.zoomLastTap;
      if (last && now - last.time <= SHARE_ZOOM_DOUBLE_TAP_MS &&
          Math.abs(x - last.x) + Math.abs(y - last.y) <= SHARE_ZOOM_DOUBLE_TAP_DISTANCE) {
        tile.zoomLastTap = null;
        lastTouchDoubleTapAt = now;
        toggleShareZoomAt(x, y);
        return;
      }
      tile.zoomLastTap = { time: now, x: x, y: y };
    }

    element.addEventListener('touchend', function (event) {
      endTouch(event, false);
    }, { passive: false });
    element.addEventListener('touchcancel', function (event) {
      endTouch(event, true);
    }, { passive: false });
  }

  function ensureShareElements() {
    if (!session) return;
    if (!session.shareAudio) {
      var audio = document.createElement('audio');
      audio.autoplay = true;
      audio.hidden = true;
      audio.className = 'share-audio';
      audio.setAttribute('data-share-audio', '1');
      /* 挂到会议屏而不是窗格节点里：共享画面缩到底条或切成网格时，声音元素不被搬走。 */
      /* Attached to the meeting screen rather than a tile: shrinking to the strip or
         switching to the grid never moves the audio element away. */
      meetingScreen.appendChild(audio);
      session.shareAudio = audio;
    }
    if (!session.shareTile) {
      var element = document.createElement('div');
      element.className = 'tile share-tile';
      element.dataset.mid = 'share';
      element.setAttribute('data-share', '1');

      var video = document.createElement('video');
      video.autoplay = true;
      video.playsInline = true;
      /* 共享画面统一静音：本地预览不听自己的捕获声，远端声音走独立隐藏 audio 元素。 */
      /* The share picture is always muted: local preview never plays its own capture,
         and remote sound uses the separate hidden audio element. */
      video.muted = true;
      element.appendChild(video);

      var hint = document.createElement('span');
      hint.className = 'tile-hint share-hint';
      element.appendChild(hint);

      var label = document.createElement('span');
      label.className = 'share-label';
      element.appendChild(label);

      /* 共享操作只在共享画面悬浮或焦点进入时出现；文字信息（谁在共享、是否就绪）
         仍由左下角标签与中央占位承担，不重复一份。 */
      /* Share actions appear only while the shared picture is hovered or holds focus;
         the who/ready text stays on the corner label and centre placeholder. */
      var actions = document.createElement('div');
      actions.id = 'share-overlay';
      actions.className = 'share-overlay';
      actions.hidden = true;

      var stopButton = document.createElement('button');
      stopButton.type = 'button';
      stopButton.id = 'share-overlay-stop';
      stopButton.className = 'share-overlay-stop';
      stopButton.hidden = true;
      stopButton.innerHTML = withIconClass(UI_ICONS.stop) +
        '<span class="rail-text">停止共享</span>';
      stopButton.setAttribute('aria-label', '停止共享');
      stopButton.title = '停止共享';
      stopButton.addEventListener('click', function (event) {
        event.preventDefault();
        event.stopPropagation();
        if (!session) return;
        var owner = effectiveShareOwner();
        if (!owner) return;
        if (owner === session.userID) {
          stopOwnShareFromUi();
          return;
        }
        if (!isSessionHost()) return;
        if (session.shareUserID !== owner) return;
        var stopTxn = nextShareTxn('host-share-stop-');
        session.hostShareStopTxn = stopTxn;
        sendFrame({
          method: 'host_share_stop',
          transaction_id: stopTxn,
          user_id: owner
        });
      });
      actions.appendChild(stopButton);

      var recordButton = document.createElement('button');
      recordButton.type = 'button';
      recordButton.id = 'share-overlay-record';
      recordButton.className = 'share-overlay-record';
      recordButton.hidden = true;
      recordButton.addEventListener('click', function (event) {
        event.preventDefault();
        event.stopPropagation();
        if (!session || !isSessionHost()) return;
        if (!session.ws || session.ws.readyState !== WebSocket.OPEN) return;
        if (session.recordingShare) {
          if (!session.recordingUserID) return;
          sendFrame({ method: 'record_stop', user_id: session.recordingUserID });
          return;
        }
        var seq = (session.shareRecordSeq = (session.shareRecordSeq || 0) + 1);
        var txn = 'share-record-' + seq;
        session.shareRecordTxn = txn;
        sendFrame({ method: 'record_start', share: true, transaction_id: txn });
      });
      actions.appendChild(recordButton);

      /* 静音共享声音只给非共享者用：本端开关，翻自己这端的隐藏 audio 元素，
         不发任何帧。共享者的本地预览从不播共享声，按钮对他是空的，由
         renderShareActions 隐藏。 */
      /* The mute-share-sound button is for viewers only: a local switch that
         flips this page's hidden audio element and sends no frames. The
         sharer's local preview never plays its own capture, so the button is
         empty for them and renderShareActions keeps it hidden. */
      var muteButton = document.createElement('button');
      muteButton.type = 'button';
      muteButton.id = 'share-overlay-mute';
      muteButton.className = 'share-overlay-mute';
      muteButton.hidden = true;
      muteButton.addEventListener('click', function (event) {
        event.preventDefault();
        event.stopPropagation();
        toggleShareAudioMuted();
      });
      actions.appendChild(muteButton);

      /* 共享画质只给共享者：三档菜单复用底栏设备菜单的 openMenu，选档走共享
         sender 的编码参数，不重开采集、不动 SDP；观看者看不到这个入口。 */
      /* The share quality menu is for the sharer only: the three-tier menu
         reuses the dock device menus' openMenu, a pick writes the share
         sender's encoding parameters, and neither the capture nor the SDP
         moves; viewers get no entry. */
      var resolutionButton = document.createElement('button');
      resolutionButton.type = 'button';
      resolutionButton.id = 'share-overlay-resolution';
      resolutionButton.className = 'share-overlay-resolution';
      resolutionButton.hidden = true;
      resolutionButton.innerHTML = withIconClass(UI_ICONS.tier) +
        '<span class="rail-text share-overlay-resolution-text">分辨率</span>';
      resolutionButton.setAttribute('aria-label', '分辨率');
      resolutionButton.title = '分辨率';
      resolutionButton.setAttribute('aria-haspopup', 'listbox');
      resolutionButton.addEventListener('click', function (event) {
        event.preventDefault();
        event.stopPropagation();
        openMenu(resolutionButton, resolutionSelect);
      });
      actions.appendChild(resolutionButton);

      var resolutionSelect = document.createElement('select');
      resolutionSelect.id = 'select-share-resolution';
      resolutionSelect.hidden = true;
      SHARE_TIERS.forEach(function (tier) {
        var option = document.createElement('option');
        option.value = tier.id;
        option.textContent = tier.label;
        resolutionSelect.appendChild(option);
      });
      resolutionSelect.addEventListener('change', function () {
        applyShareTier(resolutionSelect.value);
      });
      actions.appendChild(resolutionSelect);

      /* 放大按钮先请求浏览器真全屏（全屏对象是共享画面所在的格子，悬浮按钮也在里面），
         被拒或不可用时退回网页内放大；页内放大中再点同一按钮退出页内模式。 */
      /* The enlarge button first asks for real browser fullscreen on the share tile
         itself (the hover controls live inside it); a refusal or missing API falls back
         to in-page zoom, and clicking it again while in-page zoomed leaves that mode. */
      var fullscreenButton = document.createElement('button');
      fullscreenButton.type = 'button';
      fullscreenButton.id = 'share-overlay-fullscreen';
      fullscreenButton.className = 'share-overlay-fullscreen';
      fullscreenButton.addEventListener('click', function (event) {
        event.preventDefault();
        event.stopPropagation();
        if (!session || !effectiveShareOwner()) return;
        if (isShareFullscreen()) {
          exitShareFullscreenIfOwned();
          return;
        }
        if (session.shareZoom) {
          exitShareZoom();
          renderLayout();
          return;
        }
        requestShareFullscreen();
      });
      actions.appendChild(fullscreenButton);
      element.appendChild(actions);

      grid.appendChild(element);
      session.shareTile = {
        element: element, video: video, hint: hint, label: label,
        actions: actions, stopButton: stopButton, recordButton: recordButton,
        muteButton: muteButton,
        resolutionButton: resolutionButton, resolutionSelect: resolutionSelect,
        fullscreenButton: fullscreenButton,
        videoStream: null,
        zoomScale: 1, zoomX: 0, zoomY: 0,
        zoomDrag: null, zoomPinch: null, zoomLastTap: null, zoomSuppressTimer: null
      };
      wireShareZoomGestures(session.shareTile, element);
    }
  }

  function detachShareTileMedia() {
    if (!session) return;
    if (session.shareTile) {
      if (session.shareTile.video) {
        try { session.shareTile.video.pause(); } catch (err) { /* 未播放；not playing */ }
        session.shareTile.video.srcObject = null;
      }
      session.shareTile.videoStream = null;
    }
    if (session.shareAudio) {
      try { session.shareAudio.pause(); } catch (err) { /* 未播放；not playing */ }
      session.shareAudio.srcObject = null;
    }
    /* 结束或换人时只摘掉节点上的画面和声音。共享那对接收轨还留在
       remoteStreams 里：会议连接不会为同一条 transceiver 再发一次 ontrack，
       删掉缓存之后下一路共享就挂不回去。上一路的画面已经从节点上拿掉，
       不会继续显示。 */
    /* When a share ends or changes hands, only the picture and sound leave the
       nodes. The two receive tracks reserved for sharing stay in remoteStreams:
       the meeting connection does not fire ontrack again for the same
       transceiver, so dropping the cache would leave the next share unable to
       attach. The previous picture is already gone from the nodes, so it cannot
       keep showing. */
  }

  function removeShareElements() {
    if (!session) return;
    /* 先记下当前菜单是不是这块即将拆掉的共享节点打开的。拆完节点后
       shareTile 已空，再判断就对不上原画质菜单。 */
    /* Record whether the current menu was opened by the share node about to
       leave. After the nodes are gone shareTile is empty, so the check would
       miss the original quality menu. */
    var shareOpenedMenu = !!(menuOpener && session.shareTile && session.shareTile.element
      && session.shareTile.element.contains(menuOpener));
    exitShareFullscreenIfOwned();
    detachShareTileMedia();
    if (session.shareTile) {
      if (session.shareTile.element && session.shareTile.element.parentNode) {
        session.shareTile.element.parentNode.removeChild(session.shareTile.element);
      }
      session.shareTile = null;
    }
    if (session.shareAudio) {
      if (session.shareAudio.parentNode) session.shareAudio.parentNode.removeChild(session.shareAudio);
      session.shareAudio = null;
    }
    /* 共享画质菜单挂在会议屏上，节点拆掉后若还开着会浮在原坐标。底栏菜单的
       打开按钮不在共享节点里，这次拆除不动它。 */
    /* The share quality menu lives on the meeting screen, so if it stays open
       after the nodes leave it floats at the old coordinates. Dock menu opener
       buttons are not inside the share node, so this teardown leaves them alone. */
    if (shareOpenedMenu) closeMenu();
  }

  function playIfPaused(element) {
    if (!element || !element.paused) return;
    try {
      var played = element.play();
      if (played && played.catch) played.catch(function () { /* 交给浏览器策略；left to browser policy */ });
    } catch (err) { /* 播放被拒；play rejected */ }
  }

  function syncShareMedia(owner) {
    if (!session || !session.shareTile) return;
    var tile = session.shareTile;
    var isLocalView = !!session.shareLocalActive && owner === session.userID;
    tile.label.textContent = owner === session.userID ? '你的屏幕' : owner + '的屏幕';

    var mids = shareMidsOf();
    var videoTrack = null;
    if (isLocalView) {
      videoTrack = session.shareVideoTrack || null;
    } else if (mids && mids.videoMid) {
      var remote = session.remoteStreams[mids.videoMid];
      if (remote && remote.getVideoTracks) videoTrack = remote.getVideoTracks()[0] || null;
    }
    /* 本地捕获立刻出画；远端必须等共享源就绪（share_resolved）且拿到视频轨。 */
    /* Local capture shows at once; remote waits for share_resolved and a video track. */
    var ready = isLocalView ? !!videoTrack : (!!session.shareResolved && !!videoTrack);
    if (ready && videoTrack) {
      if (!tile.videoStream || tile.videoStream.getVideoTracks()[0] !== videoTrack) {
        tile.videoStream = new MediaStream([videoTrack]);
      }
      if (tile.video.srcObject !== tile.videoStream) tile.video.srcObject = tile.videoStream;
      tile.video.muted = true;
      tile.video.hidden = false;
      playIfPaused(tile.video);
      tile.hint.hidden = true;
      tile.hint.textContent = '';
      tile.element.classList.remove('waiting');
    } else {
      if (tile.video.srcObject) tile.video.srcObject = null;
      tile.videoStream = null;
      tile.video.hidden = true;
      tile.hint.hidden = false;
      tile.hint.textContent = '正在接入共享…';
      tile.element.classList.add('waiting');
    }

    if (session.shareAudio) {
      var audioStream = null;
      if (!isLocalView && mids && mids.audioMid) {
        var remoteAudio = session.remoteStreams[mids.audioMid];
        if (remoteAudio && remoteAudio.getAudioTracks && remoteAudio.getAudioTracks().length) {
          audioStream = remoteAudio;
        }
      }
      if (audioStream) {
        if (session.shareAudio.srcObject !== audioStream) session.shareAudio.srcObject = audioStream;
        session.shareAudio.hidden = true;
        /* 静音属于本端：观看者自己关掉的共享声音，重挂回放时保持关着。 */
        /* The mute belongs to this end: a share sound the viewer turned off stays
           off when the stream is re-attached. */
        session.shareAudio.muted = !!session.shareAudioMuted;
        playIfPaused(session.shareAudio);
        /* 轨的 unmute 只当「包到了，马上查一次」的提示，判定本身永远由包计数
           轮询给出——unmute 自己粘滞，不能当判据。同一条接收轨跨共享复用
           （mid 稳定），标记防止重复挂监听。 */
        /* The track's unmute is only a "packets may have arrived, check now"
           nudge; the verdict always comes from the packet-count poll — unmute
           itself is sticky and cannot be the judge. The same receiver track is
           reused across shares (the mid is stable), so a flag keeps the listener
           single. */
        var shareAudioTrack = audioStream.getAudioTracks()[0];
        if (shareAudioTrack && !shareAudioTrack.__shareAudioWatched) {
          shareAudioTrack.__shareAudioWatched = true;
          shareAudioTrack.addEventListener('unmute', function () {
            if (session) pollShareAudioFlowing();
          });
        }
      } else {
        if (session.shareAudio.srcObject) session.shareAudio.srcObject = null;
        try { session.shareAudio.pause(); } catch (err) { /* 未播放；not playing */ }
      }
    }
  }

  /* 共享画面悬浮层。有 Share 时对所有观看者都显示：放大/退出全屏按钮人人都能用；
     共享者本人和 Host 另有「停止共享」，Host 另见「录制共享」/「停止录制」。 */
  /* The share overlay. While a Share is active every viewer gets it: the zoom/exit button
     is for everyone; the sharer and the Host also get 「停止共享」, and the Host gets the
     record control. */
  function paintShareRecordButton(recording) {
    if (!session || !session.shareTile || !session.shareTile.recordButton) return;
    var button = session.shareTile.recordButton;
    var text = recording ? '停止录制' : '录制共享';
    button.innerHTML = withIconClass(recording ? UI_ICONS.stop : UI_ICONS.record) +
      '<span class="rail-text share-overlay-record-text">' + text + '</span>';
    button.setAttribute('aria-label', text);
    button.title = text;
  }

  /* 清空录制按钮的内容与状态；非 Host 页连按钮内容都不留。 */
  /* Clears the record button content and state; a non-Host page keeps none of it. */
  function clearShareRecordButton() {
    if (!session || !session.shareTile || !session.shareTile.recordButton) return;
    var button = session.shareTile.recordButton;
    button.innerHTML = '';
    button.removeAttribute('aria-label');
    button.removeAttribute('title');
  }

  /* 共享放大按钮的图标与文字跟着真实全屏或页内放大走；同一按钮负责进入与退出。 */
  /* The zoom button's icon and words follow real fullscreen or in-page zoom; the same
     button enters and exits. */
  function paintShareFullscreenButton() {
    if (!session || !session.shareTile || !session.shareTile.fullscreenButton) return;
    var button = session.shareTile.fullscreenButton;
    var zoomed = isShareFullscreen() || !!session.shareZoom;
    var text = zoomed ? '退出全屏' : '全屏';
    button.innerHTML = withIconClass(zoomed ? UI_ICONS.fullscreenExit : UI_ICONS.fullscreen) +
      '<span class="rail-text share-overlay-fullscreen-text">' + text + '</span>';
    button.setAttribute('aria-label', text);
    button.title = text;
    button.setAttribute('aria-pressed', zoomed ? 'true' : 'false');
  }

  /* 共享声音的轮询间隔：包计数隔两三秒比一次，就够分辨「还在收包」与「停在
     旧值」，再快只是把 getStats 的开销白花。 */
  /* The share audio poll cadence: comparing the packet count every two to three
     seconds is enough to tell "still flowing" from "frozen at the old value";
     anything faster just spends getStats calls for nothing. */
  var SHARE_AUDIO_POLL_MS = 2000;

  /* 观看端怎么知道共享带了声音：数音频接收器真实收到的 RTP 包。WebRTC 的两个
     现成信号都不够格——「有音轨」不行，协商一完成每条接收槽就挂着一条占位轨；
     「轨的 muted」也不行，浏览器把断流翻回 muted 的时机没有保证，上一路共享
     留下的状态会粘到下一路上。包计数不会说谎：带声共享持续增长，纯视频共享
     停在旧值。getStats 读不到时维持上一次的判定。 */
  /* How a viewer knows the share carries sound: count the RTP packets the audio
     receiver actually got. Neither ready-made WebRTC signal qualifies — "has a
     track" does not (every receive slot carries a placeholder track from the
     moment the answer lands), and the track's muted does not either (the browser
     gives no deadline for flipping it back after packets stop, so a previous
     share's state sticks to the next one). The packet count does not lie: it
     grows with audio and freezes on a video-only share. When getStats cannot be
     read, the last verdict stands. */
  function readShareAudioPackets() {
    /* 测试可以从这里喂包计数：真实收包之外的确定性缝，与喂下行流的钩子同类。 */
    /* Tests can feed the packet count from here: a deterministic seam beside
       real packet flow, the same kind as the downlink stream-feeding hook. */
    if (window.__webroomTestShareAudioStats) {
      return Promise.resolve(window.__webroomTestShareAudioStats());
    }
    var mids = shareMidsOf();
    if (!mids || !mids.audioMid || !session.pc || !session.pc.getTransceivers) return null;
    /* 用 transceiver 的 mid 找接收器：协商后它必定有值，接收器自己的 mid 各家
       浏览器填得早晚不一。 */
    /* Find the receiver through its transceiver's mid: that one is always set
       once negotiation finishes, while the receiver's own mid is filled at
       varying times across browsers. */
    var transceivers = session.pc.getTransceivers();
    var receiver = null;
    for (var i = 0; i < transceivers.length; i++) {
      if (transceivers[i] && transceivers[i].mid === mids.audioMid) {
        receiver = transceivers[i].receiver;
        break;
      }
    }
    if (!receiver || typeof receiver.getStats !== 'function') return null;
    return receiver.getStats().then(function (report) {
      var count = null;
      report.forEach(function (stats) {
        if (stats && stats.type === 'inbound-rtp' && stats.packetsReceived !== undefined) {
          count = stats.packetsReceived;
        }
      });
      return count;
    }).catch(function () { return null; });
  }

  /* 一次轮询：包计数比上次多就是「这路共享带声音」，原样不动就是「没带」。
     只有判定翻转才重画，避免每个轮询周期都动一遍悬浮层。 */
  /* One poll: more packets than last time means this share carries sound; no
     movement means it does not. Only a flip repaints, so the overlay is not
     touched on every poll cycle. */
  function pollShareAudioFlowing() {
    if (!session) return;
    var mine = session;
    var pending = readShareAudioPackets();
    if (!pending || !pending.then) return;
    pending.then(function (count) {
      if (!session || session !== mine || count === null) return;
      var flowing = session.shareAudioPackets === null
        ? count > 0
        : count > session.shareAudioPackets;
      session.shareAudioPackets = count;
      if (flowing !== !!session.shareHasAudio) {
        session.shareHasAudio = flowing;
        renderShareActions();
      }
    });
  }

  /* 轮询只在有人共享时跑：共享出现即起，无共享者时由 syncShareVisuals 停；直接
     换共享者时继续跑，新共享正需要它。 */
  /* The poll runs only while somebody shares: it starts when a share appears
     and syncShareVisuals stops it when no share is active; a direct handover to
     a new sharer keeps it running, which is what the new share wants. */
  function ensureShareAudioPolling() {
    if (!session || session.shareAudioTimer) return;
    session.shareAudioTimer = setInterval(function () {
      if (!session) return;
      pollShareAudioFlowing();
    }, SHARE_AUDIO_POLL_MS);
    pollShareAudioFlowing();
  }

  function stopShareAudioPolling() {
    if (!session || !session.shareAudioTimer) return;
    clearInterval(session.shareAudioTimer);
    session.shareAudioTimer = null;
  }

  /* 静音按钮的图标与文字跟着 session.shareAudioMuted 走：图标跟状态（关着＝斜线），
     文字仍是下一步动作，与轨按钮同一套规矩。 */
  /* The mute button's icon and words follow session.shareAudioMuted: the icon
     follows the state (off is the slash glyph) and the words name the next
     action, the same rule the rail buttons use. */
  function paintShareMuteButton() {
    if (!session || !session.shareTile || !session.shareTile.muteButton) return;
    var button = session.shareTile.muteButton;
    var muted = !!session.shareAudioMuted;
    var text = muted ? '取消静音' : '静音共享';
    var label = muted ? '恢复共享声音' : '静音共享声音';
    button.innerHTML = withIconClass(muted ? UI_ICONS.volumeOff : UI_ICONS.volumeOn) +
      '<span class="rail-text share-overlay-mute-text">' + text + '</span>';
    button.setAttribute('aria-label', label);
    button.title = label;
    button.setAttribute('aria-pressed', muted ? 'true' : 'false');
  }

  /* 观看者关掉/恢复共享声音：只翻本端的 audio 元素，不发任何帧。共享者没有这个
     入口，本地预览从不播自己的捕获声。 */
  /* The viewer turns the share sound off or restores it: only this page's audio
     element flips and no frame is sent. The sharer has no such entry — the local
     preview never plays its own capture. */
  function toggleShareAudioMuted() {
    if (!session || !session.shareAudio) return;
    var owner = effectiveShareOwner();
    if (!owner || owner === session.userID) return;
    session.shareAudioMuted = !session.shareAudioMuted;
    session.shareAudio.muted = !!session.shareAudioMuted;
    paintShareMuteButton();
  }

  function renderShareActions() {
    if (!session || !session.shareTile) return;
    var tile = session.shareTile;
    var actions = tile.actions;
    if (!actions) return;
    var owner = effectiveShareOwner();
    if (!owner) {
      actions.hidden = true;
      if (tile.stopButton) tile.stopButton.hidden = true;
      if (tile.recordButton) {
        tile.recordButton.hidden = true;
        clearShareRecordButton();
      }
      if (tile.muteButton) tile.muteButton.hidden = true;
      if (tile.resolutionButton) tile.resolutionButton.hidden = true;
      if (tile.fullscreenButton) tile.fullscreenButton.hidden = true;
      return;
    }
    var self = owner === session.userID;
    var host = isSessionHost();
    tile.stopButton.hidden = !(self || host);
    if (tile.recordButton) {
      tile.recordButton.hidden = !host;
      if (host) {
        paintShareRecordButton(!!session.recordingShare);
        /* 未就绪也能点：服务端会回 RECORDING_GATE，页面用会议用语说明；录着时
           永远保留停止录制入口。 */
        /* Clicking while not ready still reaches the server's RECORDING_GATE and
           the page explains it in meeting words; while recording, the stop entry
           always stays available. */
        tile.recordButton.disabled = false;
      } else {
        clearShareRecordButton();
      }
    }
    if (tile.muteButton) {
      tile.muteButton.hidden = self || !session.shareHasAudio;
      if (!tile.muteButton.hidden) paintShareMuteButton();
    }
    if (tile.resolutionButton) {
      tile.resolutionButton.hidden = !self;
      if (!tile.resolutionButton.hidden) syncShareTierSelect();
    }
    if (tile.fullscreenButton) {
      tile.fullscreenButton.hidden = false;
      paintShareFullscreenButton();
    }
    /* 普通观看者也有可用控件（放大），所以有共享时悬浮层始终存在。 */
    /* A plain viewer has a usable control too (zoom), so the overlay exists whenever a
       share does. */
    actions.hidden = false;
  }

  function syncShareTileBadges(owner) {
    if (!session) return;
    document.querySelectorAll('.tile-badge.sharing').forEach(function (badge) { badge.remove(); });
    if (!owner) return;
    var tile = tileElementForUser(owner);
    if (!tile) return;
    var meta = tile.querySelector('.tile-meta');
    if (!meta) return;
    meta.appendChild(makeStatusBadge('sharing', '', '共享中'));
  }

  function renderShareButton() {
    if (!btnShare) return;
    var sharing = isOwnShareActive();
    var state = sharing ? '1' : '0';
    if (btnShare.dataset.shareState === state) return;
    btnShare.dataset.shareState = state;
    if (sharing) {
      btnShare.classList.add('live');
      btnShare.classList.remove('off');
      btnShare.innerHTML = withIconClass(UI_ICONS.stopDock) +
        '<span class="meeting-btn-text">停止共享</span>';
      btnShare.setAttribute('aria-label', '停止共享');
      btnShare.title = '停止共享';
      btnShare.setAttribute('aria-pressed', 'true');
    } else {
      btnShare.classList.remove('live');
      btnShare.classList.remove('off');
      btnShare.innerHTML = SHARE_ICON_HTML + '<span class="meeting-btn-text">共享屏幕</span>';
      btnShare.setAttribute('aria-label', '共享屏幕');
      btnShare.title = '共享屏幕';
      btnShare.setAttribute('aria-pressed', 'false');
    }
  }

  function syncShareVisuals() {
    if (!session) return;
    var owner = effectiveShareOwner();
    /* 两个标志都只对当前这一路共享负责：换共享者或共享结束都算新的一份。静音
       回到「开着」；「带了声音」回到「没有」，由包计数轮询给出新答案。同一共享
       的重挂（stream_changed 重连）不算换路。 */
    /* Both flags belong to the current share only: a new sharer or an ended
       share is a new one. The mute returns to "on", and "carries sound" returns
       to "no" until the packet-count poll answers again. Re-attaching the same
       share (a stream_changed resync) is not a new one. */
    if ((owner || '') !== session.shareAudioMutedFor) {
      session.shareAudioMuted = false;
      session.shareAudioMutedFor = owner || '';
      session.shareHasAudio = false;
    }
    /* 换共享者或共享结束都退出真全屏、复位缩放；共用共享者自己的快照（重挂流）不动。 */
    /* Changing sharer or ending the share leaves real fullscreen and resets zoom; a
       snapshot of the same sharer (stream re-attach) leaves both alone. */
    if ((owner || '') !== session.shareZoomFor) {
      session.shareZoomFor = owner || '';
      exitShareFullscreenIfOwned();
      resetShareZoomState();
    }
    if (!owner) {
      stopShareAudioPolling();
      exitShareZoom();
      meetingScreen.classList.remove('share-zoom');
      removeShareElements();
      syncShareTileBadges('');
      renderShareButton();
      return;
    }
    ensureShareElements();
    ensureShareAudioPolling();
    syncShareMedia(owner);
    syncShareTileBadges(owner);
    renderShareButton();
    renderShareActions();
  }

  function cleanupLocalShareMedia() {
    if (!session) return;
    clearShareTimer();
    if (session.shareVideoTrack) session.shareVideoTrack.onended = null;
    if (session.shareStream && session.shareStream.getTracks) {
      session.shareStream.getTracks().forEach(function (track) {
        track.onended = null;
        try { track.stop(); } catch (err) { /* 已停；already stopped */ }
      });
    }
    if (session.shareVideoTrack) {
      try { session.shareVideoTrack.stop(); } catch (err) { /* 已停；already stopped */ }
    }
    if (session.shareAudioTrack) {
      try { session.shareAudioTrack.stop(); } catch (err) { /* 已停；already stopped */ }
    }
    session.shareStream = null;
    session.shareVideoTrack = null;
    session.shareAudioTrack = null;
    session.shareVideoSender = null;
    if (session.sharePc) {
      var pc = session.sharePc;
      session.sharePc = null;
      pc.oniceconnectionstatechange = null;
      pc.onconnectionstatechange = null;
      try { pc.close(); } catch (err) { /* 已关；already closed */ }
    }
    session.shareLocalActive = false;
    session.shareStartSent = false;
  }

  function abortLocalShareAttempt() {
    if (!session) return;
    clearShareTimer();
    session.shareTxn = null;
    session.shareStartSent = false;
    session.shareStopPending = false;
    cleanupLocalShareMedia();
    if (isOwnShareActive()) {
      session.shareUserID = '';
      session.shareResolved = false;
    }
    var owner = effectiveShareOwner();
    if (owner !== session.shareViewOwner) {
      session.pinned = WebRoomLayout.pinnedOnShareChange(
        session.pinned, session.shareViewOwner, owner);
      if (owner) session.frontPins = [];
      if (owner) exitShareZoom();
      session.shareViewOwner = owner;
    }
    if (!owner) detachShareTileMedia();
    syncShareVisuals();
    if (session.seatsReady) renderLayout();
    renderSidebar();
  }

  function stopShare(sendStop, toastMessage) {
    if (!session) return;
    var isLocal = !!(isOwnShareActive() || session.sharePc);
    if (!isLocal) return;
    clearShareTimer();
    var sent = false;
    if (sendStop && session.ws && session.ws.readyState === WebSocket.OPEN && session.joined) {
      var txn = nextShareTxn('share-stop-');
      session.shareStopTxn = txn;
      try {
        sendFrame({ method: 'share_stop', transaction_id: txn });
        sent = true;
      } catch (err) { sent = false; }
    }
    /* 还没拿到 share_answer 就开始被停掉时，记下那次 share_start 的
       transaction_id：服务端稍后为它回的 error 属于已经拆掉的尝试，不能再弹
       第二条提示盖掉这次停止的文案。 */
    /* When a start is stopped before share_answer arrives, remember that
       share_start's transaction_id: a later error the server sends for it
       belongs to an attempt already torn down and must not raise a second
       notice over the one this stop showed. */
    if (session.shareTxn) session.abortedShareStartTxn = session.shareTxn;
    session.shareStopPending = sent;
    session.shareTxn = null;
    cleanupLocalShareMedia();
    session.shareUserID = '';
    session.shareResolved = false;
    exitShareZoom();
    session.shareViewOwner = '';
    /* 共享结束清掉 Pinned：共享者即使刚才把某位 Member 钉在大窗，也回到无共享视图。 */
    /* Ending a share clears Pinned: even if the sharer had pinned a Member on stage, the
       view returns to its no-share shape. */
    session.pinned = null;
    detachShareTileMedia();
    syncShareVisuals();
    if (session.seatsReady) renderLayout();
    renderSidebar();
    if (toastMessage) showToast(toastMessage);
  }

  function isShareCancel(err) {
    return !!(err && (err.name === 'NotAllowedError' || err.name === 'AbortError'));
  }

  /* 请求屏幕捕获：先带声音与浏览器开关项，被浏览器拒绝请求形状时退回纯画面；
     用户取消选择器（NotAllowedError / AbortError）静默返回 null。视频约束只限
     帧率，不请求宽高：屏幕采集的宽高约束只会等比降采样、绝不上采样，留着它会把
     原画在采集端就压小。 */
  /* Requests screen capture with sound and the browser options first, falling back to
     video-only when the browser rejects the shape; a cancelled picker (NotAllowedError or
     AbortError) returns null silently. The video constraint caps only the frame rate and
     requests no size: screen-capture size constraints only downscale and never upscale,
     so keeping them would shrink 原画 at capture time. */
  async function requestDisplayStream() {
    if (!navigator.mediaDevices || !navigator.mediaDevices.getDisplayMedia) {
      var unsupported = new Error('getDisplayMedia is unavailable');
      unsupported.name = 'NotSupportedError';
      throw unsupported;
    }
    function constraints(audio) {
      return {
        video: {
          frameRate: {
            ideal: SHARE_VIDEO_CONSTRAINTS.frameRate.ideal,
            max: SHARE_VIDEO_CONSTRAINTS.frameRate.max
          }
        },
        audio: audio,
        selfBrowserSurface: 'exclude',
        surfaceSwitching: 'include',
        systemAudio: 'include'
      };
    }
    try {
      return await navigator.mediaDevices.getDisplayMedia(constraints(true));
    } catch (err) {
      if (isShareCancel(err)) return null;
      try {
        return await navigator.mediaDevices.getDisplayMedia(constraints(false));
      } catch (err2) {
        if (isShareCancel(err2)) return null;
        throw err2;
      }
    }
  }

  /* 按实际捕获尺寸算需要缩小的倍数，缩到当前档位的上限；原画没有上限，恒为 1。
     getSettings() 在首帧到达前可能只报当前尺寸，所以这个倍数只作为不支持绝对上限
     的浏览器回退。 */
  /* Scale factor from the actual capture size down to the current tier's cap; an
     uncapped tier (原画) always yields 1. getSettings() can report the current size
     before the first frame, so this ratio is only the fallback for browsers without
     the absolute cap. */
  function shareScaleFactor(tier) {
    if (!shareTierHasResolutionCap(tier)) return 1;
    if (!session || !session.shareVideoTrack ||
        typeof session.shareVideoTrack.getSettings !== 'function') return 1;
    var settings;
    try {
      settings = session.shareVideoTrack.getSettings();
    } catch (err) {
      return 1;
    }
    if (!settings || !settings.width || !settings.height) return 1;
    return Math.max(settings.width / tier.width,
        settings.height / tier.height, 1);
  }

  /* 共享 sender 单独设编码参数，不碰会议主连接上的摄像头 sender。宽高与码率跟
     当前档位走：有上限的档位写绝对上限，让编码输出不依赖首帧前 getSettings()
     返回的采集尺寸；原画没有分辨率上限，要显式删掉旧封顶并把等比回退倍数设为 1。
     不支持绝对上限的浏览器忽略该项，仍用 scaleResolutionDownBy 等比回退。自动
     调用点（建 sender 后与 share_answer 应用后）失败只记控制台，不结束共享；
     encodings 尚未生成时留到 share_answer 应用成功后再试一次。返回值只给选档路径用：
     null 表示 encodings 还没生成（交给 answer 后的重试），写成与否一律是
     promise——false 就是这次没写成，选档路径据此回退。 */
  /* Tune only the share sender, never the meeting camera sender. The cap and the
     bitrate follow the current tier: a capped tier writes the absolute limit so
     the encoded size does not depend on the capture size getSettings() reports
     before the first frame; 原画 has no resolution cap, so it explicitly deletes
     the old cap and sets the relative fallback to 1. Browsers without the absolute
     cap ignore that member and still use the scaleResolutionDownBy ratio fallback.
     The automatic call sites (after the sender is built and after share_answer
     lands) log failures to the console only and never end the share; when
     encodings are not populated yet, the tune waits for the post-answer retry. The
     return value serves the tier picker only: null means the encodings are not
     there yet (the post-answer retry owns it); every real attempt resolves to a
     promise — false means it did not land, and the tier picker rolls back on that. */
  function tuneShareSender(sender) {
    if (!sender || typeof sender.getParameters !== 'function' ||
        typeof sender.setParameters !== 'function') return null;
    var params;
    try {
      params = sender.getParameters();
    } catch (err) {
      webroomLog('warn', 'share sender parameters read failed', { message: err && err.message });
      return Promise.resolve(false);
    }
    if (!params || !params.encodings || !params.encodings.length) return null;
    var tier = shareTierById(session.shareTier);
    var encoding = params.encodings[0];
    try {
      params.degradationPreference = 'maintain-resolution';
      if (shareTierHasResolutionCap(tier)) {
        encoding.scaleResolutionDownTo = {
          maxWidth: tier.width,
          maxHeight: tier.height
        };
      } else {
        /* 原画不设分辨率封顶：删掉上一档留在参数里的绝对上限，不能只是不赋值，
           否则 setParameters 会把旧上限原样带回去。 */
        /* 原画 has no resolution cap: delete the absolute cap a previous tier left
           in the parameters; merely skipping the assignment would send the old cap
           back through setParameters. */
        delete encoding.scaleResolutionDownTo;
      }
      encoding.scaleResolutionDownBy = shareScaleFactor(tier);
      encoding.maxBitrate = tier.maxBitrate;
      encoding.maxFramerate = SHARE_VIDEO_MAX_FRAMERATE;
      var pending = sender.setParameters(params);
      if (pending && pending.then) {
        return pending.then(function () { return true; }, function (err) {
          webroomLog('warn', 'share sender parameters rejected', { message: err && err.message });
          return false;
        });
      }
      return Promise.resolve(true);
    } catch (err) {
      webroomLog('warn', 'share sender parameters failed', { message: err && err.message });
      return Promise.resolve(false);
    }
  }

  /* 选档：只写共享 sender 的编码参数，不重开采集、不动 SDP。这次没写成（读参数
     抛错、setParameters 同步抛错或异步拒绝）都回退档位与菜单选中项并提示；
     encodings 还没生成（share_answer 前）不算失败，档位先记下，answer 应用后的
     重试按它落参数。等待期间共享结束或换了一路时不再动状态：迟到的拒绝属于
     已经不在的共享，不能把新共享刚复位的档位改回去。 */
  /* Pick a tier: only the share sender's encoding parameters are written; the
     capture is never reopened and no SDP moves. A failed attempt (a parameter
     read throwing, setParameters throwing or rejecting) rolls the tier and the
     menu selection back with a toast; missing encodings (before share_answer)
     is not a failure — the choice is recorded and the post-answer retry lands
     it. When the share ends or is replaced while the attempt is in flight, the
     late refusal belongs to a share that is no longer there and must not stomp
     the tier the new share just reset. */
  async function applyShareTier(tierID) {
    if (!session || !session.shareVideoSender) {
      syncShareTierSelect();
      return false;
    }
    var tier = shareTierById(tierID);
    if (tier.id !== tierID) return false;
    var mine = session;
    var sharePc = session.sharePc;
    var previous = session.shareTier || DEFAULT_SHARE_TIER;
    session.shareTier = tierID;
    var pending = tuneShareSender(session.shareVideoSender);
    if (pending && pending.then) {
      var landed = await pending;
      if (!session || session !== mine || session.sharePc !== sharePc) return false;
      if (landed === false) {
        session.shareTier = previous;
        syncShareTierSelect();
        showToast('切换到 ' + tier.label + ' 失败，已保留原画质');
        return false;
      }
    }
    syncShareTierSelect();
    return true;
  }

  /* 菜单选中项永远跟着 session.shareTier：换人复用同一个悬浮层节点，选档路径
     的回退也在这里落回。 */
  /* The menu selection always follows session.shareTier: the overlay node is
     reused across shares and the tier picker's rollback lands back here too. */
  function syncShareTierSelect() {
    if (!session || !session.shareTile || !session.shareTile.resolutionSelect) return;
    session.shareTile.resolutionSelect.value = session.shareTier || DEFAULT_SHARE_TIER;
  }

  async function startShare() {
    if (!session) return;
    /* 还没入会，或会议连接还没协商完，都不能开始共享：按共享错误用会议里的话
       提示，不取屏幕，也不触及会议连接。 */
    /* Not admitted yet, or the meeting connection has not finished negotiating:
       a share cannot start; tell the user in meeting words, capture nothing, and
       never touch the meeting connection. */
    if (!session.joined || !session.negotiated) {
      showToast(shareErrorText('INVALID_ARGUMENT'));
      return;
    }
    var mine = session;
    if (session.shareStarting) return;
    if (isOwnShareActive()) {
      stopShare(session.shareStartSent || session.shareUserID === session.userID, '');
      return;
    }
    if (session.shareUserID && session.shareUserID !== session.userID) {
      showToast('已经有人在共享');
      return;
    }
    session.shareStarting = true;
    var stream = null;
    try {
      stream = await requestDisplayStream();
    } catch (err) {
      if (session === mine) session.shareStarting = false;
      if (session !== mine) return;
      if (err && err.name === 'NotSupportedError') showToast('当前浏览器不支持共享屏幕');
      else showToast('无法共享屏幕，请重试');
      return;
    }
    if (session !== mine) {
      if (stream) stream.getTracks().forEach(function (track) { track.stop(); });
      return;
    }
    session.shareStarting = false;
    if (!stream) return;
    if (!session || !session.joined) {
      stream.getTracks().forEach(function (track) { track.stop(); });
      return;
    }
    var videoTrack = stream.getVideoTracks()[0] || null;
    var audioTrack = stream.getAudioTracks()[0] || null;
    if (!videoTrack) {
      stream.getTracks().forEach(function (track) { track.stop(); });
      showToast('无法共享屏幕，请重试');
      return;
    }

    /* 共享轨按细节保真编码；最低 5fps 防止静止画面掉到 0Hz 再叠额外延迟，
       applyConstraints 失败不中断共享。 */
    /* Mark the share track for detail; keep at least 5fps so a still picture does not
       fall to 0Hz and add latency. A failed applyConstraints never ends the share. */
    if ('contentHint' in videoTrack) videoTrack.contentHint = 'detail';
    if (typeof videoTrack.applyConstraints === 'function') {
      try {
        var frameConstraint = videoTrack.applyConstraints({
          frameRate: { min: SHARE_VIDEO_MIN_FRAMERATE, max: SHARE_VIDEO_MAX_FRAMERATE }
        });
        if (frameConstraint && frameConstraint.catch) {
          frameConstraint.catch(function (err) {
            webroomLog('warn', 'share frame-rate constraint rejected', { message: err && err.message });
          });
        }
      } catch (err) {
        webroomLog('warn', 'share frame-rate constraint failed', { message: err && err.message });
      }
    }

    session.shareStream = stream;
    session.shareVideoTrack = videoTrack;
    session.shareAudioTrack = audioTrack;
    session.shareLocalActive = true;
    session.shareStartSent = false;
    session.shareStopPending = false;
    session.shareResolved = false;
    /* 每路共享从超清起：上一路选过的档位不带到下一路。 */
    /* Every share starts at 超清 (the default tier): a tier picked on an earlier
       share is not carried over. */
    session.shareTier = DEFAULT_SHARE_TIER;
    session.shareTxn = null;
    session.pinned = 'share';
    session.frontPins = [];
    session.shareZoom = false;
    session.shareZoomReturn = null;
    /* 新共享总从 1 倍开始，不继承上一路留在节点上的缩放平移。 */
    /* A new share always starts at 1x and never inherits zoom/pan left on the node. */
    resetShareZoomState();
    session.shareViewOwner = session.userID || '';

    videoTrack.onended = function () {
      if (!session || session !== mine || !session.shareLocalActive) return;
      stopShare(session.shareStartSent, '');
    };

    syncShareVisuals();
    if (session.seatsReady) renderLayout();
    renderSidebar();

    var pc;
    try {
      pc = new RTCPeerConnection({ iceServers: session.iceServers || [] });
    } catch (err) {
      stopShare(false, '无法共享屏幕，请重试');
      return;
    }
    session.sharePc = pc;
    var shareVideoSender = pc.addTransceiver(videoTrack, { direction: 'sendonly' }).sender;
    session.shareVideoSender = shareVideoSender;
    tuneShareSender(shareVideoSender);
    if (audioTrack) pc.addTransceiver(audioTrack, { direction: 'sendonly' });

    var connectionFailed = false;
    /* 连接逻辑状态与 ICE 状态共用一条处理：真正建立（connected/completed）才清
       除共享超时计时器，失败或断开仍按既有逻辑只结束这一路共享。answer 回来不再
       提前清计时器，否则 ICE/DTLS 停在非失败状态时会永久挂住。
       One handler for connection and ICE state: the share timeout is cleared only
       once the transport is truly established (connected/completed), while
       failure or disconnect still ends only this share as before. Receiving the
       answer no longer clears the timer early, or a stuck non-failed ICE/DTLS
       state would hang forever. */
    var onShareTransportState = function () {
      if (!session || session !== mine || session.sharePc !== pc) return;
      if (connectionFailed) return;
      var ice = pc.iceConnectionState;
      var conn = pc.connectionState;
      if (ice === 'failed' || ice === 'disconnected') {
        connectionFailed = true;
        stopShare(!!session.shareStartSent, '共享中断');
        return;
      }
      if (ice === 'connected' || ice === 'completed' ||
          conn === 'connected' || conn === 'completed') {
        clearShareTimer();
      }
    };
    pc.oniceconnectionstatechange = onShareTransportState;
    pc.onconnectionstatechange = onShareTransportState;

    if (session.shareTimer) clearTimeout(session.shareTimer);
    session.shareTimer = setTimeout(function () {
      if (!session || session !== mine || session.sharePc !== pc) return;
      stopShare(!!session.shareStartSent, '共享连接超时');
    }, CONNECT_TIMEOUT_MS);

    try {
      var offer = await pc.createOffer();
      if (!session || session !== mine || session.sharePc !== pc || !session.shareLocalActive) return;
      await pc.setLocalDescription(offer);
      if (!session || session !== mine || session.sharePc !== pc || !session.shareLocalActive) return;
    } catch (err) {
      if (session && session === mine && session.sharePc === pc) {
        stopShare(!!session.shareStartSent, '共享失败，请重试');
      }
      return;
    }
    if (!session || session !== mine || session.sharePc !== pc || !session.shareLocalActive) return;
    var txn = nextShareTxn('share-start-');
    session.shareTxn = txn;
    session.shareStartSent = true;
    try {
      sendFrame({
        method: 'share_start',
        transaction_id: txn,
        sdp: pc.localDescription.sdp
      });
    } catch (err) {
      stopShare(false, '共享失败，请重试');
    }
  }

  /* 共享错误码与入会错误码共用同一句的两项，避免两处表各自漂移；其余文案
     仍按所处场景区分。
     Codes whose wording is identical in share and join contexts live here so the
     two tables cannot drift; the rest stay context-specific. */
  var SHARED_ERROR_TEXT = {
    SHARE_BUSY: '已经有人在共享',
    NOT_SHARING: '对方没有在共享'
  };

  function shareErrorText(code) {
    if (Object.prototype.hasOwnProperty.call(SHARED_ERROR_TEXT, code)) {
      return SHARED_ERROR_TEXT[code];
    }
    switch (code) {
      case 'INVALID_ARGUMENT':
        return '共享请求无效，请重试';
      case 'BAD_LAYOUT':
      case 'BAD_DIRECTION':
        return '共享连接参数不正确';
      case 'ZLM_ERROR':
        return '共享服务出错，请稍后重试';
      case 'NOT_HOST':
        return '只有 Host 可以停止别人的共享';
      default:
        return '共享失败，请稍后重试';
    }
  }

  function applyShareUpdateFromServer(shareUserID, shareResolved) {
    if (!session) return;
    var prevOwner = effectiveShareOwner();
    var nextUser = shareUserID || '';

    /* 刚发过 share_stop 时，旧共享还在飞的 share_start 快照可能晚到；它不能把刚
       停掉的共享重新画回来。等空共享或另一个共享者确认后停止忽略。 */
    /* Right after share_stop, an in-flight share_start snapshot of the old share may
       still arrive; it must not paint the stopped share back. Stop ignoring once an
       empty snapshot or another sharer confirms the stop. */
    if (!session.shareLocalActive && session.shareStopPending) {
      if (nextUser && nextUser === session.userID) return;
      session.shareStopPending = false;
    }

    session.shareUserID = nextUser;
    session.shareResolved = !!shareResolved;

    if (session.shareLocalActive) {
      /* 本地捕获正在共享时，共享画面来自本地流，快照只记下服务端的共享字段供本次
         尝试失败后的回落使用；旧共享的迟到快照不能撤掉本地预览或提前确认本次开始。 */
      /* While local capture is sharing, the picture comes from the local stream; the
         snapshot only records server share fields for fallback after this attempt fails.
         Late snapshots of an old share cannot withdraw local preview or confirm this start. */
      return;
    }

    var owner = effectiveShareOwner();
    if (owner !== session.shareViewOwner) {
      session.pinned = WebRoomLayout.pinnedOnShareChange(
        session.pinned, session.shareViewOwner, owner);
      if (owner) session.frontPins = [];
      if (owner) exitShareZoom();
      session.shareViewOwner = owner;
    }
    if (!owner || owner !== prevOwner) detachShareTileMedia();
    syncShareVisuals();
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

    if (isSessionHost()) meta.appendChild(makeHostBadge(false));

    var name = document.createElement('span');
    name.className = 'tile-name';
    name.textContent = session.userID + '（本地预览）';
    meta.appendChild(name);

    /* 静音和摄像头关只标在自己窗格上，同一排黄胶囊。别人的窗格不画这两枚。 */
    /* Mute and camera-off are marked on your own tile only, as one row of yellow
       badges. Other people's tiles do not draw these two. */
    if (!session.micOn) meta.appendChild(makeStatusBadge('muted', UI_ICONS.micOff, '已静音'));
    if (!session.camOn) meta.appendChild(makeStatusBadge('cam-off', UI_ICONS.camOff, '摄像头关'));

    tile.appendChild(meta);

    var hint = document.createElement('span');
    hint.className = 'tile-hint';
    tile.appendChild(hint);

    /* 自己的窗格轨（票 05）：录制之外还有禁麦/禁摄。它们是 **禁止**——关时走
       applyHostMute（静音轨/黑画布上行），开时走 Host-muted 恢复；不另发对自己的
       host_mute 帧。底栏仍是 **关掉**（enabled / stop）。轨先藏着，等快照确认本地
       用户是 Host 再打开（与录制同一道门，见 syncRecordingChrome）。 */
    /* Your own tile's rail (ticket 05): record, plus mute-audio and mute-video. Those two
       are **禁止**: off goes through applyHostMute (silent/black uplink), on restores
       Host-muted media; no self-aimed host_mute frame. The dock stays **关掉**
       (enabled / stop). The rail stays hidden until a snapshot says the local user is
       Host (the same gate as record, see syncRecordingChrome). */
    var rail = document.createElement('div');
    rail.className = 'tile-rail';
    rail.hidden = true;
    function selfMediaButton(kind) {
      var button = document.createElement('button');
      button.type = 'button';
      button.className = 'tile-mute ' + (kind === 'audio' ? 'tile-mute-audio' : 'tile-mute-video');
      /* 档位按当前状态起笔；此后每次状态变化 renderLocalTile 整体重建，文案不会陈旧。 */
      /* The label starts from the current state; renderLocalTile rebuilds wholesale on
         every later change, so it never goes stale. */
      setMediaRailLabel(button, kind, kind === 'audio' ? !session.micOn : !session.camOn);
      button.addEventListener('click', function (event) {
        event.preventDefault();
        event.stopPropagation();
        if (!session) return;
        if (kind === 'audio') {
          if (session.micOn) {
            applyHostMute(true, false, false);
            showToast('已静音');
          } else if (session.hostMutedAudio) {
            restoreHostMutedMic().then(function () {
              if (session && session.micOn) showToast('麦克风已打开');
            });
          } else {
            setMicEnabled(true);
            showToast('麦克风已打开');
          }
        } else if (session.camOn) {
          applyHostMute(false, true, false);
          showToast('摄像头关');
        } else {
          setCamEnabled(true).then(function () {
            if (session && session.camOn) showToast('摄像头已打开');
          });
        }
      });
      return button;
    }
    rail.appendChild(selfMediaButton('audio'));
    rail.appendChild(selfMediaButton('video'));
    rail.appendChild(makeRecordButton(session.userID));
    tile.appendChild(rail);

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
    syncRecordingChrome();
  }

  /* 本地用户是不是当前 Host。徽标、悬停轨和离开按钮都读这一处。 */
  /* Whether the local user is the current Host. The badge, the hover rail,
     and the leave button all read this. */
  function isSessionHost() {
    return !!(session && session.hostUserID && session.hostUserID === session.userID);
  }

  function isUserHost(userID) {
    return !!(session && userID && session.hostUserID === userID);
  }

  function makeHostBadge(hidden) {
    var badge = document.createElement('span');
    badge.className = 'host-badge';
    badge.textContent = '主持';
    if (hidden) badge.hidden = true;
    return badge;
  }

  /* 开始或停止当前这一路。本地轨和远端轨共用，避免两套门闩。 */
  /* Start or stop the one active recording. The local rail and the remote
     rail share it, so the gates are not copied. */
  function sendRecordToggle(target) {
    if (!isSessionHost()) return;
    if (session.recordingShare) return;
    if (!target || !session.ws || session.ws.readyState !== WebSocket.OPEN) return;
    if (session.recordingUserID && session.recordingUserID !== target) return;
    sendFrame({
      method: session.recordingUserID === target ? 'record_stop' : 'record_start',
      user_id: target,
    });
  }

  /* 悬停轨上的录制按钮。点下去要么开始要么停止当前这一路，不切到别的人。 */
  /* Record button on the hover rail. A click starts, or stops the one active
     recording. It does not switch the target. */
  function makeRecordButton(userID) {
    var button = document.createElement('button');
    button.type = 'button';
    button.className = 'tile-record';
    button.dataset.userId = userID || '';
    setRailButtonContent(button, UI_ICONS.record, '录制');
    button.addEventListener('click', function (event) {
      event.preventDefault();
      event.stopPropagation();
      if (button.disabled) return;
      sendRecordToggle(button.dataset.userId);
    });
    return button;
  }

  /* 左下角状态胶囊。图标和文字分开，文字开关只藏字，aria-label 仍是全文。 */
  /* Status badge at the bottom left. Icon and words are separate so the label
     toggle hides only the words; aria-label keeps the full phrase. */
  function makeStatusBadge(className, icon, text) {
    var badge = document.createElement('span');
    badge.className = 'tile-badge ' + className;
    badge.innerHTML = icon;
    badge.setAttribute('aria-label', text);
    var label = document.createElement('span');
    label.className = 'badge-text';
    label.textContent = text;
    badge.appendChild(label);
    return badge;
  }

  function tileElementForUser(userID) {
    if (!session || !userID) return null;
    if (userID === session.userID) return document.querySelector('.tile[data-mid="local"]');
    var tiles = session.tiles || {};
    var seats = Object.keys(tiles);
    for (var i = 0; i < seats.length; i++) {
      if (session.occupants && session.occupants[seats[i]] === userID) return tiles[seats[i]].element;
    }
    return null;
  }

  /* 红点加「录制中」，只画在当前 Host 的页面上：录 Uplink 时贴在被录成员的
     窗格左上角，录 Share 时贴在共享画面左上角，与摄像头同款且始终可见。 */
  /* A red dot plus 「录制中」, drawn only on the current Host's page: on the
     recorded member's tile top left for an Uplink, and on the Share tile top
     left for a Share, using the same always-visible capsule. */
  function paintRecordingMark() {
    document.querySelectorAll('.tile-recording').forEach(function (el) { el.remove(); });
    if (!session || !session.recordingUserID || !isSessionHost()) return;
    var tile = session.recordingShare
      ? (session.shareTile && session.shareTile.element)
      : tileElementForUser(session.recordingUserID);
    if (!tile) return;
    var mark = document.createElement('span');
    mark.className = 'tile-recording';
    mark.setAttribute('aria-label', '录制中');
    var dot = document.createElement('span');
    dot.className = 'recording-dot';
    dot.setAttribute('aria-hidden', 'true');
    var text = document.createElement('span');
    text.className = 'badge-text';
    text.textContent = '录制中';
    mark.appendChild(dot);
    mark.appendChild(text);
    tile.appendChild(mark);
  }

  /* 有一路进行时，别的录制按钮禁用，转让按钮变灰但仍可点。停录后一起恢复。
     非 Host 的轨保持隐藏。录制标记只出现在 Host 的页面上，文案是「录制中」。 */
  /* While one recording is active, the other record buttons disable and the
     transfer buttons go grey but stay clickable. Stopping restores them
     together. A non-Host's rail stays hidden. The recording mark appears only
     on the Host's page, and reads 「录制中」. */
  function syncRecordingChrome() {
    if (!session) return;
    var target = session.recordingUserID || '';
    var shareRecording = !!session.recordingShare;
    var isHost = isSessionHost();
    paintRecordingMark();
    if (target) closeRecordTray();
    var localRail = document.querySelector('.tile[data-mid="local"] .tile-rail');
    if (localRail) localRail.hidden = !isHost;
    document.querySelectorAll('.tile-transfer').forEach(function (button) {
      /* HTML disabled 不接点击。录制中改用 aria-disabled，点击才能弹出原因。 */
      /* HTML disabled does not receive clicks. While recording, aria-disabled
         keeps the click so the reason can be shown. */
      button.disabled = !isHost;
      if (isHost && target) button.setAttribute('aria-disabled', 'true');
      else button.removeAttribute('aria-disabled');
    });
    document.querySelectorAll('.tile-record').forEach(function (button) {
      var id = button.dataset.userId || '';
      /* 录 Share 时录制槽不是任何人的摄像头 Uplink：所有窗格录制按钮禁用，
         不把共享者 Tile 显示成「停止」；停录入口在共享画面悬浮层里。 */
      /* While recording a Share the slot is not anyone's camera Uplink: every
         tile record button is disabled and the sharer's tile never reads
         "stop"; the stop entry is in the share overlay. */
      var stopping = !!target && !shareRecording && id === target;
      button.disabled = !isHost || (!!target && !stopping);
      /* 录↔停的图标随动作同翻（票 08）：录制＝圆点，停止＝方块停止符。 */
      /* The record/stop icon flips with the action (ticket 08): record is the dot,
         stop the square. */
      setRailButtonContent(button, stopping ? UI_ICONS.stop : UI_ICONS.record,
        stopping ? '停止' : '录制', stopping ? '停止录制' : '录制');
    });
    renderShareActions();
  }

  /* 只接受信令发来的同源 /record/ 路径。带 secret、file_path 或别的主机的地址不挂上播放器。 */
  /* Only a same-origin /record/ path from Signaling is playable. A URL that
     carries secret, file_path, or another host is not attached. */
  function safeRecordURL(url) {
    if (typeof url !== 'string' || url.indexOf('/record/') !== 0) return '';
    if (url.indexOf('?') !== -1 || url.indexOf('#') !== -1 || url.indexOf('\\') !== -1) return '';
    if (url.indexOf('..') !== -1 || url.indexOf('secret') !== -1) return '';
    if (url.indexOf('file_path') !== -1 || url.indexOf('downloadRoot') !== -1) return '';
    return url;
  }

  function showRecordTray(file) {
    if (!recordTray || !session || !file) return;
    if (!isSessionHost() || session.recordingUserID) return;
    var url = safeRecordURL(file.url);
    if (!url) return;
    var who = file.user_id || '该成员';
    if (recordTrayCopy) {
      /* 只标归属者（票 03）：「不是混好的会议室画面」这类解释长句是给早期评审看的，
         日常使用里它在托盘里喊个不停。归属+时长之外的信息属于文档，不属于界面。 */
      /* Name the owner only (ticket 03): the explanatory "not the mixed room view" sentence
         was for early review, and in daily use it keeps shouting from the tray. Information
         beyond the owner belongs in the docs, not in the UI. */
      recordTrayCopy.textContent = who + ' 的录像';
    }
    if (recordTrayVideo) {
      recordTrayVideo.hidden = false;
      recordTrayVideo.src = url;
    }
    if (recordTrayDownload) {
      recordTrayDownload.hidden = false;
      recordTrayDownload.href = url;
      var name = file.name;
      if (typeof name === 'string' && name && name.indexOf('/') === -1 &&
          name.indexOf('\\') === -1 && name.indexOf('secret') === -1) {
        recordTrayDownload.setAttribute('download', name);
      } else {
        recordTrayDownload.setAttribute('download', 'uplink.mp4');
      }
    }
    /* 录像预览托盘在侧栏里：默认收起时主动展开，Host 停录后不用再手动找入口。 */
    /* The recording tray lives in the sidebar: expand it when collapsed so the Host sees
       the preview as soon as recording stops. */
    if (!sidebarOpen) openSidebar();
    recordTray.hidden = false;
  }

  function closeRecordTray() {
    if (!recordTray) return;
    recordTray.hidden = true;
    if (recordTrayVideo) {
      recordTrayVideo.removeAttribute('src');
      try { recordTrayVideo.load(); } catch (err) { /* 元素还没挂上 */ }
    }
    if (recordTrayDownload) {
      recordTrayDownload.hidden = true;
      recordTrayDownload.removeAttribute('href');
    }
    if (recordTrayCopy) recordTrayCopy.textContent = '';
  }

  if (recordTrayClose) recordTrayClose.addEventListener('click', closeRecordTray);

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
    /* 被测试锁住的 mid 不接受真实 track，见 __webroomTestRemoteStream。 */
    /* A locked mid ignores real tracks; see __webroomTestRemoteStream. */
    if (isLockedMid(mid)) return;
    if (!event.track) return;

    /* 每个 mid 只装这一条 event.track。BUNDLE 下多路 ontrack 常共用同一个
       event.streams[0]；若把整袋存下来再取 getVideoTracks()[0]，多个 Seat 的 Tile
       会播同一条轨——Host-muted 黑画布一上，旁人的窗也一起黑。
       Each mid gets only this event.track. Under BUNDLE, ontrack often shares one
       event.streams[0]; storing that bag and later taking getVideoTracks()[0] makes
       several Seat Tiles play the same track, so a Host-muted black canvas blanks
       siblings too. */
    session.remoteStreams[mid] = new MediaStream([event.track]);
    window.__webroomTrackInfo[mid] = {
      kind: event.track.kind,
      muted: event.track.muted,
    };
    /* Share Slot 的 mid 不在 seatMids 里：视频与音频分别挂到独立的共享节点，
       不建座位窗格，也不被下一次 seat_update 当成 Seat。 */
    /* Share Slot mids are not in seatMids: video and audio attach to the independent
       share nodes, no Seat tile is built, and the next seat_update never treats it as
       a Seat. */
    if (isShareMid(mid)) {
      syncShareVisuals();
      return;
    }
    var seatID = session.seatMids && session.seatMids.byMid[mid];
    if (!seatID) return;

    /* 音频轨单独处理：挂到该窗格的 audio 元素，并给它一个分析器。不混进 video 元素的
       流里，因为那个流只承载画面，混进去会让「有没有画面」的判断（paintTile 数
       videoTracks）失真。
       An audio track is handled apart: it goes to the tile's audio element and gets an
       analyser. It is not mixed into the video element's stream, because that stream carries
       the picture only and mixing would distort the "is there a picture" check (paintTile
       counts videoTracks). */
    webroomLog('info', 'ontrack', {
      mid: mid,
      seat: seatID,
      kind: event.track && event.track.kind,
    });
    if (event.track && event.track.kind === 'audio') {
      attachRemoteAudio(seatID, session.remoteStreams[mid]);
      return;
    }

    attachStreamToSeat(mid);
    /* 流到了就重画该窗格：此时才可能有画面，而 resolved 可能早已为真（那一路不会被
       再次推送）。不重画的话窗格会停在「等待画面」上。
       Redraw the tile once the stream is here: that is the first moment a picture is
       possible, and resolved may already be true, in which case no further push comes.
       Without the redraw the tile stays on "waiting for the picture". */
    var tile = session.tiles[seatID];
    if (tile) paintTile(tile, tile.element.dataset.resolved === 'true');
  }

  /*
   * 把远端音频挂到窗格的 audio 元素并起分析器。
   *
   * 元素隐藏但必须真的播放：hidden 只影响渲染，不影响音频。play() 可能被自动播放策略
   * 拒绝，那时不出声——这是浏览器的选择，不改变「音频元素存在且可被分析」这个事实。
   *
   * Attaches remote audio to the tile's audio element and starts its analyser.
   *
   * The element is hidden but must really play: hidden affects rendering, not audio. play() may
   * be refused by autoplay policy, in which case there is no sound — the browser's choice, and
   * it does not change the fact that the audio element exists and can be analysed.
   */
  function attachRemoteAudio(seatID, stream) {
    var tile = session.tiles[seatID];
    if (!tile || !stream) return;

    /* stream 是该 audio mid 的单轨袋（bindRemoteTrack）。整袋挂上即可，不会再带上
       别的座位的音轨。
       stream is that audio mid's single-track bag (bindRemoteTrack). Attaching it whole
       does not pull in another Seat's audio. */
    if (tile.audio.srcObject !== stream) {
      tile.audio.srcObject = stream;
      if (tile.audio.paused) {
        var played = tile.audio.play();
        if (played && played.catch) played.catch(function () { /* 交给浏览器策略；left to browser policy */ });
      }
    }

    attachSpeechAnalyser(seatID, stream);
    /* 音频到了就该起循环。入会时没有远端音频，循环空转会白烧一个定时器；第一路音频
       到达才是它该开始的时刻。
       The loop starts once audio exists. At join there is no remote audio and an idle timer
       would burn for nothing; the first arriving audio is when it should begin. */
    startSpeechLoop();
  }

  /* 某个 mid 是否被测试锁住。锁只由 __webroomTestRemoteStream 设立，生产路径永不设置，
     所以这是一个恒为假的分支——它的存在是为了让「注入的流不被真实流覆盖」可断言。 */
  /* Whether a mid is locked by a test. Only __webroomTestRemoteStream sets a lock; the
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
    /* 有没有可播的视频轨，只看 srcObject——不要把 resolved 算进显隐。
       resolved 会在入会/换源时短暂变假（seat_update 与 stream_changed 的缝），
       若此时已经出过画，再按 resolved 藏起来就是用户看到的「闪一下 → 黑屏 → 再出画」。
       resolved 只影响下面的提示文案（接入中 / 等待画面），不决定画面在不在。

       Whether there is a playable video track depends on srcObject alone — do not fold
       resolved into visibility. resolved can briefly go false during join or a source
       change (the seam between seat_update and stream_changed); hiding a picture that
       was already showing is the flash → black → picture the user sees. resolved only
       drives the hint text below (connecting / waiting), not whether the picture stays. */
    var hasVideo = false;
    if (tile.video.srcObject) {
      hasVideo = tile.video.srcObject.getVideoTracks &&
                tile.video.srcObject.getVideoTracks().length > 0;
    }
    /* Host-muted / 关摄像头仍可能上行黑画布，轨还在；远端 Tile 要按 video_muted 显示占位，
       不能把黑帧当成「有画面」。 */
    /* Host-muted / camera-off may still uplink a black canvas, so the track remains; the
       remote Tile follows video_muted and shows the placeholder instead of that black
       frame as a picture. */
    var seatID = tile.element.dataset.seatId;
    var occupant = seatID && session.occupants ? session.occupants[seatID] : '';
    var cameraOff = !!(occupant && session.videoMuted && session.videoMuted[occupant]);
    var showPicture = hasVideo && !cameraOff;

    tile.video.hidden = !showPicture;
    tile.placeholder.hidden = showPicture;

    /* 有画面就尝试播放。autoplay 被策略拒绝时不该退回占位：占位表达的是「这个人还没有
       画面」，而 play() 失败仅仅是「浏览器没自动播」。把两者混为一谈会让画面永远不出现，
       而用户本可以点一下播放。

       Attempt playback when there is a picture. A refused autoplay must not fall back to
       the placeholder: the placeholder means "this person has no picture yet", while a
       failed play() only means "the browser did not start it". Conflating the two leaves
       the picture permanently absent even though the user could click play. */
    if (showPicture && tile.video.paused) {
      var played = tile.video.play();
      if (played && played.catch) played.catch(function () { /* 交给浏览器控件 */ });
    }

    if (showPicture) {
      tile.hint.textContent = '';
      tile.element.classList.remove('waiting');
    } else if (cameraOff) {
      tile.hint.textContent = '';
      tile.element.classList.remove('waiting');
    } else if (!resolved) {
      tile.hint.textContent = '接入中';
      tile.element.classList.add('waiting');
    } else {
      /* 已注册但画面还没到。文案说清楚是「马上有」，而不是让占位看起来像静止的。 */
      /* Registered but the picture has not arrived. Say "any moment now" rather than
         leaving the placeholder looking static. */
      tile.hint.textContent = '等待画面';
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

    /* 只把**视频轨**挂给 video 元素，不用整条流。
       整条流里有音频轨，而音视频各挂一个元素时，声音会被播放两遍：video 元素播一次、
       audio 元素播一次，听感上是回声。这不只是「画面判断失真」的问题，是真的出声两次。
       而 video 元素的音频轨又不能简单 muted——用户可能就靠它听声音（比如某些浏览器里
       audio 元素被自动播放策略拒绝）。所以显式只挂视频轨，声音唯一的出口是 audio 元素。

       Only the **video track** goes to the video element, never the whole stream. The whole
       stream carries audio, and with a separate element for each the sound plays twice — once
       from video, once from audio — which is audible as an echo. It is not merely a distorted
       picture check. Nor can the video element's audio simply be muted: some browsers refuse
       autoplay on the audio element, and the video element may be the only way to hear. So the
       video track is attached explicitly and the audio element is the single audio path. */
    /* remoteStreams[mid] 在生产路径上是单轨（见 bindRemoteTrack）。这里取 [0] 只因为
       袋子里本来就只有这一条，不是「多轨里随便挑第一条」。
       remoteStreams[mid] is single-track on the production path (see bindRemoteTrack).
       [0] is that sole track, not "whichever video happens to be first in a shared bag". */
    var videoTracks = stream.getVideoTracks ? stream.getVideoTracks() : [];
    var videoOnly = null;
    if (videoTracks.length) {
      /* 复用已有的那一条容器：每帧都 new MediaStream 会让 video 元素每秒重设一次
         srcObject，画面闪。
         Reuse an existing container: a new MediaStream each time would reset srcObject on the
         video element every frame and make the picture flash. */
      if (tile.videoStream && tile.videoStream.getVideoTracks()[0] === videoTracks[0]) {
        videoOnly = tile.videoStream;
      } else {
        videoOnly = new MediaStream([videoTracks[0]]);
        tile.videoStream = videoOnly;
      }
    }

    /* 同一条容器已经挂着就不要再写 srcObject：重复赋值也会让部分浏览器重开解码，闪一下。
       Skip rewriting srcObject when the same container is already attached: a repeated
       assignment still makes some browsers restart decode and flash. */
    if (tile.video.srcObject !== videoOnly) {
      tile.video.srcObject = videoOnly;
    }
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
    /* 第一次座位快照到来后才允许正式排布：此前 renderLocalTile 若先排一人网格，
       后加入者会先全屏看到自己再切到对端大窗。
       Formal layout is allowed only after the first seat snapshot: if renderLocalTile
       laid out a one-person grid earlier, a late joiner would briefly see themselves
       fullscreen before the remote took the stage. */
    var isFirstSeatSnapshot = !session.seatsReady;
    session.seatsReady = true;
    if (isFirstSeatSnapshot) {
      webroomLog('info', 'seat_update first', {
        seats: (seats || []).filter(function (s) { return !!s.user_id; }).map(function (s) {
          return { seat: s.seat_id, user: s.user_id, resolved: !!s.resolved };
        }),
      });
    }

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
        /* 分析器随窗格一起拆：留着会让一个走了的人永远占着一个 AudioContext 节点，
           而且它的轨已经 ended，每帧都会被 tickSpeech 判为死轨再拆一次。 */
        /* The analyser goes with the tile: keeping it leaves a departed person holding an
           AudioContext node whose track is already ended, detached again every frame by
           tickSpeech. */
        detachSpeechAnalyser(seatID);
      }
    });

    Object.keys(wanted).forEach(function (seatID) {
      var seat = wanted[seatID];
      var tile = session.tiles[seatID];
      if (!tile) {
        tile = session.tiles[seatID] = createRemoteTile(seatID);
        grid.appendChild(tile.element);
      }

      /* 名字跟着占用者走。用 seat_update 的 user_id，不用窗格里残留的状态。
         只有**已有占用者换成另一个人**才清流：首次入座（undefined → user_id）若也清，
         会把 ontrack 刚挂上的画面抹掉，表现为闪一下 → 黑屏 → 再出画。
         The name follows the occupant, taken from seat_update rather than left over in the
         tile. Clear the stream only on a real Seat swap (an existing occupant replaced by
         another): clearing on first occupancy (undefined → user_id) wipes a picture that
         ontrack just attached, which shows as a flash, then black, then the picture again. */
      if (session.occupants[seatID] !== seat.user_id) {
        var previousOccupant = session.occupants[seatID];
        session.occupants[seatID] = seat.user_id;
        tile.name.textContent = seat.user_id;
        tile.placeholder.textContent = initialsOf(seat.user_id);
        if (previousOccupant) {
          /* 座位换人后 mid 不变但 srcObject 要换；ontrack 会再次触发并重新挂，
             这里先清空避免短暂显示上一个占用者的一帧。 */
          /* A Seat swap keeps the mid but must change srcObject. ontrack fires again and
             reattaches; clearing here avoids briefly showing the previous occupant's
             frame. */
          tile.video.srcObject = null;
          tile.video.hidden = true;
          /* 只含视频轨的容器也要清：新占用者是另一颗视频轨，沿用旧容器会把上一个
             人的画面留在里面。
             The video-only container is cleared too: the new occupant is another video track,
             and reusing the container would keep the previous person's picture in it. */
          tile.videoStream = null;
          /* 音频与它的分析器同样要断开：新占用者是另一条流，继续分析旧流会把上一个
             人的声音算成新人的说话高亮。 */
          /* Audio and its analyser must go too: the new occupant is another stream, and
             analysing the old one would attribute the previous person's voice to the
             newcomer. */
          tile.audio.srcObject = null;
          detachSpeechAnalyser(seatID);
          /* 清的是离开的人的静音表项，不是新人的：新人还没自报过。 */
          /* Drop the departed person's mute entry, not the newcomer's: they have not
             reported yet. */
          if (session.mutedUsers) delete session.mutedUsers[previousOccupant];
          if (session.videoMuted) delete session.videoMuted[previousOccupant];
        }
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
        /* 音频那条也要重挂：同一颗源重连时 ontrack 不再触发，只重挂视频会让画面回来
           而声音永久消失——这是最难从界面上发现的一类退化。 */
        /* Audio needs the same retry: ontrack does not fire again for a reconnected source,
           and reattaching only video would bring the picture back while sound vanished for
           good — the kind of regression hardest to spot on screen. */
        if (mids && mids.audio_mid && !isLockedMid(mids.audio_mid)) {
          var audioStream = session.remoteStreams[mids.audio_mid];
          if (audioStream) attachRemoteAudio(seatID, audioStream);
        }
      }

      paintTile(tile, seat.resolved === true);
      syncTileHost(tile, seat.user_id);
    });

    renderLayout();
    syncLocalHostBadge();
    syncRecordingChrome();
    /* 状态帧可能先于座位快照到达：窗格是这里建的，档位文案要跟建格同步一次，否则
       带着关着的麦入会的人会被显示成「禁麦」而不是「恢复麦」。 */
    /* A state frame may land before the seat snapshot: the tiles are created here, so the
       labels sync once along with them — otherwise someone who joined muted would read
       "mute audio" instead of "restore audio". */
    syncRailLabels();
  }

  /* 本地 Tile 每次静音都会重建，徽标写在 renderLocalTile 里。这里补的是「Host 变了
     但本地 Tile 没重建」——转让和离会走的就是这条。 */
  /* The local Tile is rebuilt on every mute, and that path paints the badge.
     This covers "Host changed but the local Tile was not rebuilt", which is
     what a transfer or a leave does. */
  function syncLocalHostBadge() {
    if (!session) return;
    var meta = document.querySelector('.tile[data-mid="local"] .tile-meta');
    if (!meta) return;
    var badge = meta.querySelector('.host-badge');
    var host = isSessionHost();
    if (host && !badge) {
      badge = makeHostBadge(false);
      meta.insertBefore(badge, meta.firstChild);
    } else if (!host && badge) {
      badge.remove();
    }
  }

  function syncTileHost(tile, userID) {
    if (!tile || !tile.hostBadge) return;
    tile.hostBadge.hidden = !isUserHost(userID);
    if (!tile.rail) return;
    var canAct = isSessionHost() && !!userID && userID !== session.userID;
    tile.rail.hidden = !canAct;
    var buttons = tile.rail.querySelectorAll(
      '.tile-transfer, .tile-mute-audio, .tile-mute-video, .tile-record');
    Array.prototype.forEach.call(buttons, function (button) {
      button.dataset.userId = userID || '';
    });
  }

  /* 界面图标库（票 08 起唯一来源）。麦/摄四枚两处共用——侧栏名单与轨按钮画的是同一枚
     斜线关态，视觉语言只有一份，改风格只改这里；录制、停止、转让按同一风格新画：
     24 视窗、1.8 描边、fill none（录制的内点沿用信号柱的 fill currentColor）；
     stopDock 是底栏共享按钮专用的 16px 停止方块，悬停轨与共享悬浮层仍用 14px stop。
     The UI icon set (the single source since ticket 08). The mic/cam four are shared by
     two places — the participant rows and the rail buttons draw the same slashed-off
     variant, one visual language held in one place, a restyle lands here alone; record,
     stop and transfer are drawn in the same style: a 24 box, 1.8 stroke, fill none
     (the record dot borrows the signal bars' fill currentColor); stopDock is the 16px
     stop square for the dock share button, while the rails keep the 14px stop icon. */
  var UI_ICONS = {
    micOff: '<svg viewBox="0 0 24 24" width="14" height="14" aria-hidden="true" fill="none" stroke="currentColor" stroke-width="1.8" stroke-linecap="round" stroke-linejoin="round"><path d="M9 9v3a3 3 0 0 0 5.12 2.12"/><path d="M14 10.34V5a3 3 0 0 0-5.94-.6"/><path d="M17 16.95A7 7 0 0 1 5 12v-2"/><path d="M19 10v2a7 7 0 0 1-.11 1.23"/><path d="M12 19v3"/><path d="m2 2 20 20"/></svg>',
    micOn: '<svg viewBox="0 0 24 24" width="14" height="14" aria-hidden="true" fill="none" stroke="currentColor" stroke-width="1.8" stroke-linecap="round" stroke-linejoin="round"><rect x="9" y="3" width="6" height="11" rx="3"/><path d="M6 11a6 6 0 0 0 12 0M12 17v3M9 20h6"/></svg>',
    camOn: '<svg viewBox="0 0 24 24" width="14" height="14" aria-hidden="true" fill="none" stroke="currentColor" stroke-width="1.8" stroke-linecap="round" stroke-linejoin="round"><rect x="3" y="7" width="12" height="10" rx="2"/><path d="M15 11l6-3v8l-6-3"/></svg>',
    camOff: '<svg viewBox="0 0 24 24" width="14" height="14" aria-hidden="true" fill="none" stroke="currentColor" stroke-width="1.8" stroke-linecap="round" stroke-linejoin="round"><path d="M3 7h10v10H3z"/><path d="M15 11l6-3v8l-6-3"/><path d="M2 2l20 20"/></svg>',
    record: '<svg viewBox="0 0 24 24" width="14" height="14" aria-hidden="true" fill="none" stroke="currentColor" stroke-width="1.8" stroke-linecap="round" stroke-linejoin="round"><circle cx="12" cy="12" r="6"/><circle cx="12" cy="12" r="2.4" fill="currentColor" stroke="none"/></svg>',
    stop: '<svg viewBox="0 0 24 24" width="14" height="14" aria-hidden="true" fill="none" stroke="currentColor" stroke-width="1.8" stroke-linecap="round" stroke-linejoin="round"><rect x="7" y="7" width="10" height="10" rx="1.5"/></svg>',
    /* 底栏专用 16px 停止方块：与底栏其它图标同尺寸，方块本身比悬停轨的 14px 版更大。 */
    /* Dock-only 16px stop square: matches the other dock icons and draws a larger square
       than the 14px rail variant. */
    stopDock: '<svg viewBox="0 0 24 24" width="16" height="16" aria-hidden="true" fill="none" stroke="currentColor" stroke-width="1.8" stroke-linecap="round" stroke-linejoin="round"><rect x="6" y="6" width="12" height="12" rx="2.5"/></svg>',
    transfer: '<svg viewBox="0 0 24 24" width="14" height="14" aria-hidden="true" fill="none" stroke="currentColor" stroke-width="1.8" stroke-linecap="round" stroke-linejoin="round"><path d="M4 8h13l-3-3"/><path d="M20 16H7l3 3"/></svg>',
    fullscreen: '<svg viewBox="0 0 24 24" width="14" height="14" aria-hidden="true" fill="none" stroke="currentColor" stroke-width="1.8" stroke-linecap="round" stroke-linejoin="round"><path d="M8 3H3v5"/><path d="M16 3h5v5"/><path d="M8 21H3v-5"/><path d="M16 21h5v-5"/></svg>',
    fullscreenExit: '<svg viewBox="0 0 24 24" width="14" height="14" aria-hidden="true" fill="none" stroke="currentColor" stroke-width="1.8" stroke-linecap="round" stroke-linejoin="round"><path d="M3 8h5V3"/><path d="M16 3v5h5"/><path d="M21 16h-5v5"/><path d="M8 21v-5H3"/></svg>',
    /* 共享声音开关用喇叭而不是麦：关的是这路流的声音，不是谁的麦克风。 */
    /* The share sound toggle uses a speaker, not a mic: what is being switched is
       the sound of that stream, not anybody's microphone. */
    volumeOn: '<svg viewBox="0 0 24 24" width="14" height="14" aria-hidden="true" fill="none" stroke="currentColor" stroke-width="1.8" stroke-linecap="round" stroke-linejoin="round"><path d="M11 5 6 9H3v6h3l5 4z"/><path d="M15.5 8.5a5 5 0 0 1 0 7"/></svg>',
    volumeOff: '<svg viewBox="0 0 24 24" width="14" height="14" aria-hidden="true" fill="none" stroke="currentColor" stroke-width="1.8" stroke-linecap="round" stroke-linejoin="round"><path d="M11 5 6 9H3v6h3l5 4z"/><path d="m16 9.5 5 5"/><path d="m21 9.5-5 5"/></svg>',
    /* 共享画质菜单用底栏「分辨率」同一副线稿。 */
    /* The share quality menu uses the dock resolution button's own glyph. */
    tier: '<svg viewBox="0 0 24 24" width="14" height="14" aria-hidden="true" fill="none" stroke="currentColor" stroke-width="1.8" stroke-linecap="round" stroke-linejoin="round"><rect x="3" y="6" width="18" height="12" rx="2"/><path d="M8 12h8"/></svg>',
  };

  /* 轨按钮的内容一颗心（票 08）：图标+文字一次写全，title/aria-label 恒为全文——文字
     被 labels 开关藏起来时，悬停提示与读屏仍读得到完整动作。
     One heart for rail button content (ticket 08): icon and text in one write, with
     title/aria-label always carrying the full words — when the labels toggle hides the
     text, the hover tip and the screen reader still read the whole action. */
  function setRailButtonContent(button, icon, text, fullLabel) {
    button.innerHTML = icon + '<span class="rail-text">' + text + '</span>';
    var label = fullLabel || text;
    button.title = label;
    button.setAttribute('aria-label', label);
  }

  /* 档位文案与图标一份来源：远端轨与本地轨都从这里取「关着→恢复 / 开着→禁」。
     图标跟**状态**：关着＝斜线，开着＝无斜线；文案仍是下一步动作。
     One source for the action label and its icon: both the remote rails and the local
     rail take "off -> restore / on -> mute" from here. The icon follows **state**:
     off is the slash glyph, on is the plain one; the words still name the next action. */
  function setMediaRailLabel(button, kind, off) {
    if (kind === 'audio') {
      setRailButtonContent(button, off ? UI_ICONS.micOff : UI_ICONS.micOn, off ? '恢复麦' : '禁麦');
    } else {
      setRailButtonContent(button, off ? UI_ICONS.camOff : UI_ICONS.camOn, off ? '恢复摄' : '禁摄');
    }
  }

  /*
   * 远端轨按钮的档位随 state 帧翻（票 05）。远端窗格建一次不重建，文案只能就地改；
   * 本地窗格每次状态变化都整体重建（renderLocalTile），不需要这里管。
   *
   * The remote rails' labels follow the state frames (ticket 05). A remote tile is built
   * once and never rebuilt, so its labels are updated in place; the local tile is rebuilt
   * wholesale on every state change (renderLocalTile) and needs no part here.
   */
  function syncRailLabels() {
    if (!session) return;
    Object.keys(session.tiles).forEach(function (seatID) {
      var userID = session.occupants[seatID];
      if (!userID) return;
      var tile = session.tiles[seatID].element;
      var audioOff = !!(session.mutedUsers && session.mutedUsers[userID] === true);
      var videoOff = !!(session.videoMuted && session.videoMuted[userID] === true);
      var audioButton = tile.querySelector('.tile-mute-audio');
      if (audioButton) setMediaRailLabel(audioButton, 'audio', audioOff);
      var videoButton = tile.querySelector('.tile-mute-video');
      if (videoButton) setMediaRailLabel(videoButton, 'video', videoOff);
    });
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

    /* 远端的**声音**必须靠一个 audio 元素播放，不能靠上面那个 video 元素：那个元素的
       srcObject 只挂视频轨（见 attachStreamToSeat）。元素本身隐藏，但它仍然出声——
       hidden 不影响音频。分析器接在同一条流上，不接 destination，所以不会回声。

       Remote **sound** must come from an audio element of its own, not the video one above:
       that one's srcObject carries only the video track (see attachStreamToSeat). The element
       is hidden and still plays — hidden does not affect audio. The analyser hangs off the same
       stream and never connects to destination, so there is no echo. */
    var audio = document.createElement('audio');
    audio.autoplay = true;
    audio.hidden = true;
    element.appendChild(audio);

    /* 占位用名字首字母，与原型一致。没有画面时它就是唯一能区分人的东西。 */
    /* The placeholder shows name initials, as in the prototype. With no picture it is
       the only thing telling people apart. */
    var placeholder = document.createElement('div');
    placeholder.className = 'tile-placeholder';
    element.appendChild(placeholder);

    var meta = document.createElement('div');
    meta.className = 'tile-meta';
    var hostBadge = makeHostBadge(true);
    meta.appendChild(hostBadge);

    var name = document.createElement('span');
    name.className = 'tile-name';
    meta.appendChild(name);
    element.appendChild(meta);

    /* 主持动作只在这条悬停轨上：禁麦/恢复麦、禁摄/恢复摄、录制、转让。名单里没有这些
       按钮。非 Host 整条轨隐藏。自己的录制与媒体开关在本地 Tile 上。 */
    /* Host actions live only on this hover rail: mute/restore audio, mute/restore video,
       record, transfer. The participant list has none of them. A non-Host
       never sees the rail. Recording yourself — and your own media toggles — are on the
       local Tile. */
    var rail = document.createElement('div');
    rail.className = 'tile-rail';
    rail.hidden = true;
    /* railButton 只搭骨架（元素/类名/点击/入轨），内容一律由 setRailButtonContent 或
       setMediaRailLabel 另起一笔——构造与更新走同一条内容路，才不会两处各写一份。 */
    /* railButton scaffolds only (element/class/click/append); the content always comes
       from setRailButtonContent or setMediaRailLabel — construction and updates share one
       content path instead of two diverging ones. */
    function railButton(className, onClick) {
      var button = document.createElement('button');
      button.type = 'button';
      button.className = className;
      button.addEventListener('click', function (event) {
        event.preventDefault();
        event.stopPropagation();
        onClick(button);
      });
      rail.appendChild(button);
      return button;
    }
    function railTarget(button) {
      if (!session || !session.ws || session.ws.readyState !== WebSocket.OPEN) return '';
      var target = button.dataset.userId;
      if (!target || target === session.userID) return '';
      return target;
    }
    /* 两个媒体按钮一个形状（票 05）：kind 决定读哪张状态表、动哪个标志。点击时现读
       状态——关着发 host_unmute，开着发 host_mute，按钮永远对着真实状态行动，而不是
       构造那一刻的快照。 */
    /* The two media buttons are one shape (ticket 05): the kind decides which state table
       to read and which flag to move. The click re-reads the state — off sends
       host_unmute, on sends host_mute — so the button always acts on reality rather than
       on the snapshot from construction time. */
    function railMuteButton(kind) {
      var audio = kind === 'audio';
      var button = railButton(
        'tile-mute ' + (audio ? 'tile-mute-audio' : 'tile-mute-video'),
        function (btn) {
          var target = railTarget(btn);
          if (!target) return;
          var table = audio ? session.mutedUsers : session.videoMuted;
          var off = !!(table && table[target] === true);
          sendFrame({ method: off ? 'host_unmute' : 'host_mute', user_id: target, audio: audio, video: !audio });
        });
      /* 初值马上交给档位函数起笔（票 08：图标与文字同翻），状态帧到了由
         syncRailLabels 纠正。 */
      /* The initial value goes straight through the level helper (ticket 08: the icon
         starts with the text); later state frames correct it via syncRailLabels. */
      setMediaRailLabel(button, kind, false);
      return button;
    }
    railMuteButton('audio');
    railMuteButton('video');
    var transferButton = railButton('tile-transfer', function (button) {
      /* 录制进行中变灰但仍可点。点了只说明原因，不发转让帧。 */
      /* Grey while a recording is active, but still clickable. The click only
         explains why, and does not send a transfer. */
      if (session && session.recordingUserID) {
        showToast(rejectText('TRANSFER_BLOCKED', ''));
        return;
      }
      if (button.disabled) return;
      var target = railTarget(button);
      if (!target) return;
      sendFrame({ method: 'transfer_host', user_id: target });
    });
    setRailButtonContent(transferButton, UI_ICONS.transfer, '转让');
    var recordButton = railButton('tile-record', function (button) {
      if (button.disabled) return;
      sendRecordToggle(button.dataset.userId);
    });
    setRailButtonContent(recordButton, UI_ICONS.record, '录制');
    element.appendChild(rail);

    var hint = document.createElement('span');
    hint.className = 'tile-hint';
    element.appendChild(hint);

    /* 连接质量点。初始为 unknown：流还没到就说「差」会让每个窗格一入会就报错。
       文案统一由 paintQuality 写，不在这里另设一份——title 与 aria-label 分两处写迟早
       会不一致。
       The connection-quality dot. Unknown at first: saying "poor" before the stream arrives
       would put an error on every tile the moment you join. The label is written by
       paintQuality alone; setting it here as well would eventually disagree.
     */
    var qualityDot = document.createElement('span');
    element.appendChild(qualityDot);

    var tile = {
      element: element,
      video: video,
      audio: audio,
      placeholder: placeholder,
      name: name,
      hint: hint,
      quality: qualityDot,
      hostBadge: hostBadge,
      rail: rail,
      /* video 元素专用的「只有视频轨」容器，见 attachStreamToSeat。
         The video element's video-only container; see attachStreamToSeat. */
      videoStream: null,
    };
    paintQuality(tile, 'unknown');
    return tile;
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

     几何本身由 layout.js 的纯函数给出，这里只负责量容器并把它写成 CSS。**列数不再
     写死**：窗格区的宽度跟着侧栏是否常驻而变（常驻时视口减 320px，抽屉时全宽），
     所以列数必须由容器尺寸与人数算出来。规则与单测都在 layout.js 那边。

     量容器用 getBoundingClientRect 而不是 clientWidth：clientWidth 取整，窗格区
     宽度是分数像素时两者会差半像素，算出来的行高与浏览器实际排出来的对不上。

     Only visible tiles count: a hidden tile still occupies a grid cell, and not excluding
     it would leave two empty slots in a single-person room.

     The geometry itself comes from layout.js's pure functions; this only measures the
     container and writes the result as CSS. The **column count is no longer hardcoded**:
     the tile area's width follows whether the column on the right is docked (the viewport
     minus 320px) or a drawer (the full width), so the count has to come from the container
     size and the head count. The rule and its unit tests live over there in layout.js.

     The container is measured with getBoundingClientRect rather than clientWidth:
     clientWidth rounds, and the tile area's width is fractional, so the two differ by half
     a pixel and the row height the arithmetic produces would not match the one the browser
     lays out. */
  function relayoutGrid() {
    var visible = visibleTiles();
    var box = grid.getBoundingClientRect();
    var geometry = WebRoomLayout.gridFor(visible.length, box.width, box.height);
    /* 列宽用算出来的像素封顶，而不是无界 1fr：letterbox 时 tileWidth 小于「均分容器」，
       1fr 会把窗格再拉回满宽，高度再次撑破。justify-content: center（CSS）吃掉两侧留白。
       Cap each track at the computed tileWidth rather than unbounded 1fr: when letterboxing,
       tileWidth is narrower than an equal share, and 1fr would stretch the tile back to full
       width and blow the height again. justify-content: center (in CSS) takes the side gaps. */
    grid.style.gridTemplateColumns =
      'repeat(' + geometry.columns + ', minmax(0, ' + geometry.tileWidth + 'px))';
    /* 行高是 auto：窗格保持 16:9，高度由宽度推出来，写死 1fr 会把窗格拉成别的比例。 */
    /* The row height is auto: the tiles keep 16:9 and their height follows from their width,
       while a fixed 1fr would stretch them into a different ratio. */
    grid.style.gridTemplateRows = 'repeat(' + geometry.rows + ', auto)';
    /* 比例与间隙只有一份来源：写进自定义属性，CSS 从那儿读。 */
    /* The ratio and the gap have exactly one source: they are written out as custom
       properties and the CSS reads them from there. */
    grid.style.setProperty('--webroom-tile-aspect', String(WebRoomLayout.TILE_ASPECT));
    grid.style.setProperty('--webroom-tile-gap', WebRoomLayout.TILE_GAP + 'px');
  }

  /* 一人在房时名字胶囊没有对照物，藏掉；「已静音」仍要反馈，只动 .tile-name。
     With one tile there is no one else to label against, so hide the name pill. The mute
     badge still has to show feedback, so only .tile-name is touched. */
  function syncSoloNameVisibility(visibleCount) {
    var solo = visibleCount <= 1;
    document.querySelectorAll('.tile .tile-name').forEach(function (el) {
      el.hidden = solo;
    });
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

    if (session.shareTile && !session.shareTile.element.hidden) {
      result.push({ id: 'share', element: session.shareTile.element });
    }

    Object.keys(session.tiles).forEach(function (seatID) {
      var element = session.tiles[seatID].element;
      if (element.hidden) return;
      result.push({ id: seatID, element: element });
    });

    return result;
  }

  function tileIDOf(element) {
    if (element.dataset.mid === 'local') return 'local';
    if (element.dataset.mid === 'share') return 'share';
    return element.dataset.seatId || '';
  }

  /*
   * 按 pin 状态把窗格放到网格、主舞台或胶片条。
   *
   * 窗格元素是**移动**而不是重建：从文档里摘下再插回去，<video> 的 srcObject 与播放
   * 位置都保留（HTML 规范如此，只有 load() 才会重置）。重建会丢掉已挂的流，而流是
   * 缓存在 session.remoteStreams 里的，重建后要重新 attach，多一条会出错的路径。
   *
   * 视图形状（网格、主舞台、底条、两人小窗、切换按钮）都由 layout.js 的 planView 算出来，
   * 这里不判断，只执行。因此「被 pin 者离开自动清掉 Pin」不需要额外分支：id 不在可见
   * 集合里 planView 就清掉它（共享期间则回到 Share 大窗）。
   *
   * Places tiles into the grid, the stage, or the strip according to the pin state.
   *
   * Tiles are *moved*, never rebuilt: detaching and re-inserting an element keeps a
   * <video>'s srcObject and playback position (per the HTML spec, only load() resets it).
   * Rebuilding would drop the attached stream, which is cached in session.remoteStreams,
   * adding a path that can go wrong.
   *
   * The view shape (grid, stage, strip, two-person pip, view switch) all comes from
   * layout.js's planView; this only executes it. So "clear the pin when the pinned person
   * leaves" needs no extra branch: an id absent from the visible set is cleared by planView
   * (and with a share active the stage falls back to Share).
   */
  /* 侧栏收起标签的顶边跟当前可见窗格的顶边对齐：网格居中留白时，窗格顶边低于网格容器
     顶边，所以量第一个可见窗格而不是写死容器偏移。没有窗格时退回 12px。 */
  /* The collapsed-column tab's top edge follows the top of the visible tiles: when the grid
     centers with slack, the tiles start below the grid container, so measure the first
     visible tile instead of hardcoding the container offset. Falls back to 12px without
     tiles. */
  function positionSidebarHandle() {
    if (!btnSidebarOpen) return;
    var stageEl = document.querySelector('.meeting-stage');
    if (!stageEl) return;
    var top = 12;
    var container = stageView.hidden ? grid : stage;
    var list = container.querySelectorAll('.tile');
    var tile = null;
    for (var i = 0; i < list.length; i++) {
      var rect = list[i].getBoundingClientRect();
      if (rect.width > 0 && rect.height > 0) {
        tile = list[i];
        break;
      }
    }
    if (tile) {
      var stageRect = stageEl.getBoundingClientRect();
      var tileRect = tile.getBoundingClientRect();
      top = Math.round(Math.max(0, tileRect.top - stageRect.top));
    }
    btnSidebarOpen.style.top = top + 'px';
  }

  /* 只清掉容器里除 keep 之外的孩子：真全屏元素一旦被移出或重新挂载就会退出全屏。 */
  /* Remove every child except keep: removing or re-appending a fullscreen element exits
     fullscreen. */
  function removeChildrenExcept(container, keep) {
    var child = container.firstChild;
    while (child) {
      var next = child.nextSibling;
      if (child !== keep) container.removeChild(child);
      child = next;
    }
  }

  function renderLayout() {
    if (!session) return;

    /* 座位表未到：藏起网格与主舞台，只留「正在进入会议…」，避免后加入者先闪本地全屏。
       Seats not ready yet: hide grid and stage, show "entering…", so a late joiner does
       not flash local-fullscreen. */
    if (!session.seatsReady) {
      showEnteringOverlay();
      webroomLog('info', 'layout deferred', { seatsReady: false });
      return;
    }
    if (meetingJoining) meetingJoining.hidden = true;
    /* 共享节点与按钮、徽标每次重排前对齐到当前共享状态：座位快照、共享就绪翻转、
       本地预览开始/结束都汇到这里，视图不会读到陈旧节点。 */
    /* Align share nodes, button and badges to the current share state before every layout:
       seat snapshots, share-ready flips, and local preview start/end all converge here, so
       the view never reads stale nodes. */
    syncShareVisuals();
    /* 真全屏期间的共享格不能被移出 DOM 或重新挂载（浏览器会立刻退全屏）：
       重排跳过它，等退出全屏的事件再按当前视图排一次。 */
    /* The share tile in real fullscreen must not be removed or re-appended (the browser
       exits fullscreen immediately): a relayout skips it and leaves the placement until
       the exit event re-runs the layout. */
    var fullscreenShare = (isShareFullscreen() && session.shareTile)
      ? session.shareTile.element : null;

    var tiles = visibleTiles();
    var byID = Object.create(null);
    var order = [];
    tiles.forEach(function (t) {
      byID[t.id] = t.element;
      order.push(t.id);
    });
    syncSoloNameVisibility(order.length);
    /* 视图规则都集中到 layout.js 的 planView：单人归一网格并清 Pin；共享期间没有
       Pinned Member 时大窗是 Share（被 Pin 的 Member 走了也回到 Share）；钉住某位
       Member 时该 Member 在大窗、Share 进底条；两人无共享且还没点时默认对方在大窗
       （这个默认不写回 Pin）。这里只执行算出来的结果。
       All view rules are centralized in layout.js's planView: solo normalizes to the grid
       and drops the pin; during a share the stage is Share when no Member is pinned (a
       departed pin returns to Share); pinning a Member puts that Member on stage with Share
       in the strip; two people without a share default the other person to the stage
       (without storing that default as a pin). This only executes the result. */
    var plan = WebRoomLayout.planView(order, session.pinned, !!effectiveShareOwner(),
      !!session.shareZoom);
    session.pinned = plan.pinned;
    /* 共享放大模式隐藏侧栏（含右上角标签），只留窗格区；顶栏、底栏与窗格本身不动。 */
    /* Share zoom hides the right column (and its top-right tab) and leaves the tile area;
       the top bar, dock and tiles stay as they are. */
    meetingScreen.classList.toggle('share-zoom', !!plan.zoom);

    webroomLog('info', 'layout', {
      order: order.slice(),
      stage: plan.stage,
      grid: !!plan.grid,
      zoom: !!plan.zoom,
      pinned: session.pinned,
    });

    order.forEach(function (id) {
      byID[id].classList.remove('pip-float');
      byID[id].style.left = '';
      byID[id].style.top = '';
      byID[id].style.right = '';
      byID[id].style.bottom = '';
      var oldPin = byID[id].querySelector('.tile-pin');
      if (oldPin) oldPin.remove();
    });

    if (plan.grid) {
      var fullscreenInStageView = !!(fullscreenShare && stageView.contains(fullscreenShare));
      stageView.hidden = !fullscreenInStageView;
      if (fullscreenShare && strip.contains(fullscreenShare)) strip.hidden = false;
      grid.hidden = false;
      /* 网格里按 order 重排一次：pin 期间搬走的元素要回到网格，原位置已经在它后面了。
         每次都按 order 重排而不是「插回记下的下标」，因为下标会随增删失效。
         Reorder inside the grid once: elements that left for the stage must come back, and
         their old slot is behind something else now. Reordering by order every time beats
         "insert back at the recorded index", because recorded indices go stale.
         appendChild 对已在 grid 里的元素是移动，不是复制。 */
      /* appendChild on an element already in the grid moves it, never copies it. */
      order.forEach(function (id) {
        if (byID[id] === fullscreenShare) return;
        grid.appendChild(byID[id]);
      });
      relayoutGrid();
      renderViewSwitch(plan);
      renderSidebar();
      positionSidebarHandle();
      applyShareZoomTransform(false);
      return;
    }

    /* pin 状态：网格让位给主舞台 + 胶片条。网格里的元素先全部摘出去，避免同一个
       <video> 同时存在于两处。全屏中的共享格留在原父节点里，不摘也不重新挂。
       Pinned: the grid yields to the stage plus strip. Every element leaves the grid first so
       one <video> is never in two places at once. A fullscreen share tile stays in its
       current parent: it is neither removed nor re-appended. */
    grid.hidden = !(fullscreenShare && grid.contains(fullscreenShare));
    stageView.hidden = false;

    removeChildrenExcept(stage, fullscreenShare);
    removeChildrenExcept(strip, fullscreenShare);
    if (byID[plan.stage] !== fullscreenShare) stage.appendChild(byID[plan.stage]);

    /* 两人：小窗叠在大窗右下角（或拖过的位置），不画底条。有共享时把 plan.pip 置假：
       Share 不落两人小窗，大窗加底条。 */
    /* Two people: the small window sits on the stage's bottom-right (or wherever it was
       dragged). There is no strip. With a share plan.pip is false: Share never uses the
       two-person pip and the stage keeps the strip. */
    if (plan.pip) {
      var pip = byID[plan.strip[0]];
      pip.classList.add('pip-float');
      stage.appendChild(pip);
      if (session.pip) {
        var bounds = stage.getBoundingClientRect();
        /* 钳位的边界用 layout 模块里的小窗尺寸常量算，不用在这里再写死一遍数字：
           舞台可能比上次记位置时小，记下的比例位置要保证小窗整个落在舞台内。
           拖动路径不走常量——它量窗格的实际尺寸。
           The clamp goes through the layout module's pip size constants instead of
           restating the numbers here: the stage may be smaller than when the position
           was remembered, and the proportional position must keep the whole pip inside.
           The drag path skips the constants — it measures the tile as laid out. */
        var px = Math.max(8, Math.min(session.pip.x * bounds.width, Math.max(8, bounds.width - WebRoomLayout.PIP_W - 8)));
        var py = Math.max(8, Math.min(session.pip.y * bounds.height, Math.max(8, bounds.height - WebRoomLayout.PIP_H - 8)));
        pip.style.left = px + 'px';
        pip.style.top = py + 'px';
        pip.style.right = 'auto';
        pip.style.bottom = 'auto';
      }
      strip.hidden = !(fullscreenShare && strip.contains(fullscreenShare));
      renderViewSwitch(plan);
      renderSidebar();
      positionSidebarHandle();
      applyShareZoomTransform(false);
      return;
    }

    strip.hidden = !!plan.zoom && !(fullscreenShare && strip.contains(fullscreenShare));
    var stripIDs = WebRoomLayout.orderStrip(plan.strip, session.frontPins);
    stripIDs.forEach(function (id) {
      if (byID[id] === fullscreenShare) return;
      strip.appendChild(byID[id]);
    });
    /* 底条小窗：普通 200px，Share 格 400px（16:9 下 400×225）。放得下就居中；
       放不下出滚动条，并给每个小窗一个图钉。
       Small strip windows: ordinary ones stay 200px and the Share tile is 400px
       (400x225 at 16:9). They center when they fit; past that the row scrolls and
       each small window grows a pin. */
    if (!plan.zoom) {
      var need = 0;
      stripIDs.forEach(function (id, index) {
        if (index > 0) need += 8;
        need += id === 'share'
          ? WebRoomLayout.SHARE_STRIP_TILE_W
          : WebRoomLayout.STRIP_TILE_W;
      });
      var scrolling = need > strip.clientWidth + 1;
      strip.classList.toggle('is-scroll', scrolling);
      if (scrolling) {
        stripIDs.forEach(function (id) {
          var pin = document.createElement('button');
          pin.type = 'button';
          pin.className = 'tile-pin' + (session.frontPins.indexOf(id) >= 0 ? ' on' : '');
          pin.setAttribute('data-pin', id);
          pin.setAttribute('aria-label', session.frontPins.indexOf(id) >= 0 ? '取消固定' : '固定到最前');
          pin.innerHTML = '<svg viewBox="0 0 24 24" width="14" height="14" aria-hidden="true" fill="none" stroke="currentColor" stroke-width="1.8" stroke-linecap="round" stroke-linejoin="round"><path d="M8 4h8v2l-1 5h3v2h-5.2L12 20l-.8-7H6v-2h3L8 6z"/></svg>';
          byID[id].appendChild(pin);
        });
      }
    }
    renderViewSwitch(plan);
    renderSidebar();
    positionSidebarHandle();
    applyShareZoomTransform(false);
  }

  /*
   * 视图切换控件。它显示的是「谁被钉住了」这一个状态，不是第二套真相：钉住即演讲，
   * 取消钉住即网格。点按钮只是把钉住状态改掉，所以按钮的按下态永远跟画面一致。
   * 显示与按下态来自 layout.js 的 planView：不超过两人且没有共享时藏起来，有共享时
   * 即使只有两格（包括 solo + Share）也保持可见可用。
   *
   * The view switch. It shows the one state that is "who is pinned" rather than a second
   * source of truth: pinned means speaker, unpinned means grid. The buttons only change the
   * pin, so the pressed state always agrees with what is on screen. Visibility and pressed
   * state come from layout.js's planView: hidden at two or fewer tiles without a share, and
   * visible and usable with a share even at two tiles (including solo plus Share).
   */
  function renderViewSwitch(plan) {
    if (plan.switchHidden) {
      viewSeg.hidden = true;
      return;
    }
    viewSeg.hidden = false;
    btnViewGrid.setAttribute('aria-pressed', plan.gridPressed ? 'true' : 'false');
    btnViewFocus.setAttribute('aria-pressed', plan.focusPressed ? 'true' : 'false');
  }

  /*
   * 参会者列表。只读。转让不在这里，在 Tile 的悬停轨上。
   *
   * 每一行同一行：Host 徽标、名字、「共享中」徽标、麦克风、摄像头、信号格；本地那个标「你」。
   * Host 那一行在最前，其余人保持「自己，再按座位号」的先后。
   * 徽标只跟着快照里的 host_user_id 与当前共享者，不自己猜。有共享时共享者那一行标「共享中」。
   *
   * 麦克风来自 state 的 audio_muted，摄像头来自同一帧的 video_muted。表里没有这个人，
   * 说明他还没自报过——那是「不知道」，不是「关掉」，所以图标画成灰的。
   *
   * The participants list. Read-only. Transfer is not here; it is on the Tile hover rail.
   *
   * Each row is one line: Host badge, name, 「共享中」 badge, microphone, camera, signal bars;
   * the local one is marked "you". The Host row is first; everyone else stays in the order
   * "you, then the others by seat number". The badge follows host_user_id from the snapshot
   * and the current sharer, and is not guessed. While a share runs its sharer's row carries
   * 「共享中」.
   *
   * The microphone comes from audio_muted and the camera from video_muted on the same
   * state frame. Somebody missing from that table has not reported yet — that is
   * "unknown", not "off", so the icon is drawn grey.
   */
  function renderSidebar() {
    if (!session) return;
    var shareOwner = effectiveShareOwner();

    /* 先放自己，再按座位号放别人，然后把 Host 提到第一行。其余人的先后不动。 */
    /* List yourself first, then the others by seat number, then move the Host
       row to the top. Everyone else keeps that order. */
    var people = [{
      id: 'local',
      name: session.userID,
      self: true,
      host: isSessionHost(),
      sharing: !!shareOwner && shareOwner === session.userID,
      muted: !session.micOn,
      cameraOff: !session.camOn,
      /* 自己的档位来自上行统计（tickQuality 每 5 秒写 selfQualityLevel），不再写死
         unknown 灰柱（票 04）。 */
      /* The local level comes from the uplink stats (tickQuality writes selfQualityLevel
         every 5 seconds) instead of a hardcoded unknown grey (ticket 04). */
      quality: session.selfQualityLevel || 'unknown',
    }];

    Object.keys(session.occupants).forEach(function (seatID) {
      var userID = session.occupants[seatID];
      if (!userID) return;
      var tile = session.tiles[seatID];
      people.push({
        id: seatID,
        name: userID,
        self: false,
        host: isUserHost(userID),
        sharing: !!shareOwner && shareOwner === userID,
        muted: !!(session.mutedUsers && session.mutedUsers[userID] === true),
        cameraOff: !!(session.videoMuted && session.videoMuted[userID] === true),
        quality: (tile && qualityLevelOf(tile)) || 'unknown',
      });
    });
    people.sort(function (a, b) {
      if (a.host === b.host) return 0;
      return a.host ? -1 : 1;
    });

    peopleList.textContent = '';
    people.forEach(function (person) { peopleList.appendChild(peopleRow(person)); });
    peopleCount.textContent = String(people.length);
  }

  /* 头像的色相由名字推出来：同一个名字永远同一个颜色，不同名字大概率不同色。 */
  /* The avatar's hue comes from the name: the same name always gets the same colour, and
     different names most likely get different ones. */
  function avatarHue(name) {
    var sum = 0;
    for (var i = 0; i < name.length; i++) sum += name.charCodeAt(i);
    return sum % 360;
  }

  /*
   * 窗格上的质量点是用颜色区分档位的，侧栏里改用柱状：色觉障碍的人也能读出档位。柱子由
   * quality.js 画（纯函数），颜色由 CSS 给。
   * The tile's quality dot tells the levels apart by colour alone; the column uses bars
   * instead, so the level is readable without colour vision. The bars are drawn by
   * quality.js (pure) and coloured by the CSS.
   */
  function qualityLevelOf(tile) {
    return tile.qualityLevel || null;
  }

  function peopleRow(person) {
    var item = document.createElement('li');
    item.className = 'people-row';
    item.dataset.id = person.id;

    var avatar = document.createElement('span');
    avatar.className = 'people-avatar';
    avatar.textContent = initialsOf(person.name);
    avatar.style.setProperty('--people-avatar',
      'hsl(' + avatarHue(person.name) + ' 45% 55%)');
    item.appendChild(avatar);

    /* 左：主持徽标、共享中徽标、名字、「你」。右：麦、摄、信号格。一行，不换行。
       共享中与主持一样放在名字前。 */
    /* Left: Host badge, sharing badge, name, "you". Right: mic, camera, signal bars. One
       line. The sharing badge sits before the name, like the Host badge. */
    var ident = document.createElement('span');
    ident.className = 'people-ident';
    if (person.host) ident.appendChild(makeHostBadge(false));
    if (person.sharing) {
      var shareBadge = document.createElement('span');
      shareBadge.className = 'people-share-badge';
      shareBadge.textContent = '共享中';
      ident.appendChild(shareBadge);
    }
    var name = document.createElement('span');
    name.className = 'people-name';
    name.textContent = person.name;
    ident.appendChild(name);
    if (person.self) {
      var you = document.createElement('span');
      you.className = 'people-you';
      you.textContent = '你';
      ident.appendChild(you);
    }
    item.appendChild(ident);

    var status = document.createElement('span');
    status.className = 'people-status';

    var mic = document.createElement('span');
    mic.className = 'people-icon people-mic' + (person.muted ? ' off' : '');
    mic.setAttribute('aria-label', person.muted ? '已静音' : '麦克风开着');
    mic.innerHTML = person.muted ? UI_ICONS.micOff : UI_ICONS.micOn;
    status.appendChild(mic);

    var camOn = !person.cameraOff;
    var cam = document.createElement('span');
    cam.className = 'people-icon people-cam' + (camOn ? '' : ' off');
    cam.setAttribute('aria-label', camOn ? '摄像头开着' : '摄像头已关');
    cam.innerHTML = camOn ? UI_ICONS.camOn : UI_ICONS.camOff;
    status.appendChild(cam);

    var level = person.quality || 'unknown';
    var quality = document.createElement('span');
    quality.className = 'people-icon';
    quality.setAttribute('aria-label', WebRoomQuality.labelFor(level));
    quality.dataset.quality = level;
    quality.innerHTML = WebRoomQuality.iconFor(level);
    status.appendChild(quality);

    item.appendChild(status);
    return item;
  }

  /* ---------------- 信令 ---------------- */

  /*
   * 发出去的协议帧数（不含保活 ping）。
   *
   * 存在的理由是「pin 是纯本地状态，不发送任何报文」这条要求要能验证：光看协商次数
   * 不增长不够——pin 完全可能走一条不碰 SDP 的报文。计数把这件事变成可断言的。
   *
   * The number of protocol frames sent, keepalive pings excluded.
   *
   * It exists so that "the pin is local state and sends no message" can be asserted: a
   * steady negotiation count is not enough, because a pin could perfectly well travel in a
   * frame that never touches the SDP. The counter makes it observable.
   */
  var sentFrames = 0;

  function sendFrame(frame) {
    sentFrames += 1;
    session.ws.send(JSON.stringify(frame));
  }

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

    session = { ws: ws, roomID: roomID, userID: userID, token: token, joined: false,
                /* 收到 join_accept 后置真。断线从那时退回入会屏，不等本地轨挂上。
                   joined 仍是「轨已挂上」，自报状态和关页时的 leave 继续看它。
                   Set once join_accept has been handled. A drop from then on returns to the
                   join screen without waiting for local tracks. joined still means the tracks
                   are attached; the state report and the leave on page hide keep reading it. */
                admitted: false,
                /* 收到 join_accept 时的本地墙钟毫秒数，「已加入时长」从它起算。 */
                /* The local wall-clock milliseconds at join_accept; the joined duration is
                   measured from it. */
                joinedAt: 0,
                joinedWithoutVideo: false,
                pc: null, localStream: null,
                /* 入会应答里的 ICE 服务器，共享连接复用同一组。 */
                /* ICE servers from join_accept, reused by the share connection. */
                iceServers: [],
                /* 共享状态。shareUserID/shareResolved 来自 seat_update；本地捕获与共享
                   PC 的凭据留在本页，直到停止或清理。 */
                /* Share state. shareUserID/shareResolved come from seat_update; the local
                   capture and share PC credentials stay on this page until stopped or cleaned. */
                shareUserID: '', shareResolved: false,
                sharePc: null, shareStream: null,
                shareVideoTrack: null, shareAudioTrack: null, shareVideoSender: null,
                shareLocalActive: false,
                shareStarting: false, shareStartSent: false,
                shareStopPending: false,
                shareTxn: null, shareStopTxn: null, shareTimer: null,
                abortedShareStartTxn: null, hostShareStopTxn: null,
                shareTile: null, shareAudio: null, shareMids: null, shareViewOwner: '',
                /* 观看者本端的共享声音开关。shareAudioMutedFor 记它属于哪位共享者，
                   换人或共享结束就复位。shareHasAudio 由包计数轮询维护，
                   shareAudioPackets 是上一轮读到的累计包数。 */
                /* The viewer-side share sound switch. shareAudioMutedFor remembers
                   which sharer it belongs to and resets when that changes.
                   shareHasAudio is maintained by the packet-count poll;
                   shareAudioPackets is the cumulative count it read last. */
                shareAudioMuted: false, shareAudioMutedFor: '',
                shareHasAudio: false, shareAudioPackets: null, shareAudioTimer: null,
                /* 共享画质档位，唯一事实源：startShare 复位，选档路径读写，tuneShareSender
                   按它落编码参数。 */
                /* The share quality tier, the single source of truth: startShare
                   resets it, the tier picker reads and writes it, and
                   tuneShareSender lands the encoding parameters from it. */
                shareTier: DEFAULT_SHARE_TIER,
                shareZoom: false, shareZoomReturn: null, shareZoomFor: '',
                remoteStreams: Object.create(null),
                /* 窗格以 seat_id 为键：座位可以换人，mid 不变，但 mid 不承载座位身份。 */
                /* Tiles are keyed by seat_id: a Seat changes occupants while its mids
                   stay, but a mid never carries Seat identity. */
                tiles: Object.create(null),
                occupants: Object.create(null),
                seatMids: null,
                testLockedMids: null,
                /* 第一次 seat_update 之前为 false：挡住「仅本地」全屏排布。
                   False until the first seat_update: blocks a local-only fullscreen layout. */
                seatsReady: false,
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
                /* 底条图钉，下标 0 是最新钉上的。只影响显示顺序，不进信令。
                   Strip pins. Index 0 is the most recently pinned. Display order only,
                   never signalled. */
                frontPins: [],
                /* 两人画中画的位置，舞台宽高的比例。null 表示默认右下角。
                   Two-person picture-in-picture position, as fractions of the stage.
                   null is the default bottom-right corner. */
                pip: null,
                /* 聊天通道。整场会议只有一条，见 startMeeting。
                   The chat channel. There is exactly one for the whole meeting; see
                   startMeeting. */
                chatChannel: null,
                /* 通道开没开，由 onopen/onclose/onerror 翻转；没开时聊天入口禁用。
                   Whether the channel is open, flipped by onopen/onclose/onerror; while it
                   is not, the chat entry stays disabled. */
                chatChannelOpen: false,
                /* 远端音频分析节点，键是 seat_id。整场会议共用一个 AudioContext。
                   Remote audio analysis nodes keyed by seat_id. One AudioContext for the whole
                   meeting. */
                speech: null,
                /* 谁静音了，取自别人的 state 自报，键是 user_id。只用于把静音者从说话
                   高亮里排除。
                   Who is muted, from others' state reports, keyed by user_id. Used only to
                   exclude a muted participant from the speech highlight. */
                mutedUsers: null,
                /* 摄像头关没关，同一条 state 帧的 video_muted。键是 user_id。 */
                /* Whether the camera is off, from video_muted on the same state frame.
                   Keyed by user_id. */
                videoMuted: null,
                /* 当前 Host 的 user_id，来自 seat_update 的 host_user_id。空字符串表示还没有。 */
                /* The current Host's user_id, from seat_update's host_user_id. Empty means
                   none yet. */
                hostUserID: '',
                /* 正在录制的 user_id，来自 seat_update 的 recording_user_id。空表示没有。
                   recordingShare 为真表示这路录制指向当前 Share Source 而不是目标的
                   Uplink；两个字段都只见于 Host 的帧。 */
                /* The user_id being recorded, from seat_update's recording_user_id.
                   Empty means none. recordingShare true means the recording targets
                   the active Share Source rather than the target's Uplink; both fields
                   appear only in Host frames. */
                recordingUserID: '',
                recordingShare: false,
                shareRecordTxn: null,
                shareRecordSeq: 0,
                /* Host-muted 只记在这个客户端上。信令不保存它，自己打开麦或摄像头就清掉。 */
                /* Host-muted lives only on this client. Signaling does not store it,
                   and turning the mic or camera back on clears it. */
                hostMutedAudio: false,
                hostMutedVideo: false,
                silentAudioTrack: null,
                silentAudioContext: null,
                silentOscillator: null,
                blackVideoTrack: null,
                blackCanvas: null,
                blackCanvasTimer: null,
                lastSelfState: null,
                speechTimer: null,
                qualityTimer: null,
                elapsedTimer: null };

    /* 两段各 CONNECT_TIMEOUT_MS。第一段从这里开始，套接字打不开（端口没开、反代挂了）就超时。
       打开后 onopen 拆掉这一段并重新计时，第二段等 join_accept。每武装或拆掉一次都把记号加一：
       第一段刚好到点、套接字又刚好打开时，旧回调看见记号变了就返回，不会把刚打开的连接判成超时。
       Two phases of CONNECT_TIMEOUT_MS. Phase one starts here: a socket that never opens
       (port closed, proxy down) times out. onopen cancels that phase and starts the clock
       over; phase two waits for join_accept. Each arm or cancel bumps a token. When phase
       one expires in the same turn the socket opens, the old callback sees the token move
       on and returns, instead of timing out a socket that just opened. */
    var connectTimer = null;
    var connectToken = 0;

    function armConnectTimer() {
      var issued = ++connectToken;
      clearTimeout(connectTimer);
      connectTimer = setTimeout(function () {
        if (issued !== connectToken) return;
        /* joined 要等本地轨挂上，取流可以拖很久。看它的话，join_accept 之后迟到的
           闹钟会把已经进了会议画面的人拆掉。admitted 在处理 join_accept 当时就为真。 */
        /* joined stays false until the local tracks attach, and capture can take a long
           time. Reading it would let a late tick tear down someone already on the meeting
           screen. admitted is true from the moment join_accept is handled. */
        if (!session || session.ws !== ws || session.admitted) return;
        setStatus('连接信令服务超时，请确认服务已启动后重试', false);
        joinSubmit.disabled = false;
        resetSession();
      }, CONNECT_TIMEOUT_MS);
    }

    function cancelConnectTimer() {
      connectToken += 1;
      clearTimeout(connectTimer);
      connectTimer = null;
    }

    session.cancelConnectTimer = cancelConnectTimer;
    armConnectTimer();

    ws.onopen = function () {
      /* 第一段的回调可能已经排进了这一轮。会话还是这一条才重新计时并发 join。 */
      /* The first phase's callback may already be queued for this turn. Re-arm and send
         join only while this session still owns the socket. */
      if (!session || session.ws !== ws) return;
      armConnectTimer();
      ws.send(JSON.stringify({ method: 'join', room_id: roomID, user_id: userID, token: token }));
    };

    ws.onmessage = function (event) {
      var msg;
      try {
        msg = JSON.parse(event.data);
      } catch (err) {
        return;
      }
      handleSignal(msg);
    };

    ws.onerror = function () {
      cancelConnectTimer();
      setStatus('信令连接出错，请重试', false);
      joinSubmit.disabled = false;
    };

    ws.onclose = function () {
      cancelConnectTimer();
      if (!session) return;
      /* 收到 join_accept 之后（admitted）的断开都要把人送回入会屏并说明原因，否则用户
         会盯着一屏黑。取流还在等授权时 joined 仍是假的，不能拿它当门槛。startMeeting
         在取流和两次 SDP 等待之后看见 session 已空、或已经换成另一次入会，就停。
         offer 那处 catch 不再写「协商失败」，answer 那处不再写「应用协商结果失败」；
         session 已空或已经换成另一次入会时两处都直接返回。join_accept 之前这里不退会。
         onerror 若已经写了「信令连接出错，请重试」
         就留着。函数开头拆掉闹钟，所以这次断开不会再冒出超时。超时有两段，各
         CONNECT_TIMEOUT_MS：套接字一直没打开一段，打开之后等不到 join_accept 再一段。
         A disconnect after join_accept (admitted) returns to the join screen with a reason,
         or the user stares at a black screen. joined is still false while capture waits on
         permission, so it cannot be the gate. startMeeting stops when it sees the session
         gone, or replaced by a later join, after capture and after the two SDP waits. The
         offer catch no longer writes "negotiation failed", and the answer catch no longer
         writes "failed to apply the negotiation"; both return when the session is already
         gone or is a later join. Before join_accept this
         handler does not leave. If onerror already wrote "signaling connection error, retry",
         that text stays. The cancel at the top drops the timer, so this close does not also
         surface as a timeout. The timeout has two phases of CONNECT_TIMEOUT_MS: one while
         the socket never opens, and another after it opens if join_accept never arrives. */
      if (session.admitted) {
        leaveMeeting('与信令服务的连接已断开');
      }
    };
  }

  function handleSignal(msg) {
    if (!session) return;
    switch (msg.method) {
      case 'join_accept':
        /* 第二段到此结束。先拆闹钟再记 admitted：取流还要很久，joined 仍是假的，
           迟到的到点回调若还看 joined，会把已经进了会议画面的人拆掉。 */
        /* Phase two ends here. Cancel the timer before recording admitted: capture still
           takes a while and joined stays false, so a late tick that still read joined
           would tear down someone already on the meeting screen. */
        if (session.cancelConnectTimer) session.cancelConnectTimer();
        /* 从这一帧起断线就要退回入会屏。joined 要等本地轨挂上才为真，取流窗口用它会把人留在遮罩后面。
           A drop leaves for the join screen from this frame on. joined stays false until the
           local tracks are attached, and using it would leave the user behind the overlay
           for the whole capture. */
        session.admitted = true;
        /* 「已加入时长」从会议屏出现这一刻起算；重新入会是全新会话，自然归零。 */
        /* The joined duration starts when the meeting screen appears; a rejoin is a fresh
           session, so it starts over. */
        session.joinedAt = Date.now();
        renderElapsedDuration();
        if (session.elapsedTimer) clearInterval(session.elapsedTimer);
        session.elapsedTimer = setInterval(renderElapsedDuration, 1000);
        session.roomID = msg.room_id;
        session.userID = msg.user_id;
        session.iceServers = msg.ice_servers || [];
        meetingRoomName.textContent = msg.room_id;
        joinScreen.hidden = true;
        meetingScreen.hidden = false;
        showEnteringOverlay();
        webroomLog('info', 'join_accept', { room: msg.room_id, user: msg.user_id });
        /* 入会时把聊天状态归零并同步一次标题：上一个房间可能留了未读前缀；侧栏也
           按入会默认收起，只留视频区右上角的打开标签。 */
        /* Reset chat on admission and sync the title once: the previous room may have left an
           unread prefix behind. The column also starts collapsed, with only the top-right tab
           visible. */
        chatState = WebRoomChat.initialState();
        renderChatState();
        sidebarOpen = false;
        applySidebarState();
        meetingScreen.classList.remove('share-zoom');
        /* 取流还要很久。通道要等协商完才开，这段时间输入必须已经禁用。
           Capture still takes a while. The channel opens only after negotiation, and the
           composer must already be disabled for that whole wait. */
        applyChatAvailability();
        /* 保活从这里开始：服务端只回 pong，从不主动 ping。 */
        /* Keepalive starts here: the server only answers pong, never originates ping. */
        session.pingTimer = setInterval(function () {
          if (session && session.ws && session.ws.readyState === WebSocket.OPEN) {
            session.ws.send(JSON.stringify({ method: 'ping' }));
          }
        }, PING_INTERVAL_MS);
        var mine = session;
        startMeeting(msg).catch(function (err) {
          /* 退会已经发生过：session 空了，或已经换成另一次入会。真实原因在状态行上。
             再退一次会拆掉新会话，或用「协商失败」盖掉原因。仍是这一场，才是这次协商自己失败。
             Departure already happened: the session is gone, or it is a later join. The real
             reason is on the status line. Leaving again would tear down the new session, or
             replace the reason with "negotiation failed". Only this same session is this
             negotiation failing on its own. */
          if (session !== mine) return;
          leaveMeeting('协商失败：' + err.message);
        });
        break;

      case 'join_reject':
        if (session.cancelConnectTimer) session.cancelConnectTimer();
        webroomLog('warn', 'join_reject', { code: msg.code, reason: msg.reason });
        setStatus(rejectText(msg.code, msg.reason), false);
        joinSubmit.disabled = false;
        resetSession();
        break;

      case 'answer': {
        var mine = session;
        var answerPc = session.pc;
        var desc = { type: 'answer', sdp: msg.sdp };
        answerPc.setRemoteDescription(desc).then(function () {
          if (session !== mine || session.pc !== answerPc) return;
          session.negotiated = true;
        }).catch(function (err) {
          /* 与 startMeeting 的 catch 同一条：session 已经没了、已经换成另一次入会，
             或这条连接已经不是当时的 pc，就别再退会。
             Same as the startMeeting catch: if the session is already gone, it is a
             later join, or this connection is no longer the pc from that moment, do not leave. */
          if (session !== mine || session.pc !== answerPc) return;
          leaveMeeting('应用协商结果失败：' + err.message);
        });
        break;
      }

      case 'share_answer': {
        var shareMine = session;
        var sharePc = session.sharePc;
        if (!sharePc) break;
        /* 还没有发出去或已经停掉的尝试没有未完成事务；旧尝试迟到的 answer 不能
           套到下一次开始的共享 PC 上（否则真正的 answer 会被 stable 状态拒掉）。 */
        /* No outstanding transaction means this attempt was stopped or has not sent
           yet; a stale answer must not land on the next share PC (the real answer
           would then fail in the stable state). */
        if (!session.shareTxn) break;
        if (msg.transaction_id && msg.transaction_id !== session.shareTxn) break;
        /* 计时器继续跑到共享连接真正 connected/completed 或超时，answer 到位不等于
           连接已建立。
           Keep the timer running until the share connection is truly
           connected/completed or times out; an answer is not a live connection. */
        session.shareTxn = null;
        var shareDesc = { type: 'answer', sdp: msg.sdp };
        sharePc.setRemoteDescription(shareDesc).then(function () {
          if (session !== shareMine || session.sharePc !== sharePc) return;
          if (!session.shareLocalActive) return;
          tuneShareSender(session.shareVideoSender);
          syncShareVisuals();
          if (session.seatsReady) renderLayout();
        }).catch(function () {
          if (session !== shareMine || session.sharePc !== sharePc) return;
          stopShare(!!session.shareStartSent, '共享连接协商失败');
        });
        break;
      }

      case 'seat_update':
        /* 整房快照，不是增量。渲染是幂等的，所以重复或乱序到达都不会让视图长期错位。
           host_user_id 跟 seats 一起到，徽标不单独轮询。
           A whole-Room snapshot, never a delta. Rendering is idempotent, so a duplicate
           or reordered delivery cannot leave the view permanently wrong. host_user_id
           arrives with the seats, so the badge is not polled. */
        if (Object.prototype.hasOwnProperty.call(msg, 'host_user_id')) {
          applyHostUserID(msg.host_user_id);
        }
        /* 整房快照。没有 recording_user_id 就是没在录，停掉之后这个字段会被省掉；
           recording_share 只在 Host 的快照里出现，表示录的是 Share。 */
        /* Whole-room snapshot. No recording_user_id means nothing is recording;
           the field is omitted after stop. recording_share appears only in Host
           snapshots and marks the recording as the Share Source. */
        session.recordingUserID = msg.recording_user_id || '';
        session.recordingShare = msg.recording_share === true;
        if (session.recordingShare) session.shareRecordTxn = null;
        applyShareUpdateFromServer(msg.share_user_id || '', msg.share_resolved === true);
        renderSeats(msg.seats || []);
        showRecordTray(msg.record_file);
        break;

      case 'error': {
        /* 三种处境，两种处置。入会屏与会议屏之间那一段（已收到 join_accept、协商还没
           完成）收到这帧，意味着服务端已经拒了这次入会——协商报文被拒或媒体面入会
           失败都只回这一帧、连接还开着——停在「正在进入会议…」遮罩后面就是把人困住。
           连 join_accept 都没收到时收到 error 也走同一条路：会话已经建了一半、按钮停在
           灰的，只写状态行会让人卡在一个进不去也退不出的屏上。两种都退会，退回入会
           屏并说明原因，按钮随表单复位，改完就能再试。协商完成后还在会里，error 是
           会中的普通失败（比如转让被拒），toast 就够：入会屏是藏着的，不能把人踢出
           会议。
           共享事务的错误按 transaction_id 归属：未确认的开始失败只清理这一次共享
           并留在会议里；未协商前的主连接 offer 失败仍按原逻辑回入会屏。
           Three situations, two dispositions. Between the join screen and the meeting
           screen — join_accept received, negotiation not finished — this frame means the
           server has already refused the join: a rejected offer and a failed media-plane
           join both answer with this one frame while the socket stays open, and waiting
           behind the "entering the meeting…" overlay just traps the user. An error that
           arrives before join_accept takes the same path: the session is half-built and the
           button is stuck grey, so writing only the status line would leave the user on a
           screen they can neither enter nor leave. Both leave: back to the join screen with
           the reason, the button reset by the form, so the input can be fixed and the join
           retried. Once negotiation is done, an error is an ordinary in-meeting failure (a
           rejected transfer, say) and a toast is enough: the join screen is hidden, and
           nobody gets evicted over it.
           Share-transaction errors are scoped by transaction_id: a failed unconfirmed start
           tears down only this share and stays in the meeting, while a pre-negotiation
           meeting offer failure still returns to the join screen. */
        webroomLog('warn', 'error', { code: msg.code, reason: msg.reason || '' });
        var txn = msg.transaction_id || '';
        var isShareTxn = !!(txn && (txn.indexOf('share-start-') === 0 || txn.indexOf('share-stop-') === 0));
        /* 已经被停掉的开始尝试晚到的 error 只属于过去：忽略，别盖掉停止时给出的提示。 */
        /* A late error for a start attempt already stopped belongs to the past:
           ignore it so it cannot replace the notice shown when stopping. */
        if (txn && session.abortedShareStartTxn && txn === session.abortedShareStartTxn) {
          session.abortedShareStartTxn = null;
          break;
        }
        /* 录 Share 的请求带自己的 transaction_id：未就绪时服务端回 RECORDING_GATE，
           这里用共享的会议用语说明，而不是 Uplink 的「对方尚未就绪」。其余拒绝
           （例如槽已有一路录制）继续走通用错误文案。 */
        /* A record-share request carries its own transaction_id: when the Share
           Source is not ready the server answers RECORDING_GATE, which is worded
           here for the Share rather than for an Uplink target. Other refusals
           (a busy recording slot, for example) keep the shared error text. */
        if (txn && session.shareRecordTxn && txn === session.shareRecordTxn) {
          session.shareRecordTxn = null;
          if (msg.code === 'RECORDING_GATE') {
            showToast('共享尚未就绪，请稍后再试');
            break;
          }
        }
        var shareStartErr = !!(txn && session.shareTxn && txn === session.shareTxn);
        var shareStopErr = !!(txn && session.shareStopTxn && txn === session.shareStopTxn);
        var hostShareStopErr = !!(txn && session.hostShareStopTxn && txn === session.hostShareStopTxn);
        if (shareStartErr) {
          abortLocalShareAttempt();
          showToast(shareErrorText(msg.code));
          break;
        }
        if (shareStopErr) {
          session.shareStopPending = false;
          showToast(shareErrorText(msg.code));
          break;
        }
        if (hostShareStopErr) {
          session.hostShareStopTxn = null;
          showToast(shareErrorText(msg.code));
          break;
        }
        /* 不属于当前未确认尝试的共享事务错误（绕过界面重复发 share_start，或
           还没协商就发了共享帧）只提示、留在会里：不能拆掉已经在进行的共享，
           也不能当成入会失败退会。会议主 offer 不带 transaction_id，所以协商
           完成前带 transaction_id 的错误也只能是共享事务的。 */
        /* A share-transaction error that does not belong to the current
           unconfirmed attempt (a bypassed repeated share_start, or a share frame
           sent before negotiation) only toasts and stays in the meeting: it must
           not tear down an active share or read as a join failure. The meeting
           offer carries no transaction_id, so before negotiation an error with
           one can only belong to a share transaction. */
        if (isShareTxn || (txn && (!session.joined || !session.negotiated))) {
          showToast(shareErrorText(msg.code));
          break;
        }
        if (msg.code === 'NOT_SHARING' || msg.code === 'SHARE_BUSY') {
          /* 走到这里的 SHARE_BUSY 不属于当前未确认的 share_start（属于它的已在
             上面按 transaction_id 清理）：用其他事务号绕过界面重复开始，或已确认
             的共享收到重复开始拒绝，都只提示，不动本地画面、共享 PC 与待应答事务。 */
          /* A SHARE_BUSY reaching here does not belong to the current
             unconfirmed share_start (one that does was torn down above by
             transaction_id): a bypassed repeated start with another
             transaction id, or a confirmed share, only gets the toast; local
             capture, share PC and the pending transaction stay untouched. */
          showToast(shareErrorText(msg.code));
          break;
        }
        if (!session.joined || !session.negotiated) {
          leaveMeeting(rejectText(msg.code, msg.reason));
        } else {
          showToast(rejectText(msg.code, msg.reason));
        }
        break;
      }

      case 'pong':
        break;

      case 'host_mute':
        /* 只作用于自己。帧如果指着别人，是信令投错了，不能把自己的麦换掉。 */
        /* Applies only to this client. A frame aimed at someone else was
           misdelivered and must not replace this uplink. */
        if (msg.user_id && session.userID && msg.user_id !== session.userID) break;
        applyHostMute(!!msg.audio, !!msg.video);
        break;

      case 'host_unmute':
        /* 同上只作用于自己：恢复别人的一帧与自己无关，不能把自己的麦打开。 */
        /* Same as above, this client only: a frame restoring someone else is
           none of this client's business and must not open this uplink. */
        if (msg.user_id && session.userID && msg.user_id !== session.userID) break;
        applyHostUnmute(!!msg.audio, !!msg.video);
        break;

      case 'host_share_stop':
        /* 只处理指名自己的中继：缺 user_id、别人的或伪造的 user_id 一律忽略。不在
           共享时也安全忽略。自己正在共享才走本地停止并发 share_stop，服务端到那时
           才清槽并广播；cleanup 先摘掉回调，停止后不会叠出「共享中断」等第二条提示。 */
        /* Only a relay naming this client applies: a missing, someone else's, or
           forged user_id is ignored, and so is the frame while not sharing. When
           this client is sharing it runs the local stop and sends share_stop, and
           the server clears and broadcasts at that point; cleanup detaches the
           callbacks first so stopping cannot stack a second notice such as
           "共享中断". */
        if (!msg.user_id || !session.userID || msg.user_id !== session.userID) break;
        var hostStopLocalSharing = !!(isOwnShareActive() || session.sharePc);
        if (!hostStopLocalSharing) break;
        stopShare(true, '主持人已停止你的共享');
        break;

      default:
        break;
    }
  }

  /* 错误码各有文案。口令错与报文非法必须能区分，否则用户不知道该改哪一样。 */
  /* Each code gets its own text. A wrong password and a malformed message must be
     distinguishable, or the user cannot tell what to fix. */
  /*
   * 把服务端的错误码翻成给人看的话。
   *
   * 这张表只放服务端**会发**的码。初稿还写过一个 `ROOM_NOT_FOUND`（房间已销毁），实现后
   * 确认不存在这个码：房间销毁的语义是连接被关闭，不是回一条错误。留在这里的分支没有人
   * 能触发，会让人以为漏了实现。
   *
   * `DUPLICATE_USER` 同理不可达：口令对上之后，已在房间里的 user_id 走 takeover，所以
   * "名字已占用"永远走不到拒绝分支。不列它，避免给用户一句永不出现的提示。
   *
   * Translate the server's error codes into something a person can read.
   *
   * Only codes the server actually sends belong here. An earlier draft had ROOM_NOT_FOUND
   * ("room destroyed"), which turned out not to exist: destroying a room closes the
   * connection rather than answering with an error. A branch nobody can reach reads as a
   * missing implementation.
   *
   * DUPLICATE_USER is unreachable for the same kind of reason: once the password matches,
   * an existing user_id is takeover, so "name taken" never reaches a rejection.
   */
  function rejectText(code, reason) {
    if (Object.prototype.hasOwnProperty.call(SHARED_ERROR_TEXT, code)) {
      return SHARED_ERROR_TEXT[code];
    }
    switch (code) {
      case 'AUTH_FAILED':
        return '房间口令不正确';
      case 'NOT_HOST':
        if (reason && reason.indexOf('mute') !== -1) {
          return '只有 Host 可以把别人的麦或摄像头静音';
        }
        if (reason && reason.indexOf('record') !== -1) {
          return '只有 Host 可以录制';
        }
        if (reason && reason.indexOf('share') !== -1) {
          return '只有 Host 可以停止别人的共享';
        }
        return '只有 Host 可以转让';
      case 'RECORDING_BUSY':
        return '房间里已有一路录制';
      case 'RECORDING_GATE':
        return '对方尚未就绪';
      case 'RECORDING_DISABLED':
        return '录制功能未开启';
      case 'LEAVE_BLOCKED':
        return '正在录制，请先停止再离开';
      case 'TRANSFER_BLOCKED':
        return '结束录制后才允许转主持';
      case 'ROOM_FULL':
        return '房间已满员';
      case 'INVALID_ARGUMENT':
        return '请求不合法，请检查填写内容';
      case 'BAD_LAYOUT':
      case 'BAD_DIRECTION':
        return '连接参数不正确';
      case 'ZLM_ERROR':
        return '视频服务出错，请稍后重试';
      case 'SERVER_RESTARTED':
        return '视频服务已重启，请重新入会';
      default:
        return '入会失败：' + code;
    }
  }

  /* ---------------- 会中邀请链接 ---------------- */

  function currentInviteURL() {
    if (!session || !session.roomID || !session.token) return '';
    var url = new URL(window.location.href);
    url.hash = '';
    url.search = '';
    url.searchParams.set('room', session.roomID);
    url.searchParams.set('token', session.token);
    return url.toString();
  }

  function copyInvite() {
    var text = currentInviteURL();
    if (!text) {
      showToast('还没有可复制的邀请链接');
      return;
    }
    lastInviteURL = text;
    copyText(text).then(function () {
      showToast('邀请链接已复制');
    }, function () {
      showToast('复制失败');
    });
  }

  function fallbackCopy(text) {
    var area = document.createElement('textarea');
    area.value = text;
    area.setAttribute('readonly', '');
    area.style.position = 'fixed';
    area.style.left = '-9999px';
    document.body.appendChild(area);
    area.select();
    var ok = false;
    try { ok = document.execCommand('copy'); } catch (err) { ok = false; }
    document.body.removeChild(area);
    return ok;
  }

  function copyText(text) {
    /* 备用复制必须在这次点击里同步做完。先等 clipboard 的 Promise，用户手势已经结束，
       execCommand 会被浏览器拒绝。 */
    /* The fallback has to run inside this click. Waiting on the clipboard Promise
       ends the user gesture, and execCommand is then rejected. */
    var copied = fallbackCopy(text);
    if (navigator.clipboard && window.isSecureContext) {
      return navigator.clipboard.writeText(text).then(function () {
        return undefined;
      }, function () {
        return copied ? undefined : Promise.reject(new Error('copy failed'));
      });
    }
    return copied ? Promise.resolve() : Promise.reject(new Error('copy failed'));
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

  btnInvite.addEventListener('click', function (event) {
    event.stopPropagation();
    copyInvite();
  });

  if (meetingToastClose) {
    meetingToastClose.addEventListener('click', function (event) {
      event.preventDefault();
      event.stopPropagation();
      showToast('');
    });
  }

  var pipDrag = null;
  document.addEventListener('pointerdown', function (event) {
    var tile = event.target.closest('.pip-float');
    if (!tile || !session || event.target.closest('.tile-pin, .tile-rail, .share-overlay')) return;
    var rect = tile.getBoundingClientRect();
    pipDrag = {
      pointer: event.pointerId,
      dx: event.clientX - rect.left,
      dy: event.clientY - rect.top,
      x0: event.clientX,
      y0: event.clientY,
      moved: false,
      tile: tile
    };
    try { tile.setPointerCapture(event.pointerId); } catch (err) {}
  });
  document.addEventListener('pointermove', function (event) {
    if (!pipDrag || (event.pointerId && pipDrag.pointer && event.pointerId !== pipDrag.pointer)) return;
    if (Math.abs(event.clientX - pipDrag.x0) + Math.abs(event.clientY - pipDrag.y0) > 5) pipDrag.moved = true;
    if (!pipDrag.moved) return;
    var bounds = stage.getBoundingClientRect();
    var x = event.clientX - pipDrag.dx - bounds.left;
    var y = event.clientY - pipDrag.dy - bounds.top;
    x = Math.max(8, Math.min(x, Math.max(8, bounds.width - pipDrag.tile.offsetWidth - 8)));
    y = Math.max(8, Math.min(y, Math.max(8, bounds.height - pipDrag.tile.offsetHeight - 8)));
    session.pip = { x: x / bounds.width, y: y / bounds.height };
    pipDrag.tile.style.left = x + 'px';
    pipDrag.tile.style.top = y + 'px';
    pipDrag.tile.style.right = 'auto';
    pipDrag.tile.style.bottom = 'auto';
  });
  document.addEventListener('pointerup', function (event) {
    if (!pipDrag || (event.pointerId && pipDrag.pointer && event.pointerId !== pipDrag.pointer)) return;
    if (pipDrag.moved) pipDrag.tile.dataset.dragged = '1';
    pipDrag = null;
  });

  /* 共享画面拖拽平移：pointerdown 记在共享格子上，move/up 挂 document，鼠标移出格子
     仍继续平移；拖动超过阈值松手时吃掉随后的点击。 */
  /* Share drag-panning: pointerdown is recorded on the share tile, and move/up live on
     document so the pan continues outside the tile; releasing after passing the
     threshold swallows the following click. */
  function activeShareZoomDrag() {
    if (!session || !session.shareTile) return null;
    return session.shareTile.zoomDrag || null;
  }

  document.addEventListener('pointermove', function (event) {
    var drag = activeShareZoomDrag();
    if (!drag || drag.source !== 'pointer') return;
    if (drag.pointerId !== undefined && event.pointerId !== undefined &&
        event.pointerId !== drag.pointerId) return;
    if (advanceShareDrag(drag, event.clientX, event.clientY) &&
        event.cancelable) event.preventDefault();
  });

  function endShareZoomDrag(event, canceled) {
    var drag = activeShareZoomDrag();
    if (!drag || drag.source !== 'pointer') return;
    if (event && drag.pointerId !== undefined && event.pointerId !== undefined &&
        drag.pointerId !== event.pointerId) return;
    if (drag.moved && !canceled) suppressFollowingTileClick(drag.element);
    if (session && session.shareTile) session.shareTile.zoomDrag = null;
    if (drag.element && typeof drag.element.releasePointerCapture === 'function') {
      try { drag.element.releasePointerCapture(drag.pointerId); } catch (err) {}
    }
  }

  document.addEventListener('pointerup', function (event) {
    endShareZoomDrag(event, false);
  });
  document.addEventListener('pointercancel', function (event) {
    endShareZoomDrag(event, true);
  });

  /* ---------------- 侧栏拖宽 ---------------- */

  /*
   * 侧栏宽度。CSS 里的 320px 只是「没有存储值时的默认」：用户拖过一次之后，宽度以
   * localStorage 里存的为准（与 webroom-labels 同一模式）。夹取边界 280px ~ min(600px,
   * 45vw)：太窄名单折行，太宽把窗格区挤没，两边都要拦。
   *
   * 只写 flex-basis，不写 width——抽屉态（≤900px）侧栏是绝对定位，宽度属于断点媒体
   * 查询，写 width 会把那条顶掉；flex-basis 在脱离 flex 流后不参与排布，正好无害。
   *
   * The column width. The 320px in the CSS is only "the default when nothing is stored":
   * once the user has dragged, the value in localStorage wins (same pattern as
   * webroom-labels). Bounds are 280px ~ min(600px, 45vw): any narrower the list wraps, any
   * wider the tile area vanishes, so both ends are clamped.
   *
   * Only flex-basis is written, never width — in the drawer state (≤900px) the column is
   * absolutely positioned and its width belongs to the breakpoint media query, which an
   * inline width would override; flex-basis takes no part in layout once out of the flex
   * flow, which is exactly the harmlessness wanted.
   */
  var SIDEBAR_MIN_PX = 280;
  var SIDEBAR_MAX_PX = 600;

  function clampSidebarWidth(px) {
    var cap = Math.min(SIDEBAR_MAX_PX, Math.floor(window.innerWidth * 0.45));
    var value = Math.round(px);
    if (!(value >= SIDEBAR_MIN_PX)) return SIDEBAR_MIN_PX;
    if (value > cap) return Math.max(SIDEBAR_MIN_PX, cap);
    return value;
  }

  function applySidebarWidth(px) {
    var value = clampSidebarWidth(px);
    sidebar.style.flexBasis = value + 'px';
    return value;
  }

  try {
    var storedSidebarWidth = parseInt(localStorage.getItem('webroom-sidebar-width'), 10);
    if (storedSidebarWidth >= SIDEBAR_MIN_PX) applySidebarWidth(storedSidebarWidth);
  } catch (err) { /* 读不到就用 CSS 默认 320px */ }
  /* catch: no stored value means the CSS default 320px stands. */

  /*
   * 拖宽手势。骨架与 PiP 拖动同一套：pointerdown 记起点并 setPointerCapture，5px 移动
   * 阈值把「点到」与「拖动」分开，拖动中以 rAF 节流重排网格（列数随容器宽变），松手才
   * 持久化——半途打断（pointercancel）不留半截宽度。
   *
   * The resize gesture. Same skeleton as the PiP drag: pointerdown records the start and
   * captures the pointer, a 5px threshold separates a tap from a drag, moves re-layout the
   * grid via rAF (column count follows the container width), and only the pointerup
   * persists — an aborted drag (pointercancel) leaves no half width behind.
   */
  var sidebarDrag = null;
  var sidebarDragFrame = 0;

  sidebarResizer.addEventListener('pointerdown', function (event) {
    /* 抽屉态不拖：宽度属于断点，手柄也被断点藏了，这里再拦一道防未來断点改动。 */
    /* No dragging in the drawer state: the width belongs to the breakpoint and the handle
       is hidden there anyway; this is one more guard in case the breakpoint changes. */
    if (isNarrow()) return;
    var rect = sidebar.getBoundingClientRect();
    sidebarDrag = {
      pointer: event.pointerId,
      startX: event.clientX,
      startWidth: rect.width,
      moved: false
    };
    sidebarResizer.classList.add('dragging');
    try { sidebarResizer.setPointerCapture(event.pointerId); } catch (err) {}
  });

  sidebarResizer.addEventListener('pointermove', function (event) {
    if (!sidebarDrag || event.pointerId !== sidebarDrag.pointer) return;
    if (Math.abs(event.clientX - sidebarDrag.startX) > 5) sidebarDrag.moved = true;
    if (!sidebarDrag.moved) return;
    /* 手柄在左缘：往左拖变宽。 */
    /* The handle is on the left edge: dragging left widens. */
    sidebarDrag.width = applySidebarWidth(sidebarDrag.startWidth + sidebarDrag.startX - event.clientX);
    if (sidebarDragFrame) return;
    sidebarDragFrame = requestAnimationFrame(function () {
      sidebarDragFrame = 0;
      if (session) renderLayout();
    });
  });

  /* 松手与中断分手：松手持久化拖到的宽度；中断既不持久化，
     也把界面退回拖前那格。半途打断不留半截宽度。 */
  /* The pointerup and the cancel part ways: pointerup
     persists the dragged width; a cancel neither persists nor leaves the screen on the
     half-dragged width. It restores what the drag started from. An aborted gesture does not
     leave a half width. */
  function endSidebarDrag(event, canceled) {
    if (!sidebarDrag || (event && event.pointerId !== sidebarDrag.pointer)) return;
    var moved = sidebarDrag.moved;
    var width = sidebarDrag.width;
    var startWidth = sidebarDrag.startWidth;
    sidebarDrag = null;
    sidebarResizer.classList.remove('dragging');
    if (!canceled) {
      if (moved && width) remember('webroom-sidebar-width', String(width));
      return;
    }
    if (moved) {
      applySidebarWidth(startWidth);
      if (session) renderLayout();
    }
  }

  sidebarResizer.addEventListener('pointerup', function (event) { endSidebarDrag(event, false); });
  sidebarResizer.addEventListener('pointercancel', function (event) { endSidebarDrag(event, true); });

  /* 记下当前展开菜单的按钮：关闭时只复位它，动态创建的菜单按钮（共享画质）与
     底栏三个一样处理。 */
  /* Remember which button opened the current menu: closing resets exactly that
     one, so dynamically created menu buttons (the share quality one) are
     handled like the dock's three. */
  var menuOpener = null;

  function closeMenu() {
    menuPop.hidden = true;
    menuPop.textContent = '';
    if (menuOpener) {
      menuOpener.setAttribute('aria-expanded', 'false');
      menuOpener = null;
    }
  }

  function openMenu(button, select) {
    if (!select || select.disabled) return;
    if (button.getAttribute('aria-expanded') === 'true') { closeMenu(); return; }
    closeMenu();
    Array.prototype.forEach.call(select.options, function (option) {
      var item = document.createElement('button');
      item.type = 'button';
      item.className = 'menu-opt' + (option.value === select.value ? ' on' : '');
      item.textContent = option.textContent;
      item.addEventListener('click', function () {
        select.value = option.value;
        select.dispatchEvent(new Event('change'));
        closeMenu();
      });
      menuPop.appendChild(item);
    });
    menuPop.hidden = false;
    menuOpener = button;
    button.setAttribute('aria-expanded', 'true');
    var rect = button.getBoundingClientRect();
    var width = menuPop.offsetWidth || 220;
    var left = Math.max(8, Math.min(rect.left, window.innerWidth - width - 8));
    var top = rect.top - menuPop.offsetHeight - 8;
    if (top < 8) top = rect.bottom + 8;
    menuPop.style.left = left + 'px';
    menuPop.style.top = top + 'px';
  }

  function remember(key, value) {
    try { localStorage.setItem(key, value); } catch (err) {}
  }

  function syncLabelsButton() {
    var on = document.documentElement.getAttribute('data-labels') === 'on';
    btnLabels.setAttribute('aria-pressed', on ? 'true' : 'false');
    var label = on ? '隐藏按钮文字' : '显示按钮文字';
    btnLabels.setAttribute('aria-label', label);
    btnLabels.title = label;
  }

  btnLabels.addEventListener('click', function () {
    var on = document.documentElement.getAttribute('data-labels') !== 'on';
    document.documentElement.setAttribute('data-labels', on ? 'on' : 'off');
    syncLabelsButton();
    remember('webroom-labels', on ? 'on' : 'off');
  });
  syncLabelsButton();

  btnMicDevice.addEventListener('click', function () { openMenu(btnMicDevice, selectMic); });
  btnCamDevice.addEventListener('click', function () { openMenu(btnCamDevice, selectCam); });
  btnTier.addEventListener('click', function () { openMenu(btnTier, selectTier); });
  document.addEventListener('click', function (event) {
    if (menuPop.hidden) return;
    /* 弹层本身与当前展开菜单的按钮不关菜单；按钮名单不必再枚举一遍。 */
    /* The popover itself and whichever button opened the current menu keep it
       open; the button list does not need a second enumeration. */
    if (event.target.closest('#menu-pop') ||
        (menuOpener && menuOpener.contains(event.target))) return;
    closeMenu();
  });

  /* 窗口变窄后底条才放不下：重新量一次，图钉和居中才会跟着出现或消失。
     A narrower window is when the strip stops fitting. Remeasure so pins and
     centering follow. */
  window.addEventListener('resize', function () {
    if (session) renderLayout();
  });

  /*
   * 跨过 900px 时侧栏在「停靠列」与「抽屉」之间换形态，窗格区的宽度随之从「视口减 320」
   * 变成全宽（或反过来），所以列数要重算；展开态也收回到默认标签，避免抽屉或停靠列
   * 在换形态时突然弹出来。
   *
   * Crossing 900px switches the column between docked and drawer, and the tile area's
   * width goes from "the viewport minus 320" to the full width (or back), so the column
   * count has to be recomputed. Any expanded state is also folded back to the default
   * tab so the drawer or docked column does not pop open across the change.
   */
  narrowQuery.addEventListener('change', function () {
    if (!session) return;
    if (sidebarOpen) {
      sidebarOpen = false;
      applySidebarState();
      if (chatState.tab === 'chat') selectSidebarTab('people');
    }
    renderLayout();
  });

  btnLeave.addEventListener('click', function () {
    if (session && session.joined && session.recordingUserID && isSessionHost()) {
      showToast('正在录制，请先停止再离开');
      return;
    }
    leaveMeeting('');
  });

  if (btnSidebarOpen) {
    btnSidebarOpen.addEventListener('click', function () {
      if (!session) return;
      openSidebar();
    });
  }

  tabPeople.addEventListener('click', function () {
    if (!session) return;
    selectSidebarTab('people');
  });

  tabChat.addEventListener('click', function () {
    if (!session) return;
    selectSidebarTab('chat');
  });

  btnSidebarClose.addEventListener('click', function () {
    if (!session) return;
    closeSidebar();
    /* 焦点回到把手：抽屉收起后焦点留在已隐藏的输入框里会让键盘用户困住。
       Return focus to the handle: leaving it inside a hidden textarea traps keyboard users. */
    if (btnSidebarOpen) btnSidebarOpen.focus();
  });

  /*
   * 布局切换。它改的是「谁被钉住了」这一个状态：网格 = 取消钉住，演讲 = 钉住正在说话
   * 的那个人（没人说话就钉住第一个可见的人）。所以按下的状态跟画面永远一致。
   *
   * The layout switch. It changes the one state that is "who is pinned": grid clears the
   * pin, speaker pins whoever is talking (or the first visible person when nobody is). The
   * pressed state therefore always agrees with what is on screen.
   */
  btnViewGrid.addEventListener('click', function () {
    if (!session) return;
    /* 放大模式里点视图切换先退出放大，再执行所点的视图。 */
    /* Clicking a view switch while zoomed leaves zoom first, then applies the chosen view. */
    exitShareZoom();
    session.pinned = null;
    renderLayout();
  });

  btnViewFocus.addEventListener('click', function () {
    if (!session) return;
    exitShareZoom();
    /* 共享期间点「演讲」回到 Share 大窗，而不是钉住正在说话的人。 */
    /* While a share is active「演讲」returns to the Share stage instead of pinning the
       speaker. */
    if (effectiveShareOwner()) {
      session.pinned = 'share';
      renderLayout();
      return;
    }
    var order = visibleTiles().map(function (t) { return t.id; });
    if (!order.length) return;
    var speaker = null;
    Object.keys(session.tiles).forEach(function (seatID) {
      if (session.tiles[seatID].element.classList.contains('is-speaking')) speaker = seatID;
    });
    session.pinned = speaker || order[0];
    renderLayout();
  });

  /* 底栏按钮与共享画面悬浮层里的「停止共享」共用一个入口：只有自己的共享能停，
     是否发 share_stop 取决于是否已经发过开始或服务端已把自己记成共享者。 */
  /* The dock button and the block's 「停止共享」 share one entry: only your own share
     can stop, and share_stop is sent when a start was already sent or the server already
     records you as the sharer. */
  function stopOwnShareFromUi() {
    if (!session) return;
    if (isOwnShareActive()) {
      stopShare(session.shareStartSent || session.shareUserID === session.userID, '');
    }
  }

  if (btnShare) {
    btnShare.addEventListener('click', function () {
      if (!session) return;
      if (isOwnShareActive()) {
        stopOwnShareFromUi();
        return;
      }
      if (session.shareUserID && session.shareUserID !== session.userID) {
        showToast('已经有人在共享');
        return;
      }
      startShare();
    });
  }

  btnChatSend.addEventListener('click', function () {
    sendChat();
  });

  /* 真全屏状态变化（含厂商前缀事件）重画按钮、按新尺寸重钳平移；退出后把全屏期间
     不搬动的共享节点按当前视图重新排一次。 */
  /* Real-fullscreen state changes (including vendor-prefixed events) repaint the button
     and re-clamp pan to the new size; after leaving fullscreen, schedule one relayout so
     the share tile held in place during fullscreen lands in the current view. */
  SHARE_FULLSCREEN_CHANGE_EVENTS.forEach(function (type) {
    document.addEventListener(type, function () {
      if (!session) return;
      paintShareFullscreenButton();
      if (session.shareTile) applyShareZoomTransform(false);
      if (!isShareFullscreen()) {
        setTimeout(function () {
          if (!session || !session.seatsReady) return;
          renderLayout();
        }, 0);
      }
    });
  });

  /* Esc 退出共享放大模式；只认页内放大状态，不拦截其它按键。真全屏由浏览器原生
     Esc 退出，这里不碰它。 */
  /* Esc leaves the in-page share zoom mode; it only acts while in-page zoomed and
     touches no other keys. Real fullscreen is left to the browser's native Esc and this
     handler does not touch it. */
  document.addEventListener('keydown', function (event) {
    if (event.key !== 'Escape' || !session || !session.shareZoom) return;
    event.preventDefault();
    exitShareZoom();
    renderLayout();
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
    chatState = WebRoomChat.setFocus(chatState, focused);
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
    /* 顶栏、提示条、侧栏与菜单不参与 pin：它们里的按钮点一下不该改变布局。
       **侧栏必须在名单里**：参会者列表的每一行都长得像窗格，漏了它，点一行名单就会
       把那个人钉到大窗上。
       The top bar, the notice, the column and the menus take no part in pinning: a click on
       their controls must not change the layout. **The column has to be on the list**: every
       row of the participants list looks enough like a tile that, left out, clicking a row
       would pin that person to the big window. */
    if (event.target.closest('.meeting-top, .meeting-dock, .meeting-toast, .sidebar, .menu-pop, .tile-rail, .share-overlay')) return;
    /* 共享放大期间窗格点击不改 Pin：退出放大要恢复原来的视图。 */
    /* Tile clicks do not edit the pin during share zoom: leaving zoom restores that view. */
    if (session.shareZoom) return;

    var pin = event.target.closest('[data-pin]');
    if (pin) {
      var pinnedID = pin.getAttribute('data-pin');
      var at = session.frontPins.indexOf(pinnedID);
      if (at >= 0) session.frontPins.splice(at, 1);
      else session.frontPins.unshift(pinnedID);
      renderLayout();
      strip.scrollLeft = 0;
      return;
    }

    var tile = event.target.closest('.tile');
    if (!tile || tile.hidden) return;
    if (tile.dataset.dragged === '1') {
      delete tile.dataset.dragged;
      return;
    }

    var id = tileIDOf(tile);
    if (!id) return;

    var visible = visibleTiles();
    /* 单人禁切（票 06）：一人只有一窗，点击不该有任何布局后果——连 pin 的内部状态都不
       动，否则一个看不见的 pin 会在第二人加入时突然决定谁上大窗。
       No switching while solo (ticket 06): one person has one tile and a click must carry no
       layout consequence at all — not even a hidden pin, which would suddenly decide who
       takes the big window when a second person joins. */
    if (visible.length === 1) return;
    var visibleIDs = visible.map(function (t) { return t.id; });
    /* 两人无共享时点哪格换谁上大窗，共享期间按普通 Pin 规则（点 Share 格回到 Share 大窗），
       规则由 layout.js 的 nextPinForClick 统一给出。结果不变时不重排，避免双击的第一下
       把 Share 节点搬动导致浏览器吞掉 dblclick。 */
    /* Two people without a share toggle who is on stage; during a share the normal pin rule
       applies (clicking the Share tile returns to the Share stage). layout.js's
       nextPinForClick owns the rule. An unchanged result skips relayout so the first click
       of a double-click does not move the Share node and make the browser drop dblclick. */
    var nextPinned = WebRoomLayout.nextPinForClick(
      visibleIDs, session.pinned, id, !!effectiveShareOwner());
    if (nextPinned === session.pinned) return;
    session.pinned = nextPinned;
    renderLayout();
  });

  btnMic.addEventListener('click', function () {
    if (!session || !session.audioTrack) return;
    var turningOn = !session.micOn;
    var done = setMicEnabled(turningOn);
    /* 成功才写短句。打开失败时 restore 已经写了失败句，这里看到麦仍关着就不再盖掉。 */
    /* The short line is only for success. A failed open already wrote the failure,
       and a mic that is still off must not replace that line. */
    function announce() {
      if (!session) return;
      if (turningOn && session.micOn) showToast('麦克风已打开');
      else if (!turningOn && !session.micOn) showToast('已静音');
    }
    if (done && typeof done.then === 'function') done.then(announce, function () {});
    else announce();
  });

  btnCam.addEventListener('click', function () {
    if (!session || !session.tiers) return;
    var turningOn = !session.camOn;
    /* 切摄像头是异步的（关是同步的，开要重新取流）。禁用按钮避免连点两次并发取流，
       取流失败时 finally 会恢复。成功才写短句，失败句已经由取流路径写过。 */
    /* Toggling the camera is async (off is sync, on re-acquires). The button is disabled
       to stop a double click from running two acquisitions; finally restores it, so a
       failure does not leave it stuck. The short line is only for success; the acquire
       path already wrote the failure. */
    btnCam.disabled = true;
    setCamEnabled(turningOn).finally(function () {
      renderMediaControls();
      if (!session) return;
      if (turningOn && session.camOn) showToast('摄像头已打开');
      else if (!turningOn && !session.camOn) showToast('摄像头关');
    });
  });

  selectMic.addEventListener('change', function () {
    if (!session) return;
    var target = selectMic.value;
    selectMic.disabled = true;
    /* 目标是空串时表示「系统默认」：传 null，由 getUserMedia 不指定设备。 */
    /* An empty target means "system default": null, so getUserMedia specifies no device. */
    switchMic(target || null).finally(function () {
      selectMic.disabled = false;
    });
  });

  selectCam.addEventListener('change', function () {
    if (!session) return;
    var target = selectCam.value;
    selectCam.disabled = true;
    switchCam(target || null).finally(function () {
      selectCam.disabled = false;
    });
  });

  /*
   * 设备插拔。必须接：拔掉耳机后系统默认设备就变了，旧轨会 ended，而界面上那个下拉
   * 仍指着已经不存在的设备。
   *
   * 拔掉的若是当前在用的设备，就地回落到系统默认并重取流——这正是票面「设备被拔掉时
   * 自动回落到系统默认并给出可见提示」。
   *
   * Device plug/unplug must be handled: unplugging headphones changes the system default, the
   * old track goes ended, and the dropdown still names a device that no longer exists.
   *
   * If the unplugged one is in use, fall back to the system default and re-acquire — exactly the
   * ticket's "an unplugged device falls back to the system default with a visible notice".
   */
  if (navigator.mediaDevices && navigator.mediaDevices.addEventListener) {
    navigator.mediaDevices.addEventListener('devicechange', function () {
      if (!session) return;
      refreshDeviceList();
      recoverFromUnpluggedDevices();
    });
  }

  /*
   * 当前在用的设备被拔掉后恢复。
   *
   * 判据是轨的 readyState：设备被拔出后轨会变成 'ended'，这是唯一可靠的信号（getSettings
   * 仍会返回旧 deviceId）。不轮询，只在 devicechange 时查一次——设备不会在我们不看的时候
   * 悄悄结束。
   *
   * Recovers after the device in use is unplugged.
   *
   * The test is the track's readyState: it becomes 'ended' once the device is removed, and that
   * is the only reliable signal (getSettings still returns the old deviceId). No polling; it is
   * checked on devicechange only, because a device does not quietly end while nothing looks.
   */
  async function recoverFromUnpluggedDevices() {
    if (!session) return;

    var audioDead = session.audioTrack && session.audioTrack.readyState === 'ended';
    var videoDead = session.videoTrack && session.videoTrack.readyState === 'ended';
    if (!audioDead && !videoDead) return;

    if (audioDead) {
      showToast('麦克风已断开，已切换到系统默认设备');
      rememberDevice('audio', null);
      /* 麦克风回落失败不能连坐摄像头：两个设备互相独立，坏一半不挡另一半恢复，
         也不能把拒绝丢给没接它的调用方。 */
      /* A failed microphone fallback must not doom the camera: the devices are
         independent, one broken half must not block the other's recovery, and the
         rejection must not be dropped on a caller that never awaits it. */
      try {
        await switchMic(null);
      } catch (err) {
        showToast('麦克风恢复失败：' + (err && err.message ? err.message : '未知错误'));
      }
    }
    if (videoDead && session) {
      /* 摄像头被拔掉时不自动重开：用户可能本来就关着它，而重新取流会点亮指示灯。
         这里只在它原本开着时回落，否则保持关闭。 */
      /* An unplugged camera is not reopened unconditionally: the user may have had it off, and
         re-acquiring would light the indicator. It falls back only if it was on. */
      if (session.camOn) {
        showToast('摄像头已断开，已切换到系统默认设备');
        rememberDevice('video', null);
        /* 同上：摄像头回落失败到这里收尾，不再往外抛拒绝。 */
        /* Same as above: a failed camera fallback ends here instead of throwing
           a rejection outward. */
        try {
          await switchCam(null);
        } catch (err) {
          showToast('摄像头恢复失败：' + (err && err.message ? err.message : '未知错误'));
        }
      } else {
        session.videoTrack = null;
      }
    }
  }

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

  /* 页面被关掉时主动 leave，让服务端立刻释放座位，而不是等读超时。
     Host 正在录别人时不发这条：按钮路径会被拒绝。套接字断开后信令自己停录，
     不把录制交给下一位。 */
  /* Leaving on unload releases the Seat immediately instead of waiting for the
     read timeout. A Host who is recording someone else does not send it: the
     button path would be refused. After the socket drops, signaling stops the
     recording itself and does not hand it to the next Host. */
  window.addEventListener('pagehide', function () {
    if (session) {
      cleanupLocalShareMedia();
      removeShareElements();
    }
    if (!session || !session.ws || session.ws.readyState !== WebSocket.OPEN || !session.joined) return;
    if (session.recordingUserID && isSessionHost()) return;
    try { session.ws.send(JSON.stringify({ method: 'leave' })); } catch (e) { /* 无法再发 */ }
  });

  revalidate();
})();
