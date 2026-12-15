#!/usr/bin/env node
/*
 * 聊天未读状态机与信封解析的单测。不需要浏览器：
 *
 *     node tests/js/chat.test.js
 *
 * 用 Node 内置的 node:test 与 node:assert，零依赖。
 *
 * Unit tests for the chat unread state machine and envelope parsing. No browser:
 *
 *     node tests/js/chat.test.js
 *
 * Built-in node:test and node:assert, no dependencies.
 */
'use strict';

const test = require('node:test');
const assert = require('node:assert');

const chat = require('../../www/webrtc_sfu/js/chat.js');

/* ---------------- 初始状态 ---------------- */

test('the participants pane is selected at the start, focused, nothing unread', () => {
  // 票 11：聊天搬进右栏成为「聊天」tab，默认停在「参会者」上。有焦点是因为刚入会后
  // 窗口确实是前台。
  // Ticket 11: the chat moved into the sidebar as a "chat" tab, and the participants pane is
  // selected at first. Focused because the window is in fact foreground after joining.
  const s = chat.initialState();
  assert.strictEqual(s.tab, 'people');
  assert.strictEqual(s.focused, true);
  assert.strictEqual(s.unread, false);
  assert.strictEqual(chat.showsDot(s), false);
});

/* ---------------- 三条要求的转移 ---------------- */

test('the participants pane plus a message means unread', () => {
  // 参会者页 + 来消息 → 未读。票面第一条转移。
  // Participants pane + a message -> unread. The ticket's first transition.
  const s = chat.receive(chat.initialState());
  assert.strictEqual(s.unread, true);
  assert.strictEqual(chat.showsDot(s), true);
  assert.strictEqual(s.tab, 'people', 'receiving must not switch the pane');
});

test('the chat pane with focus plus a message stays read', () => {
  // 聊天页 + 有焦点 + 来消息 → 已读（就地消费，不加红点）。
  // Chat pane + focused + a message -> read, consumed on the spot with no dot.
  const onChat = chat.selectTab(chat.initialState(), 'chat');
  const s = chat.receive(onChat);
  assert.strictEqual(s.unread, false);
  assert.strictEqual(chat.showsDot(s), false);
});

test('the chat pane without focus plus a message stays unread', () => {
  // 聊天页 + 失焦 + 来消息 → 未读。这正是「不能因为开着就当作已读」。
  // Chat pane + unfocused + a message -> unread. Exactly "showing it does not make it read".
  const blurred = chat.setFocus(chat.selectTab(chat.initialState(), 'chat'), false);
  const s = chat.receive(blurred);
  assert.strictEqual(s.unread, true, 'a chat pane you cannot see must not swallow messages');
  assert.strictEqual(chat.showsDot(s), true);
});

/* ---------------- 切换面板 ---------------- */

test('switching to the chat pane with focus clears unread', () => {
  // 在参会者页攒了未读，切到聊天页且在前台 → 清掉。
  // Unread accumulated on the participants pane; switching to the chat pane in the
  // foreground clears it.
  const unread = chat.receive(chat.initialState());
  const onChat = chat.selectTab(unread, 'chat');
  assert.strictEqual(onChat.tab, 'chat');
  assert.strictEqual(onChat.unread, false);
});

test('switching to the chat pane while unfocused keeps unread', () => {
  // 失焦状态下切过去：看不见，不能算读过。
  // Switching while unfocused: invisible, so not read.
  const blurred = chat.setFocus(chat.initialState(), false);
  const unread = chat.receive(blurred);
  const onChat = chat.selectTab(unread, 'chat');
  assert.strictEqual(onChat.tab, 'chat');
  assert.strictEqual(onChat.unread, true, 'a pane you cannot see must not mark read');
});

test('switching back to the participants pane does not resurrect unread', () => {
  // 读过的消息不会因为切走又变未读。
  // A read message does not become unread by switching away.
  const read = chat.receive(chat.selectTab(chat.initialState(), 'chat'));
  assert.strictEqual(read.unread, false);
  const back = chat.selectTab(read, 'people');
  assert.strictEqual(back.tab, 'people');
  assert.strictEqual(back.unread, false);
});

