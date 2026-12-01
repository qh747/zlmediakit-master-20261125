/*
 * 聊天的未读状态机。纯函数，不碰 DOM，也不碰 WebRTC。
 *
 * 为什么单独一个文件：票 08 要求「未读状态的转移」可单测。真正难的不是渲染，而是
 * 「什么时候算已读」——它同时取决于面板开没开、窗口有没有焦点、以及消息是来还是
 * 被读。这三件事的组合写在一个开关表达式里，过后没人能一眼验证。抽成状态迁移表，
 * 单测就能逐条钉住。
 *
 * A pure state machine for chat unread-ness. No DOM, no WebRTC.
 *
 * A separate file because ticket 08 requires the transitions to be unit-testable. The hard
 * part is not rendering but "when does a message count as read": it depends at once on
 * whether the panel is open, whether the window has focus, and whether a message arrived or
 * is being read. Written as one boolean expression, nobody can verify that combination
 * later. As an explicit transition table the unit tests can pin each rule.
 */
(function (root, factory) {
  'use strict';
  var api = factory();
  if (typeof module === 'object' && module.exports) {
    module.exports = api;
  } else {
    root.SfuChat = api;
  }
})(typeof self !== 'undefined' ? self : this, function () {
  'use strict';

  /*
   * 初始状态：面板关着，窗口默认认为有焦点（刚入会时确实有），没有未读。
   *
   * 关于 open 字段：'closed' / 'open' 而不是布尔值，因为票面第三条要求「默认关闭」，
   * 而布尔值会让「默认」与「打开」在代码里长得一样，读起来要靠上下文推断。
   *
   * Initial state: panel closed, window assumed focused (it is, right after joining), nothing
   * unread.
   *
   * open is 'closed' / 'open' rather than a boolean because the ticket's "closed by default"
   * would otherwise look identical to "open" in code and have to be inferred from context.
   */
  function initialState() {
    return { open: 'closed', focused: true, unread: false };
  }

  /*
   * 一条消息到达。
   *
   * 只有在「面板开着且窗口有焦点」时才算已读。面板开着但窗口在后台不算——用户看不到，
   * 那正是「不能因为面板开着就当作已读」这条要求的内容（票面第 11 条）。
   *
   * A message arrives.
   *
   * It counts as read only when the panel is open *and* the window has focus. An open panel
   * on a background window does not: the user cannot see it, which is exactly what "an open
   * panel does not make it read" says (ticket item 11).
   */
  function receive(state) {
    if (state.open === 'open' && state.focused) {
      return { open: state.open, focused: state.focused, unread: false };
    }
    return { open: state.open, focused: state.focused, unread: true };
  }

  /* 打开面板。若同时有焦点，未读就地消费。失焦时打开不该清掉红点——看不见的东西
     不能算读过。
     Open the panel. With focus, unread is consumed on the spot. Opening while unfocused
     must not clear it: what cannot be seen has not been read. */
  function openPanel(state) {
    var unread = state.focused ? false : state.unread;
    return { open: 'open', focused: state.focused, unread: unread };
  }

  /* 收起面板。收起本身不改变未读：已经读过的消息不会因为收起又变回未读。
     Close the panel. Closing does not change unread: a message already read does not become
     unread again by closing. */
  function closePanel(state) {
    return { open: 'closed', focused: state.focused, unread: state.unread };
  }

  /*
   * 焦点变化。
   *
   * 获得焦点时，如果面板开着就地消费未读——这正是「窗口从后台切回前台且面板已打开时，
   * 红点与标题前缀一起消失」（票面第 10 条）。
   *
   * 失去焦点只记下状态，不动未读：已经读过的消息不会因为窗口到后台又变未读。
   *
   * A focus change.
   *
   * Gaining focus consumes unread when the panel is open — exactly "switching back to the
   * foreground with the panel open clears both the dot and the title prefix" (ticket item 10).
   *
   * Losing focus only records it and leaves unread alone: a message already read does not
   * become unread because the window went to the background.
   */
  function setFocus(state, focused) {
    if (focused && state.open === 'open') {
      return { open: state.open, focused: true, unread: false };
    }
    return { open: state.open, focused: focused, unread: state.unread };
  }

  /* 是否该显示红点。就是 unread 本身——判断只在一个地方做，渲染层不自己再推一遍。
     Whether to show the dot: just unread. The decision lives in one place; the renderer does
     not re-derive it. */
  function showsDot(state) {
    return state.unread;
  }

  /*
   * 页面标题。前缀只在未读时出现，且**不带计数**——票面明确要求红点而非数字角标，
   * 标题前缀同理。
   *
   * The page title. The prefix appears only while unread and carries **no count**: the ticket
   * asks for a dot rather than a numeric badge, and the title prefix follows the same rule.
   */
  function titleFor(state, roomName) {
    return state.unread ? '● ' + roomName + ' - 会议' : roomName + ' - 会议';
  }

  /*
   * 一条收到的 datachannel 文本该不该进消息列表。
   *
   * 服务端已经覆盖了 from，所以这里只做「结构是否可用」的判断：解析失败、kind 不是
   * chat、text 不是字符串或为空，一律丢弃。超长消息也丢——票面要求「超长消息被丢弃且
   * 界面不崩」，而渲染层不该成为长度限制的守门人，判断放在这里才可单测。
   *
   * 不读客户端自带的 from：服务端不转发它（会用自己的 user_id 覆盖），依赖它等于依赖
   * 一个不会出现的字段。
   *
   * Whether a received datachannel text belongs in the message list.
   *
   * The server already overwrote from, so this only judges "is the shape usable": a parse
   * failure, a kind that is not chat, or a text that is not a non-empty string is dropped.
   * Oversized text is dropped too — the ticket requires "an oversized message is discarded
   * and the UI does not break", and the renderer must not be the length gatekeeper; putting
   * the check here is what makes it testable.
   *
   * A client-provided from is not read: the server does not forward it (it overwrites with
   * its own user_id), so depending on it would be depending on a field that never arrives.
   */
  var MAX_TEXT_LENGTH = 2000;

  function parseIncoming(raw) {
    if (typeof raw !== 'string' || raw === '') return null;

    var message;
    try {
      message = JSON.parse(raw);
    } catch (err) {
      return null;
    }
    if (!message || typeof message !== 'object') return null;
    if (message.kind !== 'chat') return null;
    if (typeof message.text !== 'string') return null;

    var text = message.text;
    if (text === '') return null;
    if (text.length > MAX_TEXT_LENGTH) return null;

    /* from 由服务端填。缺失就丢掉：一条不知道是谁说的话，显示出来只会让人困惑。
       from is filled in by the server. Absent means drop: a message from nobody in particular
       only confuses the list. */
    if (typeof message.from !== 'string' || message.from === '') return null;

    return { from: message.from, text: text };
  }

  /* 一条要发出去的聊天。空白不发送——票面第 6 条。发送时**不带 from**：服务端会覆盖，
     带了也不会被读，但多一个字段会让后来的人以为它有作用。
     A chat message to send. Blank is never sent (ticket item 6). No from is included: the
     server overwrites it and does not read it, and carrying it would suggest it matters. */
  function outgoing(text) {
    if (typeof text !== 'string') return null;
    if (text.trim() === '') return null;
    if (text.length > MAX_TEXT_LENGTH) return null;
    return { kind: 'chat', text: text };
  }

  /*
   * 自己的静音状态，供别人判断「这个人静音了所以不参与说话高亮」。
   *
   * 状态自报与聊天共用一条通道（见 design.md §7.6.1）：两者都是「小、低频」，为状态单开
   * 一条通道要多一条 m-line，而 m-line 在入会时就被冻结了。
   *
   * 不发 from：服务端用 user_id 覆盖。字段名与服务端读的一致（audio_muted / video_muted），
   * 服务端对类型不对的帧直接丢弃，所以这里必须是布尔。
   *
   * Your own mute state, so others can tell "this person is muted and takes no part in the
   * speech highlight".
   *
   * State shares the chat channel (see design.md §7.6.1): both are small and infrequent, and a
   * second channel for state would need another m-line, which is frozen at join.
   *
   * No from: the server overwrites it with user_id. The field names match what the server reads
   * (audio_muted / video_muted), and it drops a frame whose types are wrong, so these must be
   * booleans.
   */
  function outgoingState(audioMuted, videoMuted) {
    return {
      kind: 'state',
      audio_muted: !!audioMuted,
      video_muted: !!videoMuted,
    };
  }

  /* 一条收到的状态自报。这里不关心是谁——from 由服务端填，调用方拿它更新自己那份
     「谁静音了」的表。返回 null 表示帧不可用。
     A received state report. Who sent it is not decided here — from is filled in by the server,
     and the caller updates its own "who is muted" table with it. null means an unusable frame. */
  function parseState(raw) {
    if (typeof raw !== 'string' || raw === '') return null;

    var message;
    try {
      message = JSON.parse(raw);
    } catch (err) {
      return null;
    }
    if (!message || typeof message !== 'object') return null;
    if (message.kind !== 'state') return null;
    if (typeof message.audio_muted !== 'boolean') return null;
    if (typeof message.video_muted !== 'boolean') return null;
    if (typeof message.from !== 'string' || message.from === '') return null;

    return {
      from: message.from,
      audioMuted: message.audio_muted,
      videoMuted: message.video_muted,
    };
  }

  /* 判断一条原始帧是聊天还是状态自报，供同一个 onmessage 分流。返回 'chat' / 'state' /
     其他值（无法识别）。分流按 kind 而不按内容猜。
     Classifies a raw frame as chat or a state report for the single onmessage. Returns 'chat',
     'state', or anything else for an unrecognisable frame. It branches on kind, never guesses
     from the content. */
  function frameKind(raw) {
    if (typeof raw !== 'string' || raw === '') return null;
    var parsed;
    try {
      parsed = JSON.parse(raw);
    } catch (err) {
      return null;
    }
    if (!parsed || typeof parsed !== 'object') return null;
    if (parsed.kind === 'chat') return 'chat';
    if (parsed.kind === 'state') return 'state';
    return null;
  }

  return {
    MAX_TEXT_LENGTH: MAX_TEXT_LENGTH,
    initialState: initialState,
    receive: receive,
    openPanel: openPanel,
    closePanel: closePanel,
    setFocus: setFocus,
    showsDot: showsDot,
    titleFor: titleFor,
    parseIncoming: parseIncoming,
    outgoing: outgoing,
    outgoingState: outgoingState,
    parseState: parseState,
    frameKind: frameKind,
  };
});
