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
    root.WebRoomChat = api;
  }
})(typeof self !== 'undefined' ? self : this, function () {
  'use strict';

  /*
   * 初始状态：停在「参会者」面板，窗口默认认为有焦点（刚入会时确实有），没有未读。
   *
   * 关于 tab 字段：'people' / 'chat' 而不是布尔值。聊天搬进侧栏成为其中一个面板之后
   * （票 11），「聊天是不是开着」与「侧栏选中哪个面板」成了同一件事，所以这个字段记的
   * 是**选中哪个面板**，不是「有没有展开」。用布尔值的话，「默认停在参会者」与
   * 「聊天开着」在代码里会长得一样，读起来要靠上下文推断。
   *
   * Initial state: the participants pane is selected, the window is assumed focused (it is,
   * right after joining), nothing unread.
   *
   * tab is 'people' / 'chat' rather than a boolean. Once the chat moved into the sidebar as
   * one of its panes (ticket 11), "is the chat open" and "which pane is the sidebar showing"
   * became the same question, so this field records **which pane is selected** rather than
   * whether something is expanded. With a boolean, "the participants pane by default" and
   * "the chat is open" would look identical in code and have to be inferred from context.
   */
  function initialState() {
    return { tab: 'people', focused: true, unread: false };
  }

  /*
   * 一条消息到达。
   *
   * 只有在「聊天面板正显示且窗口有焦点」时才算已读。聊天页开着但窗口在后台不算——用户
   * 看不到，那正是「不能因为开着就当作已读」这条要求的内容（票面第 11 条）。
   *
   * A message arrives.
   *
   * It counts as read only when the chat pane is showing *and* the window has focus. A chat
   * pane on a background window does not: the user cannot see it, which is exactly what
   * "showing it does not make it read" says (ticket item 11).
   */
  function receive(state) {
    if (state.tab === 'chat' && state.focused) {
      return { tab: state.tab, focused: state.focused, unread: false };
    }
    return { tab: state.tab, focused: state.focused, unread: true };
  }

  /*
   * 切到另一个面板。
   *
   * 切到聊天面板时，若同时有焦点，未读就地消费。失焦时切过去不该清掉红点——看不见的
   * 东西不能算读过。切回参会者面板不清未读：已经读过的消息不会因为切走又变未读。
   *
   * 认不出的面板名按没听见处理（状态原样返回）。认下它会让「不是聊天页就算未读」那条
   * 规则把一个不存在的面板也判成未读。
   *
   * Switch to another pane.
   *
   * Switching to the chat pane consumes unread on the spot when the window has focus.
   * Switching while unfocused must not clear it: what cannot be seen has not been read.
   * Switching back to the participants pane does not clear unread: a message already read
   * does not become unread again by switching away.
   *
   * An unrecognised pane name is ignored (the state comes back unchanged). Accepting it
   * would make the "anything but the chat pane counts as unread" rule fire for a pane that
   * does not exist.
   */
  function selectTab(state, tab) {
    if (tab !== 'people' && tab !== 'chat') return state;
    if (tab === 'chat') {
      var unread = state.focused ? false : state.unread;
      return { tab: tab, focused: state.focused, unread: unread };
    }
    return { tab: tab, focused: state.focused, unread: state.unread };
  }

  /*
   * 焦点变化。
   *
   * 获得焦点时，如果聊天面板正显示就地消费未读——这正是「窗口从后台切回前台且聊天开着时，
   * 红点与标题前缀一起消失」（票面第 10 条）。
   *
   * 失去焦点只记下状态，不动未读：已经读过的消息不会因为窗口到后台又变未读。
   *
   * A focus change.
   *
   * Gaining focus consumes unread when the chat pane is showing — exactly "switching back
   * to the foreground with the chat showing clears both the dot and the title prefix"
   * (ticket item 10).
   *
   * Losing focus only records it and leaves unread alone: a message already read does not
   * become unread because the window went to the background.
   */
  function setFocus(state, focused) {
    if (focused && state.tab === 'chat') {
      return { tab: state.tab, focused: true, unread: false };
    }
    return { tab: state.tab, focused: focused, unread: state.unread };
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

  /* 链接段尾部会剥掉的句子标点，以及会被一起收进链接的包裹符。右括号单列：它们要
     先判配对，不能一刀切。
     Sentence punctuation trimmed off a link segment's tail, plus the wrappers that would
     otherwise be swallowed. Brackets are handled separately: pairing decides, so they
     cannot be cut unconditionally. */
  var URL_TAIL_PUNCT = '.,;:!?"\'<>`';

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
   * 状态自报与聊天共用一条通道：两者都是「小、低频」，为状态单开
   * 一条通道要多一条 m-line，而 m-line 在入会时就被冻结了。
   *
   * 不发 from：服务端用 user_id 覆盖。字段名与服务端读的一致（audio_muted / video_muted），
   * 服务端对类型不对的帧直接丢弃，所以这里必须是布尔。
   *
   * Your own mute state, so others can tell "this person is muted and takes no part in the
   * speech highlight".
   *
   * State shares the chat channel: both are small and infrequent, and a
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

  /*
   * 把一段聊天文本按 http/https URL 切成段。
   *
   * 为什么放在这里：切段的每条规则（什么算链接、从哪开始到哪结束）都要能单测钉住，
   * 而渲染层只该管「一段怎么画成节点」。返回 [{ url: true|false, text }]，url 为真的
   * 段是链接；把所有 text 拼回来与原文逐字一致，渲染才不会改写用户看到的字。
   *
   * 规则：只认 http 与 https，大小写都认（URL 语法本就如此）。scheme 必须在词头——
   * 前一个字符是字母或数字就不切，xhttps:// 里那截不是链接的开头。链接段只收 ASCII
   * 可见字符，碰到空白或非 ASCII（中文、表情）就停：中文紧贴链接收尾是聊天里的常态，
   * 整段吞进去，复制出来就是一条混着汉字的坏链接。收完再把尾巴上的句子标点剥掉：
   * 「看这个 https://a.dev)」里的右括号是句子的一部分，不是地址；但括号在段内配成对
   * 时保留，维基的 Foo_(bar) 整个都是地址。scheme 后面至少要跟一个字符，剥完标点就
   * 不剩字符的光杆 https:// 不算链接。javascript: 之类其他 scheme 一律不切：点击是
   * 复制不是导航，把它们画成可点元素等于向用户宣称「这是个链接」。
   *
   * Splits a chat text into segments around http/https URLs.
   *
   * Why here: every rule of the split (what is a link, where it starts and ends) must be
   * unit-testable, while the renderer only decides how a segment becomes a node. Returns
   * [{ url: true|false, text }]; joining every text reproduces the input verbatim, so
   * rendering never rewrites what the user sees.
   *
   * Rules: only http and https, either case (URL syntax is case-insensitive already). The
   * scheme must start at a word head — no split when the previous character is a letter or
   * digit; the "http://" inside "xhttps://" is not where a link begins. A link segment
   * takes printable ASCII and stops at whitespace or the first non-ASCII character
   * (Chinese, an emoji): text glued right after a link is normal in chat, and swallowing
   * it would copy a broken URL. Sentence punctuation is then trimmed off the tail: the
   * closing paren in "see https://a.dev)" belongs to the sentence, not the address; a
   * bracket that is paired inside the segment stays, so the wiki Foo_(bar) keeps its own.
   * At least one character must follow the scheme once the punctuation is gone; a bare
   * "https://" is not a link. Other schemes such as javascript: never split: the click
   * copies rather than navigates, but painting them clickable would advertise them as
   * links.
   */
  function splitLinks(text) {
    if (typeof text !== 'string' || text === '') return [];

    var segments = [];
    var plainStart = 0;
    var i = 0;
    while (i < text.length) {
      var schemeLen = schemeLengthAt(text, i);
      var end = i + schemeLen;
      if (schemeLen && !isAsciiAlnum(text.charAt(i - 1))) {
        while (end < text.length && isUrlCharCode(text.charCodeAt(end))) end += 1;
        end = trimUrlTail(text, i, end);
      }
      if (end > i + schemeLen) {
        if (i > plainStart) segments.push({ url: false, text: text.slice(plainStart, i) });
        segments.push({ url: true, text: text.slice(i, end) });
        plainStart = end;
        i = end;
      } else {
        i += 1;
      }
    }
    if (i > plainStart) segments.push({ url: false, text: text.slice(plainStart) });
    return segments;
  }

  /* 每剥一个字符就重新判一次：右括号配不配对取决于剥到哪为止。
     Re-checked after every character: whether a bracket is paired depends on how far the
     trim has got. */
  function trimUrlTail(text, start, end) {
    while (end > start) {
      var ch = text.charAt(end - 1);
      var opener = openerFor(ch);
      if (opener) {
        if (!isPairedCloser(text, start, end, ch, opener)) { end -= 1; continue; }
        break;
      }
      if (URL_TAIL_PUNCT.indexOf(ch) !== -1) { end -= 1; continue; }
      break;
    }
    return end;
  }

  /* 右括号对应的左括号；不是右括号返回空串。
     The opener matching a closer, or the empty string when the character is not a closer. */
  function openerFor(ch) {
    if (ch === ')') return '(';
    if (ch === ']') return '[';
    if (ch === '}') return '{';
    return '';
  }

  /* 段内 [start, end) 里这个右括号有没有自己的左括号。多出来的右括号是句子的标点，
     所以剥；配成对的属于地址本身，所以留。
     Whether this closer has its own opener inside [start, end). A surplus closer is the
     sentence's punctuation and gets trimmed; a paired one belongs to the address and
     stays. */
  function isPairedCloser(text, start, end, closer, opener) {
    var opens = 0;
    var closes = 0;
    for (var k = start; k < end; k += 1) {
      var c = text.charAt(k);
      if (c === opener) opens += 1;
      else if (c === closer) closes += 1;
    }
    return closes <= opens;
  }

  /* text 在 i 处是否以 http:// 或 https:// 开头，是则返回 scheme 长度。
     Whether text starts with http:// or https:// at i, returning the scheme length. */
  function schemeLengthAt(text, i) {
    if (text.slice(i, i + 7).toLowerCase() === 'http://') return 7;
    if (text.slice(i, i + 8).toLowerCase() === 'https://') return 8;
    return 0;
  }

  /* 是否 ASCII 字母或数字。charAt 越界返回空串，code 是 NaN，三个比较都为假——
     正好把「字符串开头」也归进可切的位置。
     Whether the character is an ASCII letter or digit. charAt out of range returns an
     empty string whose code is NaN, all comparisons false — which lands "start of the
     string" on the splittable side too. */
  function isAsciiAlnum(ch) {
    var code = ch.charCodeAt(0);
    return (code >= 0x30 && code <= 0x39) || (code >= 0x41 && code <= 0x5a)
      || (code >= 0x61 && code <= 0x7a);
  }

  /* 是否链接段可收的字符：ASCII 可见字符。真实 URL 里非 ASCII 本来就要转义，这条规则
     顺带让紧贴链接的中文、表情终止链接，而不是被吞进去。
     Whether a character may enter a link segment: printable ASCII. Non-ASCII has to be
     escaped in a real URL anyway; as a side effect, Chinese or an emoji glued to a link
     ends it rather than being swallowed. */
  function isUrlCharCode(code) {
    return code > 0x20 && code < 0x7f;
  }

  return {
    MAX_TEXT_LENGTH: MAX_TEXT_LENGTH,
    initialState: initialState,
    receive: receive,
    selectTab: selectTab,
    setFocus: setFocus,
    showsDot: showsDot,
    titleFor: titleFor,
    parseIncoming: parseIncoming,
    outgoing: outgoing,
    outgoingState: outgoingState,
    parseState: parseState,
    frameKind: frameKind,
    splitLinks: splitLinks,
  };
});