test('an unknown pane name is refused', () => {
  // 状态机只认「参会者」与「聊天」两个面板。传进来一个别的名字就当没听见——认下它会让
  // 「不是聊天页就算未读」那条规则把一个不存在的面板也判成未读。
  // The state machine knows two panes. An unknown name is ignored: accepting it would make
  // the "anything but the chat pane counts as unread" rule fire for a pane that does not exist.
  const s = chat.initialState();
  const after = chat.selectTab(s, 'bogus');
  assert.strictEqual(after.tab, 'people');
  assert.deepStrictEqual(after, s, 'an unknown pane must leave the state alone');
});

/* ---------------- 焦点 ---------------- */

test('regaining focus with the chat pane selected clears unread', () => {
  // 票面第 10 条：从后台切回前台且聊天页开着 → 红点与前缀一起消失。
  // Ticket item 10: back to the foreground with the chat pane showing clears both.
  const blurred = chat.setFocus(chat.selectTab(chat.initialState(), 'chat'), false);
  const unread = chat.receive(blurred);
  assert.strictEqual(unread.unread, true);

  const refocused = chat.setFocus(unread, true);
  assert.strictEqual(refocused.unread, false);
  assert.strictEqual(refocused.tab, 'chat', 'focus must not switch the pane');
});

test('regaining focus with the participants pane selected keeps unread', () => {
  // 停在参会者页就切回前台：没有可看的东西，红点要留着。
  // Back to the foreground on the participants pane: nothing was shown, so the dot stays.
  const blurred = chat.setFocus(chat.initialState(), false);
  const unread = chat.receive(blurred);
  const refocused = chat.setFocus(unread, true);
  assert.strictEqual(refocused.unread, true, 'focus alone must not mark the chat read');
});

test('losing focus does not turn a read message unread', () => {
  // 已读的不能因为窗口到后台又变未读。
  // A read message must not become unread because the window went to the background.
  const read = chat.receive(chat.selectTab(chat.initialState(), 'chat'));
  const blurred = chat.setFocus(read, false);
  assert.strictEqual(blurred.unread, false);
});

/* ---------------- 标题 ---------------- */

test('the title carries no count', () => {
  // 前缀是「● 房间名 - 会议」，不带数字。三条未读也只给一个点。
  // The prefix is "● room - meeting" with no number. Three unread still yield one dot.
  const unread = chat.receive(chat.receive(chat.receive(chat.initialState())));
  assert.strictEqual(chat.titleFor(unread, 'demo'), '● demo - 会议');
  assert.ok(!/\d/.test(chat.titleFor(unread, 'demo')), 'the title must contain no digits');
});

test('the plain title is restored when read', () => {
  const s = chat.receive(chat.initialState());
  const read = chat.selectTab(s, 'chat');
  assert.strictEqual(chat.titleFor(read, 'demo'), 'demo - 会议');
});

/* ---------------- 收到的信封 ---------------- */

test('a well-formed chat envelope is accepted', () => {
  const got = chat.parseIncoming(JSON.stringify({ kind: 'chat', from: 'alice', text: 'hi' }));
  assert.deepStrictEqual(got, { from: 'alice', text: 'hi' });
});

test('malformed input is dropped rather than thrown', () => {
  // 每一种坏输入都返回 null，不抛。渲染层不该为对端送来的坏数据写 try/catch。
  // Every bad input returns null instead of throwing; the renderer should not need a
  // try/catch for data a peer sent.
  const bad = [
    null,
    undefined,
    42,
    {},
    '',
    'not json',
    '{',
    JSON.stringify(null),
    JSON.stringify('a string'),
    JSON.stringify({}),                                    // no kind
    JSON.stringify({ kind: 'state', from: 'a', text: 'x' }),
    JSON.stringify({ kind: 'chat', from: 'a' }),            // no text
    JSON.stringify({ kind: 'chat', from: 'a', text: 5 }),
    JSON.stringify({ kind: 'chat', from: 'a', text: '' }),
    JSON.stringify({ kind: 'chat', text: 'hi' }),           // no from
    JSON.stringify({ kind: 'chat', from: '', text: 'hi' }),
    JSON.stringify({ kind: 'chat', from: 7, text: 'hi' }),
  ];

  for (const raw of bad) {
    assert.strictEqual(chat.parseIncoming(raw), null,
      'must be dropped: ' + JSON.stringify(raw));
  }
});

