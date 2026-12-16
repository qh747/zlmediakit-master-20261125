/*
 * 谁在说话：从每个远端音频流的 RMS 到一个「当前说话人」。纯函数，不碰 DOM、不碰
 * WebAudio、不碰 WebRTC。
 *
 * 为什么不能只用 RTP 扩展：webroom 转发没有上游 extmap 可供重编号，下行 `onBeforeEncryptRtp`
 * 按 RFC 8285 把整个扩展区清成填充，`audio-level` 跟着一起没了，
 * `getSynchronizationSources().audioLevel` 因此恒为 undefined 或 0。所以每个远端音频流
 * 挂一个 `AnalyserNode` 自己算 RMS。
 *
 * 为什么不把两个时钟揉进一个 if：响应快慢是两件事。「小窗 200ms 内亮」要的是别迟钝，
 * 「大窗持续 1 秒才抢占」要的是别抖，方向相反。写在一起会互相抵消，所以分成
 * `speaking`（每格描边，快）与 `highlight`（主舞台，慢且有锁定）两个输出。
 *
 * Who is talking: from each remote audio stream's RMS to a "current speaker". Pure: no
 * DOM, no WebAudio, no WebRTC.
 *
 * The RTP extension cannot be used: the webroom has no upstream extmap to renumber from,
 * so downlink onBeforeEncryptRtp clears the whole extension area to padding per RFC 8285,
 * taking audio-level with it, and getSynchronizationSources().audioLevel carries no real
 * value — it is always undefined or 0. Each remote audio stream therefore gets
 * an AnalyserNode of its own and computes RMS.
 *
 * The two clocks are separate because fast response and stability point opposite ways:
 * "a small tile lights within 200ms" wants no lag, "the large tile only takes over after about
 * a second" wants no jitter. Written as one expression they cancel out, so the output is split
 * into speaking (each tile's outline, fast) and highlight (the stage, slow and locked).
 */
