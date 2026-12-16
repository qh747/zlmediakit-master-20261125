#!/usr/bin/env node
/*
 * 自己这一路的质量判定单测：remote-inbound（webroom 经 RTCP RR 报回来的收包计数）→ 档位，
 * 以及从一次统计里挑出对应报告的匹配器。
 *
 *     node tests/js/quality.test.js
 *
 * Unit tests for the self stream's quality judgement: remote-inbound (the counters the webroom
 * reports back via RTCP RR) to a level, plus the matcher that picks the right report out of a
 * stats snapshot.
 *
 *     node tests/js/quality.test.js
 */
'use strict';

const test = require('node:test');
const assert = require('node:assert');

const quality = require('../../www/webroom/js/quality.js');

/* ---------------- 自己这一路的判档 ---------------- */

test('a null or missing report stays unknown', () => {
  // 没有报告是「未知」，不是「差」：流还没建立时红点一闪就是误报。
  // No report is "unknown", not "poor": a red dot flashing before the stream exists is a false alarm.
  assert.strictEqual(quality.fromRemoteInbound(null), 'unknown');
  assert.strictEqual(quality.fromRemoteInbound(undefined), 'unknown');
});

test('loss thresholds mirror the inbound ones', () => {
  // 与 fromInbound 同一套阈值（<1% good，1%~5% fair，≥5% poor）：同一张名单里两列用
  // 不同标准，用户会拿自己的绿格去质疑别人的红格。
  // The same thresholds as fromInbound (<1% good, 1%~5% fair, >=5% poor): two standards in
  // one list would have users doubting someone else's red bars against their own green one.
  assert.strictEqual(quality.fromRemoteInbound({ packetsReceived: 1000, packetsLost: 5 }), 'good');
  assert.strictEqual(quality.fromRemoteInbound({ packetsReceived: 1000, packetsLost: 30 }), 'fair');
  assert.strictEqual(quality.fromRemoteInbound({ packetsReceived: 1000, packetsLost: 60 }), 'poor');
});

test('too few packets stay unknown rather than flaring red', () => {
  // 刚建连只有几个包，丢 1 个就是 50%：不足最低样本数就不下结论。
  // A just-established connection has a handful of packets where one loss is 50%: below the
  // minimum sample size, no verdict.
  assert.strictEqual(quality.fromRemoteInbound({ packetsReceived: 10, packetsLost: 0 }), 'unknown');
});

test('a negative remote loss counter is clamped to zero', () => {
  // RTCP 的统计修正可以让 packetsLost 为负，按 0 处理而不是让比率变负。
  // RTCP corrections can make packetsLost negative; clamp to 0 rather than a negative ratio.
  assert.strictEqual(quality.fromRemoteInbound({ packetsReceived: 1000, packetsLost: -50 }), 'good');
});

test('string or NaN counters stay unknown', () => {
  // 部分实现给的是字符串；字符串参与算术得 NaN 且不报错，静默变成差比未知更糟。
  // Some implementations expose strings; a string in arithmetic yields a silent NaN, and a
  // silent "poor" is worse than "unknown".
  assert.strictEqual(quality.fromRemoteInbound({ packetsReceived: '1000', packetsLost: '0' }), 'unknown');
  assert.strictEqual(quality.fromRemoteInbound({ packetsReceived: NaN, packetsLost: 0 }), 'unknown');
});

/* ---------------- 从统计快照里挑报告 ---------------- */

function snapshot() {
  // 一次 getStats 的缩微样本：两路出站（自己上下行），对应一路 remote-inbound，
  // 再放两个干扰项——别人的入站报告与 data channel 的报告。
  // A miniature stats snapshot: two outbound streams, the matching remote-inbound, and two
  // decoys — someone else's inbound report and a data channel report.
  return [
    { type: 'outbound-rtp', id: 'OB2', kind: 'audio', mid: '1', packetsSent: 500 },
    { type: 'outbound-rtp', id: 'OB1', kind: 'video', mid: '0', packetsSent: 900 },
    { type: 'remote-inbound-rtp', id: 'RI1', localId: 'OB1', kind: 'video', packetsReceived: 890, packetsLost: 4 },
    { type: 'remote-inbound-rtp', id: 'RI2', localId: 'OB2', kind: 'audio', packetsReceived: 500, packetsLost: 0 },
    { type: 'inbound-rtp', kind: 'video', mid: '0', packetsReceived: 12, packetsLost: 0 },
    { type: 'remote-inbound-rtp', localId: 'OBX', kind: 'data', packetsReceived: 9, packetsLost: 0 },
  ];
}

