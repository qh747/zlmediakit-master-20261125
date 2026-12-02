#!/usr/bin/env node
/*
 * 设备回落决策与连接质量判定的单测。
 *
 *     node tests/js/devices.test.js
 *
 * Unit tests for the device fallback decision and connection-quality judgement.
 *
 *     node tests/js/devices.test.js
 */
'use strict';

const test = require('node:test');
const assert = require('node:assert');

const devices = require('../../www/webrtc_sfu/js/devices.js');
const quality = require('../../www/webrtc_sfu/js/quality.js');

/* ---------------- 设备回落 ---------------- */

function audio(deviceId, label) {
  return { kind: 'audioinput', deviceId: deviceId, label: label || ('mic ' + deviceId) };
}

function video(deviceId) {
  return { kind: 'videoinput', deviceId: deviceId, label: 'cam ' + deviceId };
}

test('a remembered device that is still present is kept', () => {
  // 常态：记住的还在，就用它，不提示。
  // The routine case: the remembered one is still here, so use it with no notice.
  const result = devices.resolve('mic-b', [audio('mic-a'), audio('mic-b')]);
  assert.strictEqual(result.deviceId, 'mic-b');
  assert.strictEqual(result.state, 'kept');
  assert.strictEqual(devices.needsNotice(result), false);
  assert.strictEqual(devices.noticeFor(result, '麦克风'), '');
});

test('with nothing remembered the system default is used silently', () => {
  // 没记住过：用默认，这不是回落，不该提示。把常态也提示一次就是噪音。
  // Nothing remembered: use the default. This is not a fallback and must not be announced;
  // announcing the routine case every time is noise.
  const result = devices.resolve(null, [audio('mic-a')]);
  assert.strictEqual(result.deviceId, null);
  assert.strictEqual(result.state, 'default');
  assert.strictEqual(devices.needsNotice(result), false);
});

test('a remembered device that is gone falls back and says so', () => {
  // 票面：设备被拔掉时自动回落到系统默认并给出可见提示。
  // Ticket: an unplugged device falls back to the system default with a visible notice.
  const result = devices.resolve('mic-b', [audio('mic-a')]);
  assert.strictEqual(result.deviceId, null);
  assert.strictEqual(result.state, 'fallenBack');
  assert.strictEqual(result.missing, 'mic-b');
  assert.strictEqual(devices.needsNotice(result), true);
  assert.strictEqual(devices.noticeFor(result, '麦克风'), '麦克风已断开，已切换到系统默认设备');
});

test('a fallback never guesses a replacement device', () => {
  // 记住的麦没了，但还有两颗别的：不挑其中一颗。选错麦克风意味着用户对着错误的设备
  // 说话且不知道，比「用系统默认」糟得多。
  // The remembered mic is gone with two others present: neither is picked. Choosing wrong means
  // the user talks into the wrong device without knowing, far worse than "the system default".
  const result = devices.resolve('mic-b', [audio('mic-a'), audio('mic-c')]);
  assert.strictEqual(result.deviceId, null, 'must not pick a substitute');
  assert.strictEqual(result.state, 'fallenBack');
});

test('no device of the kind at all is none, not a fallback', () => {
  // 一个都没有：放弃，并且与「回落」分开。提示的措辞不同，因为用户要做的动作不同。
  // None at all: give up, kept apart from a fallback. The wording differs because the action
  // the user must take differs.
  const result = devices.resolve('mic-b', []);
  assert.strictEqual(result.state, 'none');
  assert.strictEqual(result.deviceId, null);
  assert.strictEqual(devices.needsNotice(result), false,
    'none is not a fallback; it needs its own handling');
});

test('placeholder entries with an empty deviceId do not count as devices', () => {
  // 未授权时浏览器给出 deviceId 为空的占位条目。不过滤会让「列表非空」被误判成
  // 「设备还在」，于是回落到一个根本打不开的 id。
  // Before permission is granted browsers return placeholder entries with an empty deviceId.
  // Not filtering makes "the list is not empty" look like "the device is still here" and falls
  // back to an id that cannot be opened.
  const result = devices.resolve('mic-b', [
    { kind: 'audioinput', deviceId: '', label: '' },
    { kind: 'audioinput', deviceId: '', label: '' },
  ]);
  assert.strictEqual(result.state, 'none', 'placeholders are not devices');

  // 有真设备时，占位条目也不该干扰匹配。
  // With real devices present the placeholders must not interfere with matching either.
  const mixed = devices.resolve('mic-a', [audio(''), audio('mic-a')]);
  assert.strictEqual(mixed.state, 'kept');
});

test('an empty-string request is treated as no preference', () => {
  // 请求空串不是「记住了一个空设备」，而是「没有偏好」。两者混淆会走进 fallenBack 分支
  // 并凭空弹一条「设备已断开」。
  // An empty request is no preference, not "an empty device was remembered". Conflating them
  // enters the fallback branch and invents a "device disconnected" notice.
  const result = devices.resolve('', [audio('mic-a')]);
  assert.strictEqual(result.state, 'default');
  assert.strictEqual(devices.needsNotice(result), false);
});

test('kind filtering keeps only the requested kind', () => {
  // 摄像头不该混进麦克风列表，否则「麦克风还在」可能由一颗摄像头满足。
  // A camera must not enter the microphone list, or "the microphone is still here" could be
  // satisfied by a camera.
  const listed = devices.ofKind([audio('mic-a'), video('cam-a'), audio(''), video('cam-b')], 'audioinput');
  assert.deepStrictEqual(listed.map((d) => d.deviceId), ['mic-a']);
});