test('an oversized message is dropped', () => {
  // 票面要求「超长消息被丢弃且界面不崩」。
  // The ticket requires an oversized message to be discarded without breaking the UI.
  const huge = 'x'.repeat(chat.MAX_TEXT_LENGTH + 1);
  assert.strictEqual(chat.parseIncoming(JSON.stringify({ kind: 'chat', from: 'a', text: huge })), null);

  // 正好在上限上的要接受：边界不能差一。
  // Exactly at the limit is accepted: the boundary must not be off by one.
  const exact = 'x'.repeat(chat.MAX_TEXT_LENGTH);
  assert.notStrictEqual(chat.parseIncoming(JSON.stringify({ kind: 'chat', from: 'a', text: exact })), null);
});

test('a client-supplied from is not trusted for anything but display', () => {
  // 服务端覆盖 from，所以这里拿到的就是服务端的值。断言只说明「解析用服务端给的那个」，
  // 不额外拼一份。
  // The server overwrites from, so whatever arrives here is the server's value. This only
  // asserts parsing uses what the server sent rather than fabricating one.
  const got = chat.parseIncoming(JSON.stringify({ kind: 'chat', from: 'server-value', text: 'hi' }));
  assert.strictEqual(got.from, 'server-value');
});

/* ---------------- 发出的信封 ---------------- */

test('outgoing carries kind and text but no from', () => {
  // 不带 from：服务端会覆盖，带了也没用，多一个字段反而让后来的人以为它有效。
  // No from: the server overwrites it, so it would do nothing while suggesting it might.
  assert.deepStrictEqual(chat.outgoing('hello'), { kind: 'chat', text: 'hello' });
});

test('blank outgoing is refused', () => {
  // 空白不发送。全空白（空格、制表、换行）也算空白。
  // Blank is never sent; whitespace-only counts as blank.
  for (const text of ['', '   ', '\n', '\t', '  \n\t ']) {
    assert.strictEqual(chat.outgoing(text), null, 'must refuse: ' + JSON.stringify(text));
  }
});

test('outgoing keeps internal whitespace and newlines intact', () => {
  // 多行消息要原样发出：Shift+Enter 换行是票面要求。
  // Multi-line text goes out unchanged: Shift+Enter newlines are a ticket requirement.
  assert.deepStrictEqual(chat.outgoing('a\nb'), { kind: 'chat', text: 'a\nb' });
});

/* ---------------- 链接切段 ---------------- */

test('plain text without a URL stays one text segment', () => {
  // 没有链接就是整段文本，渲染层画一个文本节点完事。
  // No link means one whole text segment; the renderer draws one text node for it.
  assert.deepStrictEqual(chat.splitLinks('hello 世界'),
    [{ url: false, text: 'hello 世界' }]);
});

test('a URL in the middle splits three ways', () => {
  // 两头的文本原样保留，链接段夹在中间。
  // The text on both sides is kept verbatim with the URL segment between.
  assert.deepStrictEqual(chat.splitLinks('看这个 https://example.com/x?a=1 谢谢'),
    [
      { url: false, text: '看这个 ' },
      { url: true, text: 'https://example.com/x?a=1' },
      { url: false, text: ' 谢谢' },
    ]);
});

test('a bare URL is one url segment, http included', () => {
  assert.deepStrictEqual(chat.splitLinks('https://example.com'),
    [{ url: true, text: 'https://example.com' }]);
  assert.deepStrictEqual(chat.splitLinks('http://a.dev/path#frag'),
    [{ url: true, text: 'http://a.dev/path#frag' }]);
});

