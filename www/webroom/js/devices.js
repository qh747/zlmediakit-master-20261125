/*
 * 设备选择：在「我上次选的」与实际「现在插着哪些」之间做决策。纯函数，不碰
 * `navigator.mediaDevices`、不碰 DOM。
 *
 * 为什么值得单独一个文件：回落决策的真实形状是三条互相竞争的规则——记住的设备还在就
 * 用它、不在了用系统默认、一个设备都没有就直接放弃并要求提示——而「不在了」这件事在
 * `getUserMedia` 抛 `OverconstrainedError` 之后才发现，到那时已经很难分清是「设备没了」
 * 还是「设备在但被别的程序占着」。先按列表判断，能给出准确的提示。
 *
 * Device selection: deciding between "what I picked last time" and "what is plugged in now".
 * Pure: it never touches navigator.mediaDevices or the DOM.
 *
 * A separate file because the fallback decision has three competing rules — use the remembered
 * device if it is still there, fall back to the system default if not, and give up with a notice
 * when there is none — while "not there" only surfaces as an OverconstrainedError from
 * getUserMedia, by which point "the device is gone" and "another program holds it" are hard to
 * tell apart. Judging from the list first produces an accurate notice.
 */
(function (root, factory) {
  'use strict';
  var api = factory();
  if (typeof module === 'object' && module.exports) {
    module.exports = api;
  } else {
    root.WebRoomDevices = api;
  }
})(typeof self !== 'undefined' ? self : this, function () {
  'use strict';

  /*
   * 选设备的结果有四态，不止「用这个」和「不用」。
   *
   * - 'kept'：记住的那个还在。
   * - 'default'：没记住，或记住了但没指定，用系统默认。
   * - 'fallenBack'：记住的那个不在了，回落到系统默认，**必须告诉用户**。
   * - 'none'：这一类设备一个都没有，只能放弃。
   *
   * 'default' 与 'fallenBack' 必须分开：前者是常态，后者意味着用户的选择被静默丢掉了，
   * 只在后者弹提示。
   *
   * Four outcomes, not just "use it" and "don't".
   *
   * - 'kept': the remembered one is still here.
   * - 'default': nothing remembered, or nothing specified; use the system default.
   * - 'fallenBack': the remembered one is gone and the default is used instead; the user
   *   **must** be told.
   * - 'none': no device of this kind at all; give up.
   *
   * 'default' and 'fallenBack' stay apart: the former is routine, the latter means the user's
   * choice was silently dropped, and only the latter raises a notice.
   */
  function resolve(requestedID, devices) {
    var list = (devices || []).filter(function (d) {
      /* deviceId 为空串在部分浏览器里表示「默认设备」的占位条目，不是真实设备。
         An empty deviceId is, in some browsers, a placeholder for "the default device" rather
         than a real device. */
      return d && typeof d.deviceId === 'string' && d.deviceId !== '';
    });

    if (!list.length) {
      return { deviceId: null, state: 'none' };
    }

    /* 没记住任何东西：用默认，不算回落。 */
    /* Nothing remembered: use the default, not a fallback. */
    if (!requestedID) {
      return { deviceId: null, state: 'default' };
    }

    var found = null;
    list.forEach(function (d) {
      if (d.deviceId === requestedID) found = d;
    });

    if (found) {
      return { deviceId: found.deviceId, state: 'kept' };
    }

    /* 记住的设备不在了。这里不猜一个「最像的」：按 label 或按顺序挑都会在有多颗同类
       设备时选错，而选错麦克风的后果是用户在会议里对着错误的设备说话且不知道。
       回落到系统默认是唯一不会造成这种误解的选择。
       The remembered device is gone. No "closest" one is guessed: picking by label or by
       order goes wrong whenever several devices of the kind exist, and the cost of the wrong
       microphone is that the user talks into the wrong device without knowing. Falling back to
       the system default is the only choice that cannot cause that confusion. */
    return { deviceId: null, state: 'fallenBack', missing: requestedID };
  }

  /* 是否该给用户一句提示。只有真正的回落才提示：常态的「用默认」提示一次就是噪音。
     Whether a notice is due. Only a real fallback qualifies; announcing the routine "use the
     default" every time would be noise. */
  function needsNotice(result) {
    return result.state === 'fallenBack';
  }

  /* 提示文案。设备类别参与措辞，因为「麦克风被拔掉」与「摄像头被拔掉」用户要做的
     动作不一样（前者可能还得换回内置麦）。
     The notice text. The kind is part of the wording, because "the microphone was unplugged"
     and "the camera was unplugged" call for different actions (the former may still need the
     built-in mic selected).
     */
  function noticeFor(result, kindLabel) {
    if (!needsNotice(result)) return '';
    return kindLabel + '已断开，已切换到系统默认设备';
  }

  /*
   * 会中切换设备时该用的约束。
   *
   * 用 deviceId 的 exact 而不是 ideal：用户明确选了一颗设备，给到别的就是没执行指令。
   * 这与分辨率档位相反——档位的语义是「我要这个清晰度，尽力而为」，所以那边用 ideal。
   *
   * The constraints for switching devices mid-meeting.
   *
   * deviceId is exact rather than ideal: the user named a device, so delivering another one is
   * disobeying. This is the opposite of a tier, whose meaning is "this resolution, best effort",
   * which is why that one uses ideal.
   */
  function constraintsFor(kind, deviceId, tier) {
    if (kind === 'audio') {
      return deviceId ? { deviceId: { exact: deviceId } } : true;
    }

    var base = tier
      ? { width: { ideal: tier.width }, height: { ideal: tier.height }, frameRate: { ideal: 20 } }
      : { frameRate: { ideal: 20 } };
    if (deviceId) base.deviceId = { exact: deviceId };
    return base;
  }

  /*
   * 从一份 `enumerateDevices()` 结果里挑出某一类。浏览器在未授权时会给出 deviceId 为空的
   * 条目（只有 kind 与 label），必须过滤，否则「列表非空」会被误判成「设备还在」。
   *
   * Picks one kind out of an enumerateDevices() result. Before permission is granted browsers
   * return entries with an empty deviceId (only kind and label), which must be filtered or
   * "the list is not empty" would be mistaken for "the device is still here".
   */
  function ofKind(devices, kind) {
    return (devices || []).filter(function (d) {
      return d && d.kind === kind && typeof d.deviceId === 'string' && d.deviceId !== '';
    });
  }

  return {
    resolve: resolve,
    needsNotice: needsNotice,
    noticeFor: noticeFor,
    constraintsFor: constraintsFor,
    ofKind: ofKind,
  };
});