test('switching a device uses an exact constraint, resolutions stay ideal', () => {
  // 用户指定了设备就用 exact：给到别的就是没执行指令。分辨率档位相反，语义是「尽力而为」。
  // A named device uses exact: delivering another is disobeying. A tier is the opposite, meaning
  // "best effort".
  const audioConstraints = devices.constraintsFor('audio', 'mic-b', null);
  assert.deepStrictEqual(audioConstraints, { deviceId: { exact: 'mic-b' } });

  const videoConstraints = devices.constraintsFor('video', 'cam-b',
    { width: 1280, height: 720 });
  assert.deepStrictEqual(videoConstraints.deviceId, { exact: 'cam-b' });
  assert.deepStrictEqual(videoConstraints.width, { ideal: 1280 });
  assert.deepStrictEqual(videoConstraints.height, { ideal: 720 });
});

test('no deviceId means a plain true constraint', () => {
  // 回落到系统默认时不能编一个 deviceId 出来。
  // Falling back to the system default must not invent a deviceId.
  assert.strictEqual(devices.constraintsFor('audio', null, null), true);
  const videoConstraints = devices.constraintsFor('video', null, { width: 854, height: 480 });
  assert.strictEqual(videoConstraints.deviceId, undefined);
});

/* ---------------- 连接质量 ---------------- */

test('a clean stream is good', () => {
  const level = quality.fromInbound({ type: 'inbound-rtp', kind: 'video', packetsReceived: 1000, packetsLost: 0 });
  assert.strictEqual(level, 'good');
  assert.strictEqual(quality.labelFor(level), '连接良好');
});

test('a stream with no report yet is unknown, not poor', () => {
  // 票面：质量点在流尚未到达时显示为未知而不是「差」。这是最容易写错的一条——把
  // 没有数据当成「有问题」会让刚入会时每个窗格都报错。
  // Ticket: the dot reads unknown rather than poor before the stream arrives. This is the
  // easiest rule to get wrong — treating "no data" as "a problem" reports an error on every
  // tile right after joining.
  assert.strictEqual(quality.fromInbound(null), 'unknown');
  assert.strictEqual(quality.fromInbound(undefined), 'unknown');
  assert.strictEqual(quality.labelFor('unknown'), '连接未知');
});

test('too few packets is unknown rather than a fluke ratio', () => {
  // 只有几个包时丢 1 个就是 50%，会把刚建立的连接判成差。
  // With a handful of packets, one loss is 50% and would rate a fresh connection poor.
  const level = quality.fromInbound({
    type: 'inbound-rtp', kind: 'video', packetsReceived: 4, packetsLost: 1,
  });
  assert.strictEqual(level, 'unknown', 'a handful of packets cannot decide anything');
});

test('the thresholds separate good, fair and poor', () => {
  // 1% 以下正常，5% 以上肉眼可见卡顿。
  // Under 1% is normal; above 5% is visible stutter.
  assert.strictEqual(quality.fromInbound({ packetsReceived: 1000, packetsLost: 5 }), 'good',
    '0.5% is good');
  assert.strictEqual(quality.fromInbound({ packetsReceived: 1000, packetsLost: 30 }), 'fair',
    '3% is fair');
  assert.strictEqual(quality.fromInbound({ packetsReceived: 1000, packetsLost: 100 }), 'poor',
    '9% is poor');
});

test('a negative packetsLost is clamped rather than producing a negative ratio', () => {
  // 重复包会让 packetsLost 变负。比率变负会一路「好」，掩盖真实问题。
  // Duplicates make packetsLost negative. A negative ratio would read "good" all the way and
  // hide a real problem.
  const level = quality.fromInbound({ packetsReceived: 1000, packetsLost: -50 });
  assert.strictEqual(level, 'good');
});

test('non-numeric stats do not silently become poor', () => {
  // getStats() 的字段在某些实现里是字符串，参与算术得 NaN，而 NaN 比较全为假，质量会
  // 静默落到最差档。
  // Some implementations expose stats as strings; arithmetic yields NaN, every comparison with
  // NaN is false, and the quality silently lands on the worst level.
  assert.strictEqual(quality.fromInbound({ packetsReceived: '1000', packetsLost: '0' }), 'unknown');
  assert.strictEqual(quality.fromInbound({ packetsReceived: NaN, packetsLost: 0 }), 'unknown');
});

test('the inbound report is picked by mid, not by order', () => {
  // 顺序随 Layout 变，mid 是稳定的。按顺序挑会在座位重排后读错人。
  // Order follows the Layout; mid is stable. Picking by order reads the wrong person after a
  // re-layout.
  const reports = [
    { type: 'inbound-rtp', kind: 'audio', mid: 'a1', packetsReceived: 10 },
    { type: 'inbound-rtp', kind: 'video', mid: 'v2', packetsReceived: 999 },
    { type: 'inbound-rtp', kind: 'video', mid: 'v1', packetsReceived: 1 },
  ];
  const found = quality.inboundFor(reports, 'v1');
  assert.strictEqual(found.mid, 'v1');
  assert.strictEqual(found.packetsReceived, 1);
});

test('a data channel report is never taken as a quality source', () => {
  // datachannel 的报告没有丢包可比，拿它会永远读不到数。
  // A data channel report has no loss to compare and would never yield a reading.
  const reports = [{ type: 'inbound-rtp', kind: 'data', mid: 'x' }];
  assert.strictEqual(quality.inboundFor(reports, 'x'), null);
});

test('a missing mid yields no report rather than the first one', () => {
  const reports = [{ type: 'inbound-rtp', kind: 'video', mid: 'v1', packetsReceived: 100 }];
  assert.strictEqual(quality.inboundFor(reports, null), null);
  assert.strictEqual(quality.inboundFor(reports, ''), null);
  assert.strictEqual(quality.inboundFor(reports, 'nope'), null);
});