(function (root, factory) {
  'use strict';
  var api = factory();
  if (typeof module === 'object' && module.exports) {
    module.exports = api;
  } else {
    root.WebRoomSpeech = api;
  }
})(typeof self !== 'undefined' ? self : this, function () {
  'use strict';

  /*
   * 阈值取 RMS 而不是 dBFS。同一个音量在不同设备上的 RMS 绝对值差别很大，所以这里用
   * 「开」与「关」两个阈值留出滞回带：越过上线才算开始说话，跌破下线才算说完，中间
   * 那段保持原状。单一阈值会在临界点反复翻转，描边一秒闪十次。
   *
   * 0.02 / 0.01 是普通说话在 -30dB 与 -40dB 附近的经验值；本机实测在安静办公室下
   * 环境噪声约 0.003–0.008，正常说话 0.03–0.15。
   *
   * Thresholds are RMS rather than dBFS. The same volume differs widely across devices, so
   * there are two thresholds with a hysteresis band: crossing the upper one starts a speech,
   * dropping below the lower one ends it, and in between nothing changes. A single threshold
   * flips at the boundary and makes the outline blink ten times a second.
   *
   * 0.02 / 0.01 are the usual -30dB / -40dB regions for ordinary speech; measured locally,
   * ambient noise in a quiet office is about 0.003–0.008 and normal speech 0.03–0.15.
   */
  var ON_THRESHOLD = 0.02;
  var OFF_THRESHOLD = 0.01;

  /*
   * 说完之后要静多久才熄。单个分析帧里人说话必然有零交叉，用帧级判定会让每个音节
   * 之间都熄一次；400ms 覆盖常见字间停顿。
   *
   * How long silence must last before it counts as finished. Within one analysis frame speech
   * always crosses zero, so a frame-level decision would go dark between every syllable; 400ms
   * covers the usual gap between words.
   */
  var SILENCE_TIMEOUT_MS = 400;

  /*
   * 主舞台抢占：新人必须持续说话这么久才抢。1 秒大约是一个短句，能滤掉咳嗽、键盘与
   * 「嗯」这类插入音——否则主舞台会在两个人之间跳来跳去。
   *
   * Stage takeover: a newcomer must speak this long to take it. A second is about one short
   * sentence, which filters out coughs, keystrokes and "uh-huh"; without it the stage bounces
   * between two people mid-conversation.
   */
  var CLAIM_HOLD_MS = 1000;

  /*
   * 抢占后的冷静期。两个人交替说话时，锁定能防止每句话都换一次主舞台——换的代价是
   * 观众的注意力，比「高亮稍旧」贵得多。
   *
   * A cooldown after a takeover. When two people alternate, the lock prevents a swap per
   * sentence — the cost is the viewer's attention, far dearer than a slightly stale highlight.
   */
  var CLAIM_LOCKOUT_MS = 2000;

  function initial() {
    return { voices: {}, highlight: null, claimedAt: -Infinity };
  }

  /*
   * 一次采样。levels 是 [{id, rms}]，只包含**应当参与**的人：静音者与本人由调用方剔除。
   * 状态机自己也检查 muted，因为「静音的参会者不参与说话高亮」是票面要求，不该只靠
   * 调用点的自觉。
   *
   * One sample. levels is [{id, rms}] and contains only those who should take part: muted
   * participants and yourself are filtered by the caller. The machine checks muted itself too,
   * because "a muted participant takes no part in the highlight" is a ticket requirement and
   * must not rest on the call site remembering.
   */
  function update(state, levels, now) {
    var voices = {};

    (levels || []).forEach(function (level) {
      if (!level || level.id == null) return;
      /* 静音者直接不进入本帧：ta 的 RMS 也许是环境噪声，也许是设备还在送旧数据，
         两种都不该点亮描边。
         A muted participant is absent from this frame: their RMS may be room noise, or the
         device may still be sending stale data, and neither should light the outline. */
      if (level.muted) return;

      var id = String(level.id);
      var previous = state.voices[id] || null;
      var rms = typeof level.rms === 'number' && isFinite(level.rms) ? level.rms : 0;

      voices[id] = stepVoice(previous, rms, now);
    });

    /* 这一帧没出现的人直接消失：调用方只在人还在、还在推流时传他，所以缺席就是走了。
       不保留旧状态，否则走了的人会永远占着主舞台。
       Anyone absent from this frame is gone: the caller only passes people who are still
       there and still publishing, so absence means departure. Keeping stale state would leave
       a departed person holding the stage forever. */
    var highlight = stepHighlight(state.highlight, state.claimedAt, voices, now);
    return { voices: voices, highlight: highlight.id, claimedAt: highlight.claimedAt };
  }

  /*
   * 一个人的滞回。
   *
   * - 越过上线：立刻 speaking（小窗 200ms 内响应靠的就是这个「立刻」），并记下 loudSince
   *   供主舞台判断「持续了多久」。
   * - 跌破下线：开始计时，静默满 SILENCE_TIMEOUT_MS 才熄。
   * - 落在滞回带内：什么也不改。
   *
   * One person's hysteresis.
   *
   * - Above the upper threshold: speaking at once (this "at once" is what gives the small tile
   *   its sub-200ms response), and loudSince is recorded so the stage can judge duration.
   * - Below the lower threshold: start the clock and go dark only after SILENCE_TIMEOUT_MS of
   *   silence.
   * - Inside the band: change nothing.
   */
  function stepVoice(previous, rms, now) {
    var speaking = previous ? previous.speaking : false;
    var loudSince = previous ? previous.loudSince : null;
    var quietSince = previous ? previous.quietSince : null;

    if (rms >= ON_THRESHOLD) {
      speaking = true;
      if (loudSince == null) loudSince = now;
      quietSince = null;
    } else if (rms < OFF_THRESHOLD) {
      /* 只有首次跌破下线才记时刻，之后不刷新：静默时长要累积，每次刷新就永远到不了超时。 */
      /* Record the moment only on the first drop below the lower threshold and never refresh
         it: the silence must accumulate, and refreshing would never reach the timeout. */
      if (quietSince == null) quietSince = now;
    }

    /* 超时判定放在两个分支之外。放进「跌破下线」那个分支里会漏掉滞回带：声音渐弱到
       0.01–0.02 之间停住的人会永远保持说话，这是很容易写出来的那种洞。
       The timeout check sits outside both branches. Inside the below-threshold branch it
       would miss the hysteresis band: someone whose voice fades to 0.01–0.02 and stays there
       would remain speaking forever — exactly the kind of hole that is easy to write. */
    if (speaking && quietSince != null && now - quietSince >= SILENCE_TIMEOUT_MS) {
      speaking = false;
      loudSince = null;
    }

    return { speaking: speaking, loudSince: loudSince, quietSince: quietSince };
  }

  /*
   * 主舞台的高亮选取。
   *
   * 规则按优先级：
   * 1. 当前高亮者还在说话 → 保持，不做任何切换。
   * 2. 冷静期内且当前高亮者仍有人 → 不换。这是「抢占后 2 秒内不再切换」。
   * 3. 有候选人已持续说话满 CLAIM_HOLD_MS → 换给他，并记下抢占时刻。
   * 4. 都不满足 → 保持原样（可能是 null，也可能是一个刚停下的人，等他静默超时）。
   *
   * 第 4 条容易写错成「没人说话就清空」：那会让主舞台在每句话之间闪回网格。
   *
   * Choosing the stage highlight, in priority order:
   * 1. The current holder is still speaking -> keep, no switch at all.
   * 2. Inside the cooldown and the current holder is still present -> no switch. This is the
   *    "no change within 2 seconds of a takeover" rule.
   * 3. Some candidate has been speaking for CLAIM_HOLD_MS -> take it and record the moment.
   * 4. Otherwise -> leave it as is (possibly null, possibly someone who just stopped and is
   *    still inside the silence timeout).
   *
   * Rule 4 is the easy one to get wrong as "clear when nobody speaks": that would make the
   * stage flash back to the grid between every sentence.
   */
  function stepHighlight(current, claimedAt, voices, now) {
    var holder = current && voices[current] ? voices[current] : null;

    if (holder && holder.speaking) {
      return { id: current, claimedAt: claimedAt };
    }

    /* 冷静期内不换，但只在当前高亮者仍在房间里时。人走了就没有「保持」可谈，
       让新人立刻能拿走主舞台，否则冷静期会把人钉在一个空位上空转两秒。
       The cooldown blocks a swap only while the current holder is still in the room. If they
       left there is nothing to keep, and a newcomer must be able to take the stage at once
       rather than the cooldown spinning on an empty slot for two seconds. */
    if (current && voices[current] && now - claimedAt < CLAIM_LOCKOUT_MS) {
      return { id: current, claimedAt: claimedAt };
    }

    var challenger = null;
    Object.keys(voices).forEach(function (id) {
      var voice = voices[id];
      if (!voice.speaking) return;
      if (voice.loudSince == null) return;
      if (now - voice.loudSince < CLAIM_HOLD_MS) return;
      /* 同时有多个够格的，取最早开始说话的那个：先开口的人更可能是对话的主角，
         也比较稳定（不会因为遍历顺序变化而跳）。
         With several qualifying at once, take the one who started earliest: the person who
         spoke first is more likely the one holding the conversation, and it is stable (no jump
         from iteration order). */
      if (challenger == null || voice.loudSince < voices[challenger].loudSince) {
        challenger = id;
      }
    });

    if (challenger != null) {
      return { id: challenger, claimedAt: now };
    }

    return { id: current, claimedAt: claimedAt };
  }

  /* 谁该有描边。speaking 为真的每个人，而**只有一个**该上主舞台时由 highlight 表达。
     两个投影分开，因为它们更新的快慢不同，合成一个会让渲染层无法分别处理。
     Who gets an outline: everyone whose speaking is true. The single stage highlight is
     expressed by highlight. The two projections stay apart because they move at different
     speeds; merging them would leave the renderer unable to treat them separately. */
  function speakingIDs(state) {
    var out = [];
    Object.keys(state.voices).forEach(function (id) {
      if (state.voices[id].speaking) out.push(id);
    });
    return out;
  }

  return {
    ON_THRESHOLD: ON_THRESHOLD,
    OFF_THRESHOLD: OFF_THRESHOLD,
    SILENCE_TIMEOUT_MS: SILENCE_TIMEOUT_MS,
    CLAIM_HOLD_MS: CLAIM_HOLD_MS,
    CLAIM_LOCKOUT_MS: CLAIM_LOCKOUT_MS,
    initial: initial,
    update: update,
    speakingIDs: speakingIDs,
  };
});