test('the remote-inbound is matched through the outbound report with that mid', () => {
  // 主路径：上行 mid → outbound-rtp.id → remote-inbound.localId。顺序无关，mid 稳定。
  // The main path: uplink mid -> outbound-rtp.id -> remote-inbound.localId. Order-agnostic,
  // mid-stable.
  const found = quality.remoteInboundFor(snapshot(), '0');
  assert.strictEqual(found.id, 'RI1');
  const audioSide = quality.remoteInboundFor(snapshot(), '1');
  assert.strictEqual(audioSide.id, 'RI2');
});

test('a remote-inbound carrying the mid directly is the fallback', () => {
  // 兜底：个别实现不填 localId，但给 remote-inbound 直接标了 mid。
  // Fallback: some implementations leave localId empty but stamp the remote-inbound with
  // the mid itself.
  const reports = [
    { type: 'remote-inbound-rtp', kind: 'video', mid: '0', packetsReceived: 900, packetsLost: 30 },
  ];
  assert.strictEqual(quality.remoteInboundFor(reports, '0').packetsReceived, 900);
});

test('a wrong mid, a data report or an empty snapshot finds nothing', () => {
  // 找不到就回 null：调用方把 null 判成 unknown，不猜。
  // Nothing found returns null: the caller reads null as unknown, no guessing.
  assert.strictEqual(quality.remoteInboundFor(snapshot(), '9'), null);
  assert.strictEqual(quality.remoteInboundFor(snapshot(), null), null);
  assert.strictEqual(quality.remoteInboundFor(null, '0'), null);
  assert.strictEqual(quality.remoteInboundFor([], '0'), null);
});

test('the picked report grades through fromRemoteInbound end to end', () => {
  // 接缝断言：匹配器挑出的报告喂给判档器，整条链路给得出档位。
  // Seam assertion: the matcher's pick fed to the grader yields a level, the whole path.
  const report = quality.remoteInboundFor(snapshot(), '0');
  assert.strictEqual(quality.fromRemoteInbound(report), 'good');
});

/* ---------------- sender 域挑选（票 07） ---------------- */

function senderSnapshot(localID) {
  // sender.getStats() 的缩微样本：域内只有这一个 sender 的 outbound 与它的
  // remote-inbound，外加干扰项（candidate-pair 与一份 data 报告）。
  // A miniature sender.getStats() snapshot: just this sender's outbound and its
  // remote-inbound, plus decoys (a candidate pair and a data report).
  return [
    { type: 'outbound-rtp', id: localID, kind: 'video', packetsSent: 900 },
    { type: 'remote-inbound-rtp', localId: localID, kind: 'video', packetsReceived: 890, packetsLost: 4 },
    { type: 'candidate-pair', state: 'succeeded' },
    { type: 'remote-inbound-rtp', localId: 'other', kind: 'data', packetsReceived: 9, packetsLost: 0 },
  ];
}

test('the sender-scoped set finds its remote-inbound through localId', () => {
  // 主路径：sender 域报告集小而封闭，经 outbound 的 localId 直连，data 报告不该被选中。
  // The main path: a sender-scoped set is small and closed, linked straight through the
  // outbound's localId; the data report must not be the pick.
  const found = quality.remoteInboundOfSender(senderSnapshot('OB1'));
  assert.strictEqual(found.packetsReceived, 890);
});

test('a scoped set without localId still yields its one remote-inbound', () => {
  // 兜底：个别实现不填 localId——sender 域内唯一的 remote-inbound 就属于这个 sender，
  // 没有连线也知道。
  // Fallback: some implementations leave localId empty — the one remote-inbound in a
  // sender-scoped set belongs to this sender, link or no link.
  const reports = [
    { type: 'outbound-rtp', id: 'OB2', kind: 'audio' },
    { type: 'remote-inbound-rtp', kind: 'audio', packetsReceived: 500, packetsLost: 0 },
  ];
  assert.strictEqual(quality.remoteInboundOfSender(reports).packetsReceived, 500);
});

