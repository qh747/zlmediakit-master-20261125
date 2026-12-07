#!/usr/bin/env node
/*
 * 说话检测状态机的单测。不需要浏览器、不需要音频设备：
 *
 *     node tests/js/speech.test.js
 *
 * Unit tests for the speech-detection state machine. No browser, no audio device:
 *
 *     node tests/js/speech.test.js
 */
'use strict';

const test = require('node:test');
const assert = require('node:assert');

const speech = require('../../www/webrtc_sfu/js/speech.js');

/* 一个足够响、足够久的声音。测试只关心状态，不关心真实采样率。
   A loud enough, long enough voice. The tests only care about state, not a real sample rate. */
function loud(at) {
  return [{ id: 'a', rms: 0.5, muted: false }];
}

function quiet(at) {
  return [{ id: 'a', rms: 0, muted: false }];
}

/* 逐帧喂一串采样，返回最后的状态。帧间距固定 100ms，模拟 10Hz 的分析频率。
   Feeds a series of samples frame by frame and returns the final state. Frames are 100ms
   apart, standing in for a 10Hz analysis rate. */
function run(state, samples, startAt) {
  let now = startAt == null ? 0 : startAt;
  let current = state;
  for (const sample of samples) {
    current = speech.update(current, typeof sample === 'function' ? sample(now) : sample, now);
    now += 100;
  }
  return { state: current, now };
}

/* ---------------- 滞回 ---------------- */

test('a voice turns speaking on at the first loud frame', () => {
  // 小窗 200ms 内响应就靠这个「立刻」：越过上线立刻为真，不等任何持续时长。
  // The sub-200ms tile response rests on this "at once": above the upper threshold is true
  // immediately, with no hold time.
  const s = speech.update(speech.initial(), [{ id: 'a', rms: 0.5, muted: false }], 0);
  assert.strictEqual(s.voices.a.speaking, true);
  assert.deepStrictEqual(speech.speakingIDs(s), ['a']);
});

test('noise below the lower threshold never turns speaking on', () => {
  // 环境噪声不该点亮描边。0.005 是实测的安静办公室底噪量级。
  // Ambient noise must not light the outline. 0.005 is the measured quiet-office floor.
  let s = speech.initial();
  for (let i = 0; i < 50; i++) {
    s = speech.update(s, [{ id: 'a', rms: 0.005, muted: false }], i * 100);
  }
  assert.strictEqual(s.voices.a.speaking, false);
  assert.deepStrictEqual(speech.speakingIDs(s), []);
});

test('staying inside the hysteresis band changes nothing', () => {
  // 带内（0.01–0.02）既不开始也不结束。单一阈值会在这里反复翻转。
  // Inside the band (0.01–0.02) nothing starts and nothing ends. A single threshold would flip
  // back and forth here.
  const on = speech.update(speech.initial(), [{ id: 'a', rms: 0.5, muted: false }], 0);
  assert.strictEqual(on.voices.a.speaking, true);

  // 从「说话」掉进带内：仍然说话，且不从头计时。
  // Dropping from speaking into the band stays speaking and does not restart the clock.
  const band = speech.update(on, [{ id: 'a', rms: 0.015, muted: false }], 100);
  assert.strictEqual(band.voices.a.speaking, true, 'the band must not end speech');
  assert.strictEqual(band.voices.a.quietSince, null, 'the band must not start the clock');

  // 从「安静」升进带内：仍然安静。
  // Rising from quiet into the band stays quiet.
  let quietState = speech.initial();
  for (let i = 0; i < 10; i++) {
    quietState = speech.update(quietState, [{ id: 'a', rms: 0, muted: false }], i * 100);
  }
  const stillQuiet = speech.update(quietState, [{ id: 'a', rms: 0.015, muted: false }], 2000);
  assert.strictEqual(stillQuiet.voices.a.speaking, false, 'the band must not start speech');
});

/* ---------------- 静默超时 ---------------- */