test('the scheme is case-insensitive', () => {
  // scheme 按 URL 语法本就不区分大小写；切段照原样保留，不改写用户输入。
  // Schemes are case-insensitive per URL syntax; the segment keeps the text as typed.
  assert.deepStrictEqual(chat.splitLinks('HTTPS://EXAMPLE.COM/A'),
    [{ url: true, text: 'HTTPS://EXAMPLE.COM/A' }]);
});

test('only http and https split; everything else stays text', () => {
  // 只切这两个 scheme：点击是复制不是导航，但把 javascript: 也画成可点元素，等于向
  // 用户宣称「这是个链接」；裸主机名不带 scheme，同样按文本处理。
  // Only these two schemes split: the click copies rather than navigates, but painting
  // javascript: as a link element would advertise it as one; a bare host name carries no
  // scheme and stays text too.
  for (const text of [
    'javascript:alert(1)',
    'ftp://files.example.com',
    'data:text/plain,hi',
    'www.example.com',
  ]) {
    assert.deepStrictEqual(chat.splitLinks(text), [{ url: false, text }],
      'must stay plain text: ' + JSON.stringify(text));
  }
});

test('a scheme glued into a word does not split', () => {
  // 前一个字符是字母或数字就不切：xhttps:// 里那截不是链接的开头，切了用户看到的
  // 字就被换了个不存在的链接。
  // No split when the scheme is glued to a letter or digit: the "http://" inside
  // "xhttps://" is not where a link starts, and cutting there would turn what the user
  // sees into a link that does not exist.
  assert.deepStrictEqual(chat.splitLinks('xhttps://example.com'),
    [{ url: false, text: 'xhttps://example.com' }]);
});

test('a segment ends at whitespace or the first non-ASCII character', () => {
  // 中文紧贴链接收尾是聊天里的常态；链接只收 ASCII 可见字符，中文、表情、空白都终止，
  // 否则复制出来的是一条混着汉字的坏链接。
  // Text glued right after a link is normal in chat; a link takes printable ASCII only,
  // ended by whitespace, Chinese or an emoji, or the copy would carry a broken URL.
  assert.deepStrictEqual(chat.splitLinks('看https://example.com/a好'),
    [
      { url: false, text: '看' },
      { url: true, text: 'https://example.com/a' },
      { url: false, text: '好' },
    ]);
  assert.deepStrictEqual(chat.splitLinks('https://example.com/a\n下一行'),
    [
      { url: true, text: 'https://example.com/a' },
      { url: false, text: '\n下一行' },
    ]);
});

test('a scheme with nothing after it is not a link', () => {
  // 光杆 https:// 后面一个字符都没有，不算链接；切了它只会给用户一个点了没用的空链。
  // A bare "https://" with nothing after it is not a link; splitting it would only hand
  // the user an empty link that does nothing.
  assert.deepStrictEqual(chat.splitLinks('看 https:// 空的'),
    [{ url: false, text: '看 https:// 空的' }]);
});

test('a sentence ending right after a link keeps its punctuation out of the link', () => {
  // 聊天里的链接常被句子标点直接收尾：右括号、句点、逗号、引号都不属于地址，
  // 留在链接段里复制出去就是一条打不开的坏链接。剥掉它们，标点落回文本段，
  // 拼起来仍是原文。
  // A link in chat is often closed straight by sentence punctuation: a closing paren,
  // a full stop, a comma, a quote — none of them belong to the address, and keeping
  // them would copy a URL that does not open. They are trimmed back into the text
  // segment, and the join is still verbatim.
  assert.deepStrictEqual(chat.splitLinks('见 https://a.dev)'),
    [{ url: false, text: '见 ' }, { url: true, text: 'https://a.dev' }, { url: false, text: ')' }]);
  assert.deepStrictEqual(chat.splitLinks('(https://a.dev/x)'),
    [{ url: false, text: '(' }, { url: true, text: 'https://a.dev/x' }, { url: false, text: ')' }]);
  assert.deepStrictEqual(chat.splitLinks('看 https://a.dev/x.'),
    [{ url: false, text: '看 ' }, { url: true, text: 'https://a.dev/x' }, { url: false, text: '.' }]);
  assert.deepStrictEqual(chat.splitLinks('"https://a.dev/x"'),
    [{ url: false, text: '"' }, { url: true, text: 'https://a.dev/x' }, { url: false, text: '"' }]);
});