test('an empty scoped set finds nothing', () => {
  // 找不到回 null：调用方把 null 判成 unknown，不猜。
  // Nothing found returns null: the caller grades null as unknown, no guessing.
  assert.strictEqual(quality.remoteInboundOfSender([]), null);
  assert.strictEqual(quality.remoteInboundOfSender(null), null);
});

test('the sender-scoped pick grades end to end', () => {
  // 接缝断言：域内挑选喂给判档器，整条链路给得出档位。
  // Seam assertion: the scoped pick fed to the grader yields a level, the whole path.
  const report = quality.remoteInboundOfSender(senderSnapshot('OB3'));
  assert.strictEqual(quality.fromRemoteInbound(report), 'good');
});

/* ---------------- fractionLost 兜底（票 07 实测追加） ---------------- */

test('a report without cumulative counters grades by the fraction field', () => {
  // 实测：Chromium 的 remote-inbound 不带 packetsReceived，只带 RR 报文块本来就有的
  // fractionLost（0..1）。累计字段缺失时判档器必须退到这个比例，阈值同一套。
  // Measured: Chromium's remote-inbound carries no packetsReceived, only the
  // fractionLost the RR block always had (0..1). When the cumulative counters are
  // absent the grader must fall back to that ratio, same thresholds.
  assert.strictEqual(quality.fromRemoteInbound({ fractionLost: 0 }), 'good');
  assert.strictEqual(quality.fromRemoteInbound({ fractionLost: 0.003 }), 'good');
  assert.strictEqual(quality.fromRemoteInbound({ fractionLost: 0.03 }), 'fair');
  assert.strictEqual(quality.fromRemoteInbound({ fractionLost: 0.08 }), 'poor');
});

test('a fraction-only report with no usable fraction stays unknown', () => {
  // 比例字段也缺（旧引擎/未收到 RR）——还是「未知」而不是「差」。
  // No usable fraction either (an old engine, or no RR yet) — still "unknown",
  // not "poor".
  assert.strictEqual(quality.fromRemoteInbound({ packetsLost: 0 }), 'unknown');
  assert.strictEqual(quality.fromRemoteInbound({ fractionLost: '0' }), 'unknown');
  assert.strictEqual(quality.fromRemoteInbound({ fractionLost: NaN }), 'unknown');
});

test('cumulative counters keep precedence over the fraction', () => {
  // inbound 路径（远端窗格）永远有累计字段，行为不得因兜底改变：有累计按累计。
  // The inbound path (remote tiles) always has the cumulative counters, and the
  // fallback must not change it: cumulative wins when present.
  assert.strictEqual(
    quality.fromInbound({ packetsReceived: 1000, packetsLost: 5, fractionLost: 0.08 }),
    'good');
});

test('a missing packetsLost grades by the fraction or stays unknown', () => {
  // 只有收包计数而丢包计数缺失时，缺失本身不能当零丢包算——那会把「字段缺失」
  // 画成「连接良好」。退到 fractionLost 比例判档；比例也缺就「未知」。
  // With the received counter but no packetsLost, absence must not count as zero
  // loss — that would paint "field absent" as "good". Grade by the fractionLost
  // ratio; no usable ratio stays "unknown".
  assert.strictEqual(quality.fromRemoteInbound({ packetsReceived: 1000 }), 'unknown');
  assert.strictEqual(quality.fromRemoteInbound({ packetsReceived: 1000, fractionLost: 0.03 }), 'fair');
  assert.strictEqual(quality.fromRemoteInbound({ packetsReceived: 1000, fractionLost: 0.08 }), 'poor');
});

test('a negative packetsLost keeps clamping to zero beside a fraction', () => {
  // 负值是真实观测（重复包导致的统计修正），维持按 0 处理；累计字段在就不退比例。
  // A negative is a real observation (a duplicate-packet correction), still clamped
  // to 0; cumulative counters present mean no fallback to the ratio.
  assert.strictEqual(
    quality.fromRemoteInbound({ packetsReceived: 1000, packetsLost: -50, fractionLost: 0.08 }),
    'good');
});