test('silence ends speech only after the timeout', () => {
  // 说完之后要静够 SILENCE_TIMEOUT_MS 才熄，否则每个音节之间都熄一次。
  // Speech ends only after SILENCE_TIMEOUT_MS of quiet, or it would go dark between syllables.
  const on = speech.update(speech.initial(), [{ id: 'a', rms: 0.5, muted: false }], 0);
  assert.strictEqual(on.voices.a.speaking, true);

  // 静默计时刚开始：还在说话。
  // The silence clock has just started: still speaking.
  const justQuiet = speech.update(on, [{ id: 'a', rms: 0, muted: false }], 100);
  assert.strictEqual(justQuiet.voices.a.speaking, true);

  // 差一点点到超时：仍在说话。
  // Just short of the timeout: still speaking.
  const almost = speech.update(justQuiet, [{ id: 'a', rms: 0, muted: false }],
    100 + speech.SILENCE_TIMEOUT_MS - 1);
  assert.strictEqual(almost.voices.a.speaking, true);

  // 到点了：熄。
  // At the timeout: dark.
  const off = speech.update(almost, [{ id: 'a', rms: 0, muted: false }],
    100 + speech.SILENCE_TIMEOUT_MS);
  assert.strictEqual(off.voices.a.speaking, false);
  assert.deepStrictEqual(speech.speakingIDs(off), []);
});

test('fading into the hysteresis band still times out', () => {
  // 这是实现里最容易漏的洞：超时判定只写在「跌破下线」的分支里，声音渐弱到带内停住的人
  // 会永远保持说话。这条断言就是为了拦住那个写法。
  // This is the hole most easily left in the implementation: with the timeout check only in the
  // below-threshold branch, a voice fading into the band and stopping there stays speaking
  // forever. This assertion exists to block that shape.
  const on = speech.update(speech.initial(), [{ id: 'a', rms: 0.5, muted: false }], 0);
  const band = speech.update(on, [{ id: 'a', rms: 0.015, muted: false }], 100);
  assert.strictEqual(band.voices.a.speaking, true, 'precondition: still speaking in the band');

  // 但带内不启动静默计时（带内本来就「保持原状」），所以先要有一个真正的静默帧来启动。
  // But the band does not start the silence clock (staying as-is is its definition), so a real
  // silent frame is needed first to start it.
  const started = speech.update(band, [{ id: 'a', rms: 0, muted: false }], 200);
  assert.strictEqual(started.voices.a.speaking, true);

  // 之后再回到带内并长时间停住，超时仍要生效。
  // Then back into the band and held there; the timeout must still fire.
  const held = speech.update(started, [{ id: 'a', rms: 0.015, muted: false }],
    200 + speech.SILENCE_TIMEOUT_MS);
  assert.strictEqual(held.voices.a.speaking, false,
    'a voice held inside the band must still time out');
});

/* ---------------- 静音与本人 ---------------- */

test('a muted participant is not speaking no matter how loud', () => {
  // 票面：静音的参会者不参与说话高亮。机器自己也检查，不只靠调用方。
  // Ticket: a muted participant takes no part in the highlight. The machine checks too, not
  // only the caller.
  const s = speech.update(speech.initial(), [{ id: 'a', rms: 0.9, muted: true }], 0);
  assert.strictEqual(s.voices.a, undefined, 'a muted participant must not appear at all');
  assert.deepStrictEqual(speech.speakingIDs(s), []);
});

test('a participant becoming muted stops being highlighted at once', () => {
  // 按下静音的那一刻就该熄，不该等静默超时。别人的静音按钮不该有 400ms 延迟。
  // Pressing mute must go dark at once, not after the silence timeout: someone else's mute
  // button must not lag 400ms.
  const on = speech.update(speech.initial(), [{ id: 'a', rms: 0.5, muted: false }], 0);
  assert.strictEqual(on.voices.a.speaking, true);

  const muted = speech.update(on, [{ id: 'a', rms: 0.5, muted: true }], 100);
  assert.strictEqual(muted.voices.a, undefined);
  assert.deepStrictEqual(speech.speakingIDs(muted), []);
});

test('the caller excludes yourself and a muted self never appears', () => {
  // 本人不参与高亮由调用方剔除（自己不该有描边）。机器对「不在列表里的人」没有意见，
  // 这条断言确认剔除之后就是没有。
  // Excluding yourself is the caller's job (your own tile gets no outline). The machine has no
  // opinion about people absent from the list; this asserts that excluding is enough.
  const s = speech.update(speech.initial(), [
    { id: 'b', rms: 0.5, muted: false },
  ], 0);
  assert.deepStrictEqual(speech.speakingIDs(s), ['b']);
});

/* ---------------- 主舞台抢占 ---------------- */