test('a bracket paired inside the link belongs to the URL and stays', () => {
  // 维基那种 Foo_(bar) 的路由整个都是地址；括号在段内配成对就不能剥。多出来的
  // 右括号（段里没有对应的左括号）才是句子的标点。
  // A wiki route like Foo_(bar) is entirely address; a bracket paired inside the segment
  // must not be trimmed. Only a surplus closing bracket — one whose opener is absent —
  // is the sentence's punctuation.
  assert.deepStrictEqual(chat.splitLinks('https://en.wikipedia.org/wiki/Foo_(bar)'),
    [{ url: true, text: 'https://en.wikipedia.org/wiki/Foo_(bar)' }]);
  assert.deepStrictEqual(chat.splitLinks('https://en.wikipedia.org/wiki/Foo_(bar))'),
    [
      { url: true, text: 'https://en.wikipedia.org/wiki/Foo_(bar)' },
      { url: false, text: ')' },
    ]);
  assert.deepStrictEqual(chat.splitLinks('https://a.dev))'),
    [{ url: true, text: 'https://a.dev' }, { url: false, text: '))' }]);
});

test('angle brackets and backticks pasted around a link are trimmed too', () => {
  // 把链接贴在 <...> 或反引号里是粘贴日志、Markdown 时的常态；这些包裹符不是地址
  // 的一部分，收进链接段复制出去同样打不开。
  // Wrapping a link in <...> or backticks is normal when pasting logs or Markdown; those
  // wrappers are not part of the address and would copy a URL that does not open.
  assert.deepStrictEqual(chat.splitLinks('看 <https://a.dev>'),
    [{ url: false, text: '看 <' }, { url: true, text: 'https://a.dev' }, { url: false, text: '>' }]);
  assert.deepStrictEqual(chat.splitLinks('`https://a.dev/x`'),
    [{ url: false, text: '`' }, { url: true, text: 'https://a.dev/x' }, { url: false, text: '`' }]);
});

test('trimming punctuation can leave a bare scheme, which is not a link', () => {
  // 剥完标点不剩字符时与光杆 scheme 同一条路：https://) 里什么都没有，不算链接。
  // With the punctuation gone nothing is left, which is the bare-scheme case: "https://)"
  // carries no address and is not a link.
  assert.deepStrictEqual(chat.splitLinks('https://)'),
    [{ url: false, text: 'https://)' }]);
  assert.deepStrictEqual(chat.splitLinks('看 https://'),
    [{ url: false, text: '看 https://' }]);
});

test('two URLs each get their own segment', () => {
  assert.deepStrictEqual(chat.splitLinks('https://a.dev http://b.dev'),
    [
      { url: true, text: 'https://a.dev' },
      { url: false, text: ' ' },
      { url: true, text: 'http://b.dev' },
    ]);
});

test('joining the segments reproduces the text exactly', () => {
  // 渲染按段画节点，段拼起来必须与原文逐字一致，否则界面上的字被切段改写。
  // The renderer draws a node per segment, so the join must reproduce the text
  // verbatim, or the split has rewritten what the user sees.
  for (const text of [
    '',
    'hi',
    '看 https://a.dev/好 唷',
    'HTTPS://A.dev/ok',
    'xhttps://a',
    'a https://b https://c',
    '看 https://a.dev) 后面',
    'https://en.wikipedia.org/wiki/Foo_(bar)',
    '"https://a.dev/x".',
    '看 <https://a.dev>',
  ]) {
    assert.strictEqual(chat.splitLinks(text).map((s) => s.text).join(''), text,
      'the join must be verbatim: ' + JSON.stringify(text));
  }
});

