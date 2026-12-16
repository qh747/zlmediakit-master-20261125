/*
 * 连接质量：从 `getStats()` 的入站统计到一个「好/一般/差/未知」。纯函数。
 *
 * 三档而不是连续数值：用户看不懂丢包率的小数，但它能分辨「能看」和「卡住了」。判据
 * 必须是**入站**统计——出站反映的是我们发给别人好不好，与这个窗格画面是否流畅无关。
 * 这条论证只覆盖**远端窗格**；「自己」那一路没有自己的入站（见 fromLossReport），
 * 用 webroom 经 RTCP RR 报回来的收包计数判，方向相反但含义同向。
 *
 * Connection quality: from getStats() inbound counters to "good/fair/poor/unknown". Pure.
 *
 * Three levels rather than a continuous number: a packet-loss fraction means nothing to a user,
 * but they can tell "watchable" from "stuck". The input must be inbound stats — outbound
 * describes what we send others, which says nothing about whether this tile's picture is smooth.
 * That argument covers **remote tiles** only; the local row has no inbound of its own (see
 * fromLossReport) and is graded from the counters the webroom reports back via RTCP RR — the
 * direction is reversed, the meaning is the same.
 */
(function (root, factory) {
  'use strict';
  var api = factory();
  if (typeof module === 'object' && module.exports) {
    module.exports = api;
  } else {
    root.WebRoomQuality = api;
  }
})(typeof self !== 'undefined' ? self : this, function () {
  'use strict';

  /*
   * 判据是丢包率，不是码率。码率低有两个完全不同的原因：网络差（该报警），或画面本来就
   * 静止（摄像头对着白墙，编码器自然降到很低）。用码率判定会让静止画面永远显示「差」。
   *
   * 丢包率阈值：1% 以下正常（WebRTC 靠重传能完全掩盖），5% 以上肉眼可见卡顿。
   *
   * The test is packet loss, not bitrate. A low bitrate has two very different causes: a bad
   * network (worth warning about) or a still picture (a camera aimed at a blank wall, where the
   * encoder legitimately drops very low). Judging by bitrate would show "poor" forever on a
   * static scene.
   *
   * Loss thresholds: under 1% is normal (retransmission hides it completely), above 5% is
   * visible stutter.
   */
  var GOOD_MAX_LOSS = 0.01;
  var FAIR_MAX_LOSS = 0.05;

  /*
   * 一次统计里必须至少收到这么多包才敢下结论。太少时丢 1 个包就等于 50%，而连接刚建立
   * 时本来就只有几个包——那会把每一路的初始状态都判成「差」，红点一闪。
   *
   * Enough packets must have arrived before any conclusion. With very few, one lost packet is
   * 50%, and a just-established connection has only a handful — that would rate every stream
   * "poor" at startup and make the dot flash.
   */
  var MIN_PACKETS = 20;

  /*
   * 从一条报告算档位：入站与 remote-inbound 共用这**一个**实现，两个导出名只是同一把
   * 尺子的两个读法——远端窗格喂入站报告，自己喂 remote-inbound。方向由「喂哪份报告」
   * 决定，阈值永远不随方向分叉：同一张名单里两套标准会让用户拿自己的绿格质疑别人的
   * 红格。
   *
   * 判据主路径是累计字段（packetsReceived / packetsLost）；实测 Chromium 的
   * remote-inbound **不带** packetsReceived，只带 RR 报文块本来就有的 fractionLost
   * （0..1 比例）——累计字段缺失时退到这个比例，阈值同一套（它正是票 10 修可信的
   * 字段）。两条路都只答「丢了多少」。
   *
   * 'unknown' 的情形都必须与 'poor' 区分开：流没到、没报告、累计路上包太少
   * （MIN_PACKETS 门槛只守累计路——比例本身已是整段区间的观测，无需样本门槛）、
   * 两条路的字段都缺。「未知」是诚实的答案；把它显示成「差」会让用户以为对端有问题。
   *
   * Grades one report. Inbound and remote-inbound share this **one** implementation; the
   * two exported names are two readings of the same ruler — remote tiles feed an inbound
   * report, the local row feeds a remote-inbound one. The direction is decided by which
   * report is fed and never by divergent thresholds: two standards in one list would have
   * users doubting someone else's red bars against their own green one.
   *
   * The main test reads the cumulative counters (packetsReceived / packetsLost); measured,
   * Chromium's remote-inbound carries **no** packetsReceived, only the fractionLost the RR
   * block always had (a 0..1 ratio) — when the counters are absent the grader falls back to
   * that ratio with the same thresholds (the very field ticket 10 made trustworthy). Both
   * roads answer one question: how much is being lost.
   *
   * The 'unknown' situations all stay apart from 'poor': the stream has not arrived, no
   * report yet, too few packets on the cumulative road (the MIN_PACKETS gate guards that
   * road only — the ratio is already an observation over the whole interval and needs no
   * sample gate), or no usable field on either road. "Unknown" is the honest answer, and
   * showing it as "poor" would make the user believe the other side is broken.
   */
  function fromLossReport(report) {
    if (!report) return 'unknown';

    var received = num(report.packetsReceived);
    var lost = num(report.packetsLost);

    /* 收包计数与丢包计数要成对才算得出丢包率，缺任何一个都退到 fractionLost 比例判档；
       比例也缺时由 levelFromFraction 回「未知」。两条缺失走同一个出口，免得将来只改
       一处让「收到计数缺失」与「丢包计数缺失」静默判出不同档位。真正按 0 处理的只有
       负值（重复包导致的统计修正），免得比率变负。

       The received and lost counters form a pair; a loss ratio needs both, so either one
       missing falls back to the fractionLost ratio, and a missing ratio is answered
       "unknown" by levelFromFraction. Both absences leave through the same door, so a
       future edit to one cannot silently grade "received absent" and "lost absent"
       differently. The only case really clamped to 0 is a negative (a duplicate-packet
       correction), so the ratio never goes negative. */
    if (received === null || lost === null) return levelFromFraction(num(report.fractionLost));
    if (lost < 0) lost = 0;

    return levelFromLoss(received, lost);
  }

  /* 丢包率 → 档位。入站与 remote-inbound 共用一份判据：两处各写一份迟早漂移，
     而名单里「自己」与「别人」用不同标准会让用户拿自己的绿格质疑别人的红格。
     Loss ratio to a level. Shared by the inbound and the remote-inbound graders: two copies
     drift apart eventually, and one list graded by two standards invites users to doubt
     someone else's red bars against their own green one. */
  function levelFromLoss(received, lost) {
    var total = received + lost;
    if (total < MIN_PACKETS) return 'unknown';

    var loss = lost / total;
    if (loss < GOOD_MAX_LOSS) return 'good';
    if (loss < FAIR_MAX_LOSS) return 'fair';
    return 'poor';
  }

  /* fractionLost（RR 报文块的 8 位定点，浏览器翻成 0..1）→ 档位。累计字段缺失时的
   * 兜底；它本身已是比例，不设最少包数门槛。没有可用比例就诚实回 unknown。
   * fractionLost (the RR block's 8-bit fixed point, exposed by the browser as 0..1) to a
   * level. The fallback when the cumulative counters are absent; it is already a ratio, so
   * no minimum-packet gate. No usable ratio answers honestly: unknown.
   */
  function levelFromFraction(fraction) {
    if (fraction === null || fraction < 0) return 'unknown';
    if (fraction < GOOD_MAX_LOSS) return 'good';
    if (fraction < FAIR_MAX_LOSS) return 'fair';
    return 'poor';
  }

  /* 统计值必须是有限数字。getStats() 的字段在部分实现里是字符串，而字符串参与算术会
     得到 NaN 且不报错——NaN 比较一律为假，质量会静默变成 'poor'。
     Stat values must be finite numbers. Some implementations expose them as strings, and a
     string in arithmetic yields NaN without an error — every NaN comparison is false, so the
     quality would silently become 'poor'. */
  function num(value) {
    if (typeof value !== 'number' || !isFinite(value)) return null;
    return value;
  }

  /* 从一次 getStats() 的全部报告里挑出该窗格对应那一路的入站报告。
     不按 m-line 顺序猜，按 mid 精确匹配：顺序会随 Layout 变化，mid 是稳定的。
     Picks the inbound report for this tile out of a whole getStats() result. No guessing by
     m-line order; mid is matched exactly, because the order follows the Layout while the mid is
     stable. */
  function inboundFor(reports, mid) {
    if (!reports || !mid) return null;
    var found = null;
    reports.forEach(function (report) {
      if (!report) return;
      if (report.type !== 'inbound-rtp') return;
      /* 只认音频与视频；data channel 的报告没有丢包可比。 */
      /* Only audio and video; a data channel report has no loss to compare. */
      if (report.kind !== 'audio' && report.kind !== 'video') return;
      if (report.mid !== mid) return;
      found = report;
    });
    return found;
  }

  /*
   * 从一次 getStats() 的全部报告里挑出**自己上行**对应的 remote-inbound 报告。
   *
   * 主路径经两跳：上行 mid → outbound-rtp.id → remote-inbound.localId。兜底直接按
   * remote-inbound 自带的 mid 匹配——个别实现不填 localId 但标了 mid。两条都只认音频与
   * 视频。找不到回 null，调用方判成 unknown。
   *
   * Picks the remote-inbound report for **the local uplink** out of a whole getStats() result.
   *
   * The main path takes two hops: uplink mid -> outbound-rtp.id -> remote-inbound.localId. The
   * fallback matches the mid the remote-inbound carries itself — some implementations leave
   * localId empty but stamp the mid. Both hops accept audio and video only. Nothing found
   * returns null, which the caller grades as unknown.
   */
  function remoteInboundFor(reports, mid) {
    if (!reports || !mid) return null;
    var outboundID = null;
    reports.forEach(function (report) {
      if (!report || report.type !== 'outbound-rtp') return;
      if (report.kind !== 'audio' && report.kind !== 'video') return;
      if (report.mid === mid) outboundID = report.id;
    });
    var byLocalId = null;
    var byMid = null;
    reports.forEach(function (report) {
      if (!report || report.type !== 'remote-inbound-rtp') return;
      if (report.kind !== 'audio' && report.kind !== 'video') return;
      if (outboundID && report.localId === outboundID) byLocalId = report;
      if (report.mid === mid) byMid = report;
    });
    return byLocalId || byMid;
  }

  /*
   * 从 sender.getStats() 的**域内**报告集里挑出这一路的 remote-inbound（票 07）。
   *
   * sender 域的集合小而封闭：只有这一个 sender 的 outbound 与它的 remote-inbound，连
   * 线由浏览器自己配好。主路径经 outbound 的 localId 直连；个别实现不填 localId 时，
   * 域内那枚 remote-inbound 就属于这个 sender，直接取。它与 remoteInboundFor（pc 全集
   * 按 mid 两跳匹配）互补：sender 域最稳，pc 全集兜 sender.getStats 不可用的引擎。
   *
   * Picks the remote-inbound out of a **sender-scoped** getStats() set (ticket 07).
   *
   * A sender-scoped set is small and closed: just this sender's outbound and its
   * remote-inbound, the link drawn by the browser itself. The main path follows the
   * outbound's localId; when an implementation leaves localId empty, the one
   * remote-inbound in the set belongs to this sender by construction. This and
   * remoteInboundFor (the whole-PC two-hop match by mid) are complementary: the
   * sender scope is the steady one, the whole-PC match covers engines without
   * sender.getStats.
   */
  function remoteInboundOfSender(reports) {
    if (!reports) return null;
    var outboundID = null;
    reports.forEach(function (report) {
      if (!report || report.type !== 'outbound-rtp') return;
      if (report.kind !== 'audio' && report.kind !== 'video') return;
      outboundID = report.id;
    });
    var linked = null;
    var only = null;
    reports.forEach(function (report) {
      if (!report || report.type !== 'remote-inbound-rtp') return;
      if (report.kind !== 'audio' && report.kind !== 'video') return;
      if (outboundID && report.localId === outboundID) linked = report;
      if (!only) only = report;
    });
    return linked || only;
  }

  /* 三档对应的可读标签与颜色类名。 'unknown' 有自己的标签，不能借用「差」。
     The readable label and colour class per level. 'unknown' has its own label and must not
     borrow "poor". */
  function labelFor(level) {
    if (level === 'good') return '连接良好';
    if (level === 'fair') return '连接一般';
    if (level === 'poor') return '连接较差';
    return '连接未知';
  }

  /*
   * 质量档位对应的柱状图标。颜色**不在这里**：柱子用 currentColor 画，档位对应的颜色
   * 由 CSS 给（`.people-icon[data-quality="good"]` 之类）。颜色写在两处就会有一处忘了改，
   * 而「档位用颜色区分」这件事在色觉障碍下本来就该再给一个形状线索，所以这里只管形状。
   *
   * The bars for a quality level. The colour is **not** here: the bars are drawn in
   * currentColor and the colour per level comes from the CSS (`.people-icon[data-quality=
   * "good"]` and the like). A colour kept in two places is a colour one of them forgets to
   * change, and since the levels are told apart by colour in the first place, the shape has
   * to carry the level on its own anyway.
   */
  var QUALITY_FILLED = { good: 4, fair: 3, poor: 2, unknown: 0 };

  function iconFor(level) {
    var filled = QUALITY_FILLED[level] === undefined ? 0 : QUALITY_FILLED[level];
    var heights = [4, 7, 10, 13];
    var bars = '';
    for (var i = 0; i < 4; i++) {
      bars += '<rect x="' + (i * 4.4) + '" y="' + (14 - heights[i]) + '" width="3" height="' +
        heights[i] + '" rx="1" fill="currentColor" opacity="' + (i < filled ? '1' : '.28') + '"/>';
    }
    return '<svg viewBox="0 0 17 14" width="15" height="12" aria-hidden="true">' + bars + '</svg>';
  }

  return {
    GOOD_MAX_LOSS: GOOD_MAX_LOSS,
    FAIR_MAX_LOSS: FAIR_MAX_LOSS,
    MIN_PACKETS: MIN_PACKETS,
    /* 两个名字、一把尺子：见 fromLossReport。 */
    /* Two names, one ruler: see fromLossReport. */
    fromInbound: fromLossReport,
    fromRemoteInbound: fromLossReport,
    inboundFor: inboundFor,
    remoteInboundFor: remoteInboundFor,
    remoteInboundOfSender: remoteInboundOfSender,
    labelFor: labelFor,
    iconFor: iconFor,
  };
});