test('the stage does not take over before the hold time', () => {
  // 大窗要持续约 1 秒才抢占：咳嗽、键盘、一声「嗯」都不该抢走主舞台。
  // The stage must wait about a second: a cough, a keystroke and a single "uh-huh" must not
  // take it.
  let s = speech.initial();
  s = speech.update(s, [{ id: 'a', rms: 0.5, muted: false }], 0);
  assert.strictEqual(s.highlight, null, 'no takeover at the first loud frame');

  s = speech.update(s, [{ id: 'a', rms: 0.5, muted: false }], speech.CLAIM_HOLD_MS - 100);
  assert.strictEqual(s.highlight, null, 'no takeover just short of the hold');

  s = speech.update(s, [{ id: 'a', rms: 0.5, muted: false }], speech.CLAIM_HOLD_MS);
  assert.strictEqual(s.highlight, 'a', 'the stage is taken at the hold time');
});

test('the hold counts from the start of speech, not from the last frame', () => {
  // 持续说话的人在 HOLD 到点时就该抢到，不该每帧重置计时。
  // A continuous speaker must take the stage exactly at HOLD, not restart the clock each frame.
  let s = speech.initial();
  const frames = Math.ceil(speech.CLAIM_HOLD_MS / 100) + 2;
  for (let i = 0; i < frames; i++) {
    s = speech.update(s, [{ id: 'a', rms: 0.5, muted: false }], i * 100);
  }
  assert.strictEqual(s.highlight, 'a');
});

test('a holder who keeps talking is never displaced', () => {
  // 规则 1：当前高亮者还在说话就保持。这是「不抖」的核心。
  // Rule 1: a holder who is still speaking is kept. This is the core of "no jitter".
  let s = speech.initial();
  for (let i = 0; i < 20; i++) {
    s = speech.update(s, [{ id: 'a', rms: 0.5, muted: false }], i * 100);
  }
  assert.strictEqual(s.highlight, 'a');
  const claimedAt = s.claimedAt;

  // 另一个人也开始说，并且早就过了 hold：仍不换，因为原高亮者还在说。
  // Another person also speaks and is long past the hold: still no swap, because the holder is
  // still speaking.
  for (let i = 20; i < 40; i++) {
    s = speech.update(s, [
      { id: 'a', rms: 0.5, muted: false },
      { id: 'b', rms: 0.5, muted: false },
    ], i * 100);
  }
  assert.strictEqual(s.highlight, 'a', 'a talking holder must not be displaced');
  assert.strictEqual(s.claimedAt, claimedAt, 'claimedAt must not move without a takeover');
});

test('a takeover locks the stage for the lockout window', () => {
  // 票面：抢占后 2 秒内不再切换。两个人在交替说时，锁定防止每句话都换主舞台。
  // Ticket: no switch within 2 seconds after a takeover. When two people alternate, the lock
  // prevents a swap per sentence.
  let s = speech.initial();
  s = speech.update(s, [{ id: 'a', rms: 0.5, muted: false }], 0);
  s = speech.update(s, [{ id: 'a', rms: 0.5, muted: false }], speech.CLAIM_HOLD_MS);
  assert.strictEqual(s.highlight, 'a');
  const claimedAt = s.claimedAt;

  // a 停下（静默超时后熄灭），b 这段时间一直够格。
  // a stops (dark after the silence timeout) while b keeps qualifying.
  let now = speech.CLAIM_HOLD_MS;
  for (let i = 0; i < 10; i++) {
    now += 100;
    s = speech.update(s, [
      { id: 'a', rms: 0, muted: false },
      { id: 'b', rms: 0.5, muted: false },
    ], now);
  }
  // 仍在冷静期内：不换。
  // Still inside the lockout: no swap.
  assert.ok(now - claimedAt < speech.CLAIM_LOCKOUT_MS, 'precondition: inside the lockout');
  assert.strictEqual(s.highlight, 'a', 'no swap inside the lockout');

  // 推移到冷静期结束：换给 b。
  // Move past the lockout: the stage goes to b.
  s = speech.update(s, [
    { id: 'a', rms: 0, muted: false },
    { id: 'b', rms: 0.5, muted: false },
  ], claimedAt + speech.CLAIM_LOCKOUT_MS);
  assert.strictEqual(s.highlight, 'b', 'the swap happens once the lockout is over');
});

