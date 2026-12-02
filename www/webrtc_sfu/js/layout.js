/*
 * 会议窗格的布局数学。纯函数，不碰 DOM，也不碰 RTCPeerConnection。
 *
 * 为什么单独一个文件：票 07 要求「布局数学是纯函数，可在无浏览器环境单测」。放在
 * client.js 里就跑不了——那个文件一加载就去 getElementById，还立刻读 location.protocol。
 * 这里只有算术，Node 能直接 require。
 *
 * 这个文件同时被浏览器（<script> 挂到 window.SfuLayout）与 node:test 使用，所以它不能
 * 是 ES module：浏览器端加载用的是普通 <script>，没有构建步骤。
 *
 * The conference grid's layout maths. Pure functions: no DOM, no RTCPeerConnection.
 *
 * A separate file because ticket 07 requires the maths to be unit-testable without a
 * browser. Inside client.js it could not be — that file calls getElementById on load and
 * reads location.protocol immediately. Here there is only arithmetic, which Node can
 * require.
 *
 * It is loaded by both the browser (as window.SfuLayout via a plain <script>) and
 * node:test, so it cannot be an ES module: the browser side has no build step and uses a
 * plain <script> tag.
 */
(function (root, factory) {
  'use strict';
  var api = factory();
  if (typeof module === 'object' && module.exports) {
    module.exports = api;
  } else {
    root.SfuLayout = api;
  }
})(typeof self !== 'undefined' ? self : this, function () {
  'use strict';

  /*
   * 列数规则。这是票面逐条列出的那张表，不要凭「看起来更匀」去改：
   *
   *   1 人 → 1 列    2 人 → 2 列    3-4 人 → 2 列
   *   5-6 人 → 3 列  7 人以上 → 3 列
   *
   * 3 人与 4 人同为 2 列是刻意的：3 人排 2 列会得到 2+1 的末行，比 3 个细长条更好看。
   * 7 人以上不再加列，因为 9 人排 3 列已是每格约三分之一宽，再加列每格就只剩一条。
   *
   * The column rule, transcribed from the ticket. Do not "even it out": 3 and 4 sharing
   * two columns is deliberate — three people in two columns gives a 2+1 last row, which
   * reads better than three narrow strips. Beyond 7 there is no fourth column because at
   * 9 people three columns is already a third of the width each; a fourth would leave
   * slivers.
   */
  function columnsFor(count) {
    if (count <= 1) return 1;
    if (count <= 4) return 2;
    return 3;
  }

  /* 行数由人数与列数推出，向上取整：5 人排 3 列得 2 行，末行两个窗格留一个空位。
     Rows follow from count and columns, rounded up: 5 people in 3 columns is 2 rows with
     one empty slot on the last row. */
  function rowsFor(count, columns) {
    if (count <= 0) return 1;
    return Math.ceil(count / columns);
  }

  /*
   * 一整份网格几何。count 是**可见窗格数**，调用方负责把 hidden 的窗格排除掉——hidden
   * 的元素仍占 grid 单元格，算进去会让单人房间空出两块位置。
   *
   * The whole grid geometry. count is the number of *visible* tiles; the caller excludes
   * hidden ones, which still occupy a grid cell and would leave two empty slots in a
   * single-person room.
   */
  function gridFor(count) {
    var visible = Math.max(1, count);
    var columns = columnsFor(visible);
    return {
      columns: columns,
      rows: rowsFor(visible, columns),
      /* 末行空位的数量。渲染层不用它，但它让「9 人排 3 列正好满」这类断言可以直接
         表达，不必在测试里重算一遍。 */
      /* Empty slots on the last row. The renderer does not use it, but it lets assertions
         like "9 people in 3 columns fill exactly" be stated directly instead of recomputed
         in the test. */
      emptySlots: columns * rowsFor(visible, columns) - visible,
    };
  }

  /*
   * pin 的映射。三种点击各自的结果都由这里算，渲染层只执行、不判断：
   *
   *   点网格里的某个窗格   → 该窗格进主舞台，其余进胶片条
   *   点主舞台           → 还原为网格（pinned 变 null）
   *   点胶片条里的窗格     → 主舞台换成它，其余（含原主舞台）留在胶片条
   *
   * 输入是「当前被 pin 的窗格」与「被点的窗格」，输出是「新的被 pin 窗格」。被 pin 的
   * 身份用 seat_id，本地预览用 'local'——与 DOM 上 data-seat-id / data-mid 的取值一致。
   *
   * The pin mapping. All three click outcomes are computed here; the renderer only
   * executes them:
   *
   *   click a grid tile   -> it takes the stage, the rest go to the strip
   *   click the stage     -> back to the grid (pinned becomes null)
   *   click a strip tile  -> it takes the stage, everything else (the old stage included)
   *                          stays in the strip
   *
   * In: the currently pinned tile and the clicked one. Out: the new pinned tile. Identity
   * is the seat_id, with 'local' for the local preview, matching data-seat-id / data-mid
   * in the DOM.
   */
  function nextPinned(currentPinned, clickedID) {
    /* 点主舞台永远是还原，不管点的是哪一个窗格：主舞台只有一个，点它没有别的解释。
       Clicking the stage always unpins, whichever tile is on it: there is only one stage and
       clicking it has no other reading. */
    if (currentPinned && clickedID === currentPinned) return null;
    return clickedID || null;
  }

  /*
   * 一次点击之后整个视图应有的形状：主舞台是谁，胶片条里是谁，以及是否处于 pin 状态。
   *
   * 这是渲染层唯一需要的东西。把「主舞台 + 胶片条」的成员算进纯函数，断言就能直接
   * 表达「点完这一下，主舞台是 X、胶片条是 Y」。留在 DOM 里数，断言会依赖 DOM 顺序，
   * 而 DOM 顺序是实现细节。
   *
   * The whole view shape after one click: who is on the stage, who is in the strip, and
   * whether pinned at all.
   *
   * This is all the renderer needs. Computing the stage and strip membership in a pure
   * function lets an assertion state "after this click the stage is X and the strip is Y"
   * directly. Counting in the DOM would make the assertion depend on DOM order, which is an
   * implementation detail.
   *
   * visibleIDs 是当前可见窗格的身份，顺序按渲染顺序（本地在前）。返回值里的数组保持
   * 这个顺序，好让渲染层不必重排。
   *
   * visibleIDs are the current visible tiles in render order (local first). The returned
   * arrays keep that order so the renderer need not resort.
   */
  function viewFor(visibleIDs, pinnedID) {
    var ids = visibleIDs || [];

    /* 被 pin 的人可能已经走了。这正是「被 pin 者离开时自动还原为网格」这条要求的落点：
       只要 pinned 不在可见集合里，就等于没有 pin。
       The pinned person may have left. That is exactly where "unpin when the pinned person
       leaves" lands: a pinned id absent from the visible set simply is not pinned. */
    var pinned = pinnedID && ids.indexOf(pinnedID) >= 0 ? pinnedID : null;

    if (!pinned) {
      return { pinned: null, stage: null, strip: ids.slice(), grid: true };
    }

    var strip = ids.filter(function (id) { return id !== pinned; });
    return { pinned: pinned, stage: pinned, strip: strip, grid: false };
  }

  /*
   * 底条的显示顺序。frontIDs 是图钉，下标 0 是最新钉上的，排在最前。不在底条里的
   * id（已经离开，或正占着大窗）直接忽略。其余人保持调用方原来的顺序。
   *
   * Strip display order. frontIDs are the pins; index 0 is the most recently pinned and
   * leads. An id that is not in the strip (they left, or they are on the stage) is
   * ignored. Everyone else keeps the caller's order.
   */
  function orderStrip(stripIDs, frontIDs) {
    var ids = stripIDs || [];
    var front = frontIDs || [];
    var seen = {};
    var out = [];
    front.forEach(function (id) {
      if (ids.indexOf(id) >= 0 && !seen[id]) {
        seen[id] = true;
        out.push(id);
      }
    });
    ids.forEach(function (id) {
      if (!seen[id]) out.push(id);
    });
    return out;
  }

  return {
    columnsFor: columnsFor,
    rowsFor: rowsFor,
    gridFor: gridFor,
    nextPinned: nextPinned,
    viewFor: viewFor,
    orderStrip: orderStrip,
  };
});
