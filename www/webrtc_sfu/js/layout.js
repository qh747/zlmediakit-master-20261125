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
   * 窗格的宽高比与间隙。**定义在这里**，渲染层把它们写成 CSS 自定义属性，窗格的
   * aspect-ratio 与网格的 gap 都从那儿读。
   *
   * CSS 里还留着一份兜底默认值（`var(--sfu-tile-aspect, 16 / 9)`），那是两份拷贝。
   * 之所以留着：第一次重排之前那一帧，窗格还没有比例。之所以不放心：两份拷贝迟早会对不上，
   * 而对不上的表现是「算好的几何排下去多出半行」，极难排查。所以 `tests/js/layout.test.js`
   * 里有一条断言直接读那份 CSS，把两份拷贝钉在一起。
   *
   * The tile aspect ratio and the gap. **They are defined here**; the renderer writes them
   * out as CSS custom properties and the tiles' aspect-ratio and the grid's gap read them
   * from there.
   *
   * The CSS also carries a fallback default (`var(--sfu-tile-aspect, 16 / 9)`), so there
   * are two copies. The fallback is there because of the frame before the first relayout,
   * where the tiles have no ratio yet. Two copies drift apart eventually, and the symptom
   * of drift is "the geometry that was computed leaves half a row over", which is very hard
   * to track down — so a unit test reads that CSS and pins the two copies together.
   */
  var TILE_ASPECT = 16 / 9;
  var TILE_GAP = 12;

  /*
   * 画中画小窗的像素尺寸。**定义在这里**，渲染层把记住的比例位置摆回舞台时，按它们
   * 钳住边界，小窗不会被摆出舞台。
   *
   * CSS 的 .stage > .tile.pip-float 里另有一份（width: 300px; height: 169px），窗格
   * 真正显示成多大由那份说了算。之所以不放心：两份拷贝迟早对不上，而对不上的表现是
   * 钳位留出的边界与窗格实际尺寸差一截，小窗贴角时要么留一道缝、要么探出舞台，
   * 极难排查。所以单测直接读那份 CSS，把两份拷贝钉在一起。
   *
   * 拖动路径不走这两个常量：它量窗格的实际尺寸（offsetWidth / offsetHeight），
   * 没有第二份拷贝。
   *
   * The floating pip's pixel size. **It is defined here**; when the renderer puts a
   * remembered proportional position back onto the stage, it clamps against these so
   * the pip cannot land outside.
   *
   * The CSS's .stage > .tile.pip-float carries a second copy (width: 300px;
   * height: 169px), and that copy decides how big the tile actually renders. Why that
   * cannot be trusted: two copies drift apart eventually, and drift leaves the clamp a
   * few pixels off the tile's real size, so a pip docked to the corner either leaves a
   * gap or pokes past the stage — very hard to track down. So a unit test reads that
   * CSS and pins the two copies together.
   *
   * The drag path does not read these constants: it measures the tile
   * (offsetWidth / offsetHeight), so it has no second copy.
   */
  var PIP_W = 300;
  var PIP_H = 169;

  /* 行数由人数与列数推出，向上取整：5 人排 3 列得 2 行，末行两个窗格留一个空位。
     Rows follow from count and columns, rounded up: 5 people in 3 columns is 2 rows with
     one empty slot on the last row. */
  function rowsFor(count, columns) {
    if (count <= 0) return 1;
    return Math.ceil(count / columns);
  }

  /*
   * 一整份网格几何。**列数由容器尺寸与人数算出，不再写死。**
   *
   * 为什么不再用票 07 的那张表：那张表的「9 人 → 3 列」是当时的容器尺寸算出来的结论，
   * 不是人数决定的。加上 320px 常驻侧栏之后窗格区的宽度成了变量（侧栏常驻时是视口
   * 减 320，侧栏收成抽屉时是全宽），同一串人数在不同宽度下最合适的列数并不相同。
   *
   * 算法：列数越多，每列越窄、行数越少。渲染层按算出来的 `tileWidth` 写
   * `minmax(0, Npx)` 列轨（不是无界 `1fr`），窗格靠 CSS `aspect-ratio` 保 16:9。
   * 第一旋钮是列数：从 1 往上试，取第一个「行高总和不超过容器」的列数（窗格也最大）。
   * 列数用尽仍超高时，按剩余高度反推宽度 letterbox，仍保 16:9。
   *
   * 换句话说：容器越宽越扁，列数越多；越窄越高，列数越少；再矮就 letterbox。
   *
   * count 是**可见窗格数**，调用方负责把 hidden 的窗格排除掉——hidden 的元素仍占
   * grid 单元格，算进去会让单人房间空出两块位置。
   *
   * The whole grid geometry. The column count is computed from the container size and the
   * head count; it is no longer hardcoded.
   *
   * Why ticket 07's table is gone: its "9 people -> 3 columns" was a conclusion drawn from
   * the container size at the time, not from the head count. With a 320px column docked on
   * the right the tile area's width became a variable (the viewport minus 320 while the
   * column is docked, the full width while it is a drawer), and the best column count for
   * the same head count differs from one width to the next.
   *
   * The algorithm: more columns means narrower columns and fewer rows. The renderer writes
   * `minmax(0, Npx)` tracks from the computed `tileWidth` (not unbounded `1fr`); CSS
   * `aspect-ratio` keeps 16:9. The first lever is column count: try 1 upwards and take the
   * first count whose rows fit (also the biggest tiles). When even that overflows, cap
   * width from the leftover height (letterbox), still at 16:9.
   *
   * Put differently: wider/flatter → more columns; narrower/taller → fewer; shorter still
   * → letterbox.
   *
   * count is the number of *visible* tiles; the caller excludes hidden ones, which still
   * occupy a grid cell and would leave two empty slots in a single-person room.
   */
  function gridFor(count, width, height) {
    var gap = TILE_GAP;
    var aspect = TILE_ASPECT;
    var visible = Math.max(1, count || 0);

    /* 容器还没量出来（宽或高为零）时也得给一个合法几何，否则 grid-template-columns
       会是非法值，整块塌陷。这个宽度下窗格多大已经无所谓了。
       A container that has not been measured yet (zero width or height) still needs a legal
       geometry, or grid-template-columns is invalid and the whole thing collapses. How big
       the tiles are at that width does not matter. */
    if (!(width > 0) || !(height > 0)) {
      return { columns: 1, rows: visible, tileWidth: 0, tileHeight: 0, emptySlots: 0 };
    }

    var best = null;
    for (var c = 1; c <= visible; c++) {
      var rows = rowsFor(visible, c);
      var columnWidth = (width - gap * (c - 1)) / c;
      var rowHeight = columnWidth / aspect;
      /* 留 1px 余量：CSS 里的列宽是分数像素，算出来的行高与浏览器实际排出来的可能差
         零点几像素，那一点点溢出会让窗格区多出一条滚动条。
         One pixel of slack: the column width in CSS is fractional, so the row height the
         arithmetic produces and the one the browser lays out can differ by a fraction of a
         pixel, and that sliver of overflow would add a scrollbar to the tile area. */
      var totalHeight = rows * rowHeight + gap * (rows - 1);
      if (totalHeight <= height - 1) {
        best = { columns: c, rows: rows, columnWidth: columnWidth, rowHeight: rowHeight };
        break;
      }
    }

    /* 一个列数都放不下（容器比一块满宽窗格还矮）。取最多的列数把窗格压到最窄，再按
       容器高度反推宽度（letterbox）：保住 16:9，整块装进容器，而不是靠滚动或压扁比例。
       Not even one column fits (the container is shorter than one full-width tile). Take
       the most columns (narrowest tiles), then cap width from the leftover height so the
       stack letterboxes into the container at 16:9 — no scrolling, no squashed aspect. */
    if (!best) {
      var fallbackColumns = visible;
      var fallbackRows = rowsFor(visible, fallbackColumns);
      var shareWidth = Math.max(0, (width - gap * (fallbackColumns - 1)) / fallbackColumns);
      var heightBudget = Math.max(0, height - 1 - gap * (fallbackRows - 1));
      var maxWidthFromHeight = (heightBudget / fallbackRows) * aspect;
      var columnWidth = Math.min(shareWidth, maxWidthFromHeight);
      best = {
        columns: fallbackColumns,
        rows: fallbackRows,
        columnWidth: columnWidth,
        rowHeight: columnWidth / aspect,
      };
    }

    return {
      columns: best.columns,
      rows: best.rows,
      /* 窗格的像素尺寸取整。往小了取是保守的：报出来的尺寸不会比实际排出来的大，
         断言「总宽不超过容器」才成立。
         The pixel size of a tile, rounded down. Rounding down is the conservative
         direction: the reported size is never larger than what actually gets laid out, so
         the "the tiles fit inside the container" assertion holds. */
      tileWidth: Math.floor(best.columnWidth),
      tileHeight: Math.floor(best.rowHeight),
      /* 末行空位的数量。渲染层不用它，但它让「9 人排 3 列正好满」这类断言可以直接
         表达，不必在测试里重算一遍。 */
      /* Empty slots on the last row. The renderer does not use it, but it lets assertions
         like "9 people in 3 columns fill exactly" be stated directly instead of recomputed
         in the test. */
      emptySlots: best.columns * best.rows - visible,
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
    TILE_ASPECT: TILE_ASPECT,
    TILE_GAP: TILE_GAP,
    PIP_W: PIP_W,
    PIP_H: PIP_H,
    rowsFor: rowsFor,
    gridFor: gridFor,
    nextPinned: nextPinned,
    viewFor: viewFor,
    orderStrip: orderStrip,
  };
});