test('a departed holder does not block the stage', () => {
  // 人走了就没有「保持」可谈。冷静期不该在一个空位上空转两秒。
  // With the person gone there is nothing to keep. The lockout must not spin on an empty slot.
  let s = speech.initial();
  s = speech.update(s, [{ id: 'a', rms: 0.5, muted: false }], 0);
  s = speech.update(s, [{ id: 'a', rms: 0.5, muted: false }], speech.CLAIM_HOLD_MS);
  assert.strictEqual(s.highlight, 'a');

  // a 从列表里消失（距抢占只有 200ms，远在冷静期内），b 已经说够 hold。
  // a disappears from the list (200ms after the takeover, well inside the lockout) and b has
  // been speaking long enough.
  let now = speech.CLAIM_HOLD_MS;
  for (let i = 0; i < 12; i++) {
    now += 100;
    s = speech.update(s, [{ id: 'b', rms: 0.5, muted: false }], now);
  }
  assert.strictEqual(s.highlight, 'b',
    'a departed holder must not hold the stage through the lockout');
});

test('a brief noise burst never takes the stage', () => {
  // 抢占需要持续，不只响亮。这是「不抖」的另一半。
  // A takeover needs duration, not just volume: the other half of "no jitter".
  let s = speech.initial();
  s = speech.update(s, [{ id: 'a', rms: 0.5, muted: false }], 0);
  s = speech.update(s, [{ id: 'a', rms: 0, muted: false }], 100);
  s = speech.update(s, [{ id: 'a', rms: 0, muted: false }], 200);
  s = speech.update(s, [{ id: 'a', rms: 0, muted: false }], 900);
  assert.strictEqual(s.highlight, null, 'a burst shorter than the hold must not take the stage');
});

test('the earliest speaker wins when several qualify', () => {
  // 同时够格时取最早开口的那个，结果不随遍历顺序变。
  // With several qualifying at once, the earliest speaker wins, independent of iteration order.
  let s = speech.initial();
  s = speech.update(s, [
    { id: 'b', rms: 0.5, muted: false },
    { id: 'a', rms: 0.5, muted: false },
  ], 0);
  // a 在 b 之后才开口，所以 b 更早。
  // a starts after b, so b is earlier.
  let now = 0;
  for (let i = 0; i < 5; i++) {
    now += 100;
    s = speech.update(s, [
      { id: 'b', rms: 0.5, muted: false },
      { id: 'a', rms: 0, muted: false },
    ], now);
  }
  // 现在 a 重新开口（晚于 b），b 已够格。
  // Now a starts again (later than b) while b already qualifies.
  s = speech.update(s, [
    { id: 'b', rms: 0.5, muted: false },
    { id: 'a', rms: 0.5, muted: false },
  ], speech.CLAIM_HOLD_MS);
  assert.strictEqual(s.highlight, 'b', 'the earlier speaker takes the stage');
});

/* ---------------- 纯粹性 ---------------- */

test('the machine never mutates its input state', () => {
  const s = speech.initial();
  const snapshot = JSON.stringify(s);
  speech.update(s, [{ id: 'a', rms: 0.5, muted: false }], 0);
  assert.strictEqual(JSON.stringify(s), snapshot);
});

test('an absent participant vanishes instead of lingering', () => {
  // 这一帧没出现的人在下一帧就该消失，否则走了的人会永远占着主舞台。
  // Someone absent from this frame is gone in the next, or a departed person would hold the
  // stage forever.
  let s = speech.update(speech.initial(), [{ id: 'a', rms: 0.5, muted: false }], 0);
  assert.strictEqual(s.voices.a.speaking, true);

  s = speech.update(s, [], 100);
  assert.deepStrictEqual(Object.keys(s.voices), []);
  assert.strictEqual(s.highlight, null);
});

test('a malformed rms is treated as silence rather than NaN', () => {
  // NaN 参与比较一律为假，静默地让状态卡住。按 0 处理是唯一可预期的行为。
  // Every comparison with NaN is false, silently freezing the state. Treating it as 0 is the
  // only predictable behaviour.
  for (const rms of [undefined, null, NaN, Infinity, 'loud']) {
    const s = speech.update(speech.initial(), [{ id: 'a', rms: rms, muted: false }], 0);
    assert.strictEqual(s.voices.a.speaking, false, 'must be silence: ' + String(rms));
  }
});