test('splitLinks never throws on non-string input', () => {
  // 调用方来的都是字符串，这里仍然兜一层：渲染层不该为任何输入写 try/catch。
  // Callers always pass strings; this guards anyway, so the renderer needs no
  // try/catch for any input.
  assert.deepStrictEqual(chat.splitLinks(null), []);
  assert.deepStrictEqual(chat.splitLinks(undefined), []);
  assert.deepStrictEqual(chat.splitLinks(42), []);
});

/* ---------------- 状态自报 ---------------- */

test('outgoing state carries the two booleans and no from', () => {
  // 与聊天共用一条通道。字段名与服务端读的一致，不带 from。
  // Shares the channel with chat. Field names match what the server reads, with no from.
  assert.deepStrictEqual(chat.outgoingState(true, false),
    { kind: 'state', audio_muted: true, video_muted: false });
});

test('outgoing state coerces truthiness to real booleans', () => {
  // 服务端对类型不对的帧直接丢弃，所以这里必须是布尔而不是 undefined 或任意真值。
  // The server drops a frame with wrong types, so these must be booleans rather than undefined
  // or arbitrary truthy values.
  const framed = chat.outgoingState(undefined, 'yes');
  assert.strictEqual(framed.audio_muted, false);
  assert.strictEqual(framed.video_muted, true);
});

test('a well-formed state report is accepted', () => {
  const got = chat.parseState(JSON.stringify({
    kind: 'state', from: 'bob', audio_muted: true, video_muted: false,
  }));
  assert.deepStrictEqual(got, { from: 'bob', audioMuted: true, videoMuted: false });
});

test('a state report with a non-boolean field is dropped', () => {
  // 服务端也会丢，但客户端不该依赖服务端一定拦得住（它也走同一条转发路径，版本可能不齐）。
  // The server drops it too, but the client must not rely on the server always catching it (it
  // goes through the same forwarding path and versions may differ).
  for (const framed of [
    JSON.stringify({ kind: 'state', from: 'a', audio_muted: 1, video_muted: false }),
    JSON.stringify({ kind: 'state', from: 'a', audio_muted: true }),
    JSON.stringify({ kind: 'state', from: 'a', audio_muted: true, video_muted: 'no' }),
    JSON.stringify({ kind: 'state', audio_muted: true, video_muted: false }),
    JSON.stringify({ kind: 'state', from: '', audio_muted: true, video_muted: false }),
  ]) {
    assert.strictEqual(chat.parseState(framed), null, 'must be dropped: ' + framed);
  }
});

test('frames are classified by kind, never by content', () => {
  // 一条通道两种载荷，分流按 kind。靠「有没有 text 字段」猜会在将来加第三种载荷时悄悄
  // 走错分支。
  // One channel, two payloads, branched by kind. Guessing from "has a text field" would
  // silently take the wrong branch once a third payload is added.
  assert.strictEqual(chat.frameKind(JSON.stringify({ kind: 'chat', from: 'a', text: 'x' })), 'chat');
  assert.strictEqual(chat.frameKind(JSON.stringify({ kind: 'state', from: 'a',
    audio_muted: true, video_muted: false })), 'state');
  assert.strictEqual(chat.frameKind(JSON.stringify({ kind: 'other' })), null);
  assert.strictEqual(chat.frameKind('not json'), null);
  assert.strictEqual(chat.frameKind(''), null);
  assert.strictEqual(chat.frameKind(null), null);
});

/* ---------------- 转移的纯粹性 ---------------- */

test('the transitions never mutate their input', () => {
  // 状态是渲染层持有的对象；原地改会让「上一次的状态」在断言里消失。
  // The state object is held by the renderer; mutating it would erase the previous state from
  // any assertion.
  const s = chat.initialState();
  const snapshot = JSON.stringify(s);
  chat.receive(s);
  chat.selectTab(s, 'chat');
  chat.selectTab(s, 'people');
  chat.setFocus(s, false);
  assert.strictEqual(JSON.stringify(s), snapshot);
});
