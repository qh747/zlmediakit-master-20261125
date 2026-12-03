/*
 * 连接质量：从 `getStats()` 的入站统计到一个「好/一般/差/未知」。纯函数。
 *
 * 三档而不是连续数值：用户看不懂丢包率的小数，但它能分辨「能看」和「卡住了」。判据
 * 必须是**入站**统计——出站反映的是我们发给别人好不好，与这个窗格画面是否流畅无关。
 *
 * Connection quality: from getStats() inbound counters to "good/fair/poor/unknown". Pure.
 *
 * Three levels rather than a continuous number: a packet-loss fraction means nothing to a user,
 * but they can tell "watchable" from "stuck". The input must be inbound stats — outbound
 * describes what we send others, which says nothing about whether this tile's picture is smooth.
 */
(function (root, factory) {
  'use strict';
  var api = factory();
  if (typeof module === 'object' && module.exports) {
    module.exports = api;
  } else {
    root.SfuQuality = api;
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
   * 从一条 inbound-rtp 报告算质量。
   *
   * 返回 'unknown' 的三种情形，都必须与 'poor' 区分开：流还没到、报告还没有、包太少。
   * 「未知」是一个诚实的答案；把它显示成「差」会让用户以为对端有问题。
   *
   * Three situations return 'unknown', and all must stay apart from 'poor': the stream has not
   * arrived, no report yet, too few packets. "Unknown" is the honest answer; showing it as
   * "poor" would make the user believe the other side is broken.
   */
  function fromInbound(report) {
    if (!report) return 'unknown';

    var received = num(report.packetsReceived);
    var lost = num(report.packetsLost);
    if (received === null) return 'unknown';

    /* packetsLost 可以为负（重复包导致的统计修正），按 0 处理而不是让比率变负。
       packetsLost can go negative from duplicate-packet corrections; clamp to 0 rather than
       letting the ratio go negative. */
    if (lost === null || lost < 0) lost = 0;

    var total = received + lost;
    if (total < MIN_PACKETS) return 'unknown';

    var loss = lost / total;
    if (loss < GOOD_MAX_LOSS) return 'good';
    if (loss < FAIR_MAX_LOSS) return 'fair';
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
    fromInbound: fromInbound,
    inboundFor: inboundFor,
    labelFor: labelFor,
    iconFor: iconFor,
  };
});
