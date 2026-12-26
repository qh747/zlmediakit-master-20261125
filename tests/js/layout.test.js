#!/usr/bin/env node
/*
 * 会议窗格布局的纯函数单测。不需要浏览器，也不需要 Playwright：
 *
 *     node tests/js/layout.test.js
 *
 * 也可以在 node --test 下跑。用 Node 内置的 node:test 与 node:assert，不引入任何依赖 ——
 * 这个仓库的测试依赖都在 Python 侧，为十几条算术断言加一个 npm 工具链不值得。
 *
 * Unit tests for the conference grid layout. No browser, no Playwright:
 *
 *     node tests/js/layout.test.js
 *
 * It also runs under `node --test`. Uses the built-in node:test and node:assert so nothing
 * is installed: this repo's test dependencies live on the Python side, and a small npm
 * toolchain is not worth it for a dozen arithmetic assertions.
 */
'use strict';

const test = require('node:test');
const assert = require('node:assert');

const layout = require('../../www/webroom/js/layout.js');

/* 磁贴区在两种形态下的典型尺寸。右栏常驻时是视口减 320px 侧栏；侧栏收成抽屉时是全宽。
   尺寸取自票 11 的讨论：1440×900 的窗口，减掉 320px 侧栏、左右各 12px 内边距、
   顶栏 56px、坞占的 74px，磁贴区约 1084×746。
   The tile area in its two shapes. With the sidebar docked it is the viewport minus the
   320px column; with the sidebar collapsed into a drawer it is the full width. Sizes come
   from ticket 11: a 1440x900 window minus the 320px column, 12px of padding on each side,
   a 56px top bar and the 74px the dock reserves leaves roughly 1084x746.
 */
const WIDE = { width: 1084, height: 746 };
const TALL = { width: 400, height: 900 };
const SHORT = { width: 1600, height: 400 };

const ASPECT = 16 / 9;

/* ---------------- 列数由容器算，不由人数定 ---------------- */

test('the column count follows the container, not the head count', () => {
  // 票 11 推翻票 07 的那张写死的表：「9 人 → 3 列」是容器尺寸算出来的结论，不是人数
  // 决定的。同样的 9 个人，在三种形状的磁贴区里给出三种列数：宽而扁的排成好几行，
  // 窄而高的排成一两列。
  // Ticket 11 supersedes ticket 07's fixed table: "9 people -> 3 columns" was a conclusion
  // drawn from the container size, not from the head count. The same 9 people give three
  // different column counts in three differently shaped tile areas: a wide flat one lays
  // them out in several rows, a narrow tall one in one or two columns.
  const wide = layout.gridFor(9, WIDE.width, WIDE.height);
  const tall = layout.gridFor(9, TALL.width, TALL.height);
  const short = layout.gridFor(9, SHORT.width, SHORT.height);

  assert.strictEqual(wide.columns, 3, '9 people in a wide area is 3 columns');
  assert.strictEqual(tall.columns, 2, '9 people in a tall narrow area is 2 columns');
  assert.strictEqual(short.columns, 5, '9 people in a wide short area is 5 columns');
});

test('a narrow area gives smaller tiles at the same column count', () => {
  // 容器变窄但形状没变时，列数可能不变，但每块变小。磁贴区宽度跟着右栏是否常驻而变，
  // 所以这一条是常事，不是边角情况。
  // A narrower area of the same shape may keep the column count while every tile shrinks.
  // The tile area's width follows whether the sidebar is docked, so this is the common
  // case rather than a corner one.
  const wide = layout.gridFor(9, 1084, 746);
  const narrow = layout.gridFor(9, 620, 520);
  assert.strictEqual(narrow.columns, 3);
  assert.ok(narrow.tileWidth < wide.tileWidth,
    `narrow area gave ${narrow.tileWidth}px against ${wide.tileWidth}px`);
});

test('a wide short area uses one row', () => {
  // 又宽又扁的容器（磁贴区被压扁）应该排成一行，而不是把每格挤成细条。
  // A wide, short area lays out in one row rather than squeezing every tile into a sliver.
  const g = layout.gridFor(6, 1200, 200);
  assert.strictEqual(g.columns, 6);
  assert.strictEqual(g.rows, 1);
});

test('one person is one tile', () => {
  const g = layout.gridFor(1, WIDE.width, WIDE.height);
  assert.strictEqual(g.columns, 1);
  assert.strictEqual(g.rows, 1);
  assert.strictEqual(g.emptySlots, 0);
});

test('a narrow area falls back to fewer columns, never to zero', () => {
  // 容器窄到放不下两列时退到一列。零列会让 grid-template-columns 变成非法值，整块塌陷。
  // An area too narrow for two columns falls back to one. Zero columns makes
  // grid-template-columns invalid and the whole thing collapses.
  const g = layout.gridFor(4, 260, 700);
  assert.ok(g.columns >= 1, 'at least one column');
  assert.ok(g.rows >= 1, 'at least one row');
  assert.ok(g.columns * g.rows >= 4, 'every tile has a slot');
});

test('an empty room still has a legal geometry', () => {
  // 空房间也要有一个合法几何，否则 grid-template-columns 是非法值。
  // An empty room still needs a legal geometry, or grid-template-columns is invalid.
  const g = layout.gridFor(0, WIDE.width, WIDE.height);
  assert.ok(g.columns >= 1);
  assert.ok(g.rows >= 1);
  assert.strictEqual(g.emptySlots, 0);
});

test('a degenerate container does not throw', () => {
  // 容器宽高为零（还没布局完就量了一次）也不能崩。
  // A zero-sized container (measured before layout settled) must not throw.
  const g = layout.gridFor(4, 0, 0);
  assert.ok(g.columns >= 1);
  assert.ok(g.rows >= 1);
  assert.ok(Number.isFinite(g.tileWidth));
});

/* ---------------- 几何性质 ---------------- */

test('every tile fits inside the container', () => {
  // 关键性质：磁贴排出来的总宽不超过容器宽，总高不超过容器高。先靠加列缩小窗格；
  // 列数用尽仍放不下时 letterbox（按高度反推宽度），仍保持 16:9，而不是靠滚动。
  // The property that matters: the laid-out tiles fit inside the container. Extra columns
  // shrink tiles first; when even that overflows, letterbox by width-from-height, still at
  // 16:9 — never by scrolling the tile area.
  const cases = [
    [1, 1084, 746], [2, 1084, 746], [3, 1084, 746], [5, 1084, 746],
    [9, 1084, 746], [9, 620, 520], [6, 1200, 200], [4, 260, 700],
    [7, 900, 300], [2, 320, 240],
    /* 一人 + 宽而矮：列数旋钮用不上，必须 letterbox。 */
    [1, 1600, 400],
    /* 多人 + 极矮：最多列仍超高，同样 letterbox。 */
    [4, 1600, 200],
  ];
  for (const [count, width, height] of cases) {
    const g = layout.gridFor(count, width, height);
    const usedWidth = g.columns * (g.tileWidth + layout.TILE_GAP) - layout.TILE_GAP;
    const usedHeight = g.rows * (g.tileHeight + layout.TILE_GAP) - layout.TILE_GAP;
    assert.ok(usedWidth <= width,
      `${count} people in ${width}x${height}: ${usedWidth}px wide exceeds the container`);
    assert.ok(usedHeight <= height,
      `${count} people in ${width}x${height}: ${usedHeight}px tall exceeds the container`);
  }
});

test('a single tile letterboxes into a short wide container', () => {
  // 一人时列数只能是 1。宽 1600 的 16:9 窗格高约 900，装不进高 400 的容器；
  // 必须把宽度压到高度允许的上限，而不是报出会溢出的尺寸。
  const g = layout.gridFor(1, 1600, 400);
  assert.strictEqual(g.columns, 1);
  assert.strictEqual(g.rows, 1);
  assert.ok(g.tileHeight <= 400,
    `solo tile height ${g.tileHeight} must fit in 400px`);
  assert.ok(g.tileWidth < 1600,
    `solo tile must be narrower than the container when letterboxing, got ${g.tileWidth}`);
  assert.ok(Math.abs(g.tileWidth / g.tileHeight - ASPECT) < 0.02,
    `letterboxed tile must stay 16:9, got ${g.tileWidth / g.tileHeight}`);
});

test('tiles keep the 16:9 aspect', () => {
  // 磁贴保持 16:9，画面不被裁切。这是与「磁贴铺满格子」那条路线的分界线。
  // The tiles keep 16:9 so the picture is not cropped. This is the line against the
  // "tiles fill the cell" alternative.
  for (const [count, width, height] of [
    [4, 1084, 746], [9, 1084, 746], [3, 620, 520],
    [1, 1600, 400], [4, 1600, 200],
  ]) {
    const g = layout.gridFor(count, width, height);
    const ratio = g.tileWidth / g.tileHeight;
    assert.ok(Math.abs(ratio - ASPECT) < 0.02,
      `${count} people: tile ratio ${ratio} is not 16:9`);
  }
});

test('every tile has a slot', () => {
  // columns * rows 必须 >= 人数，否则有窗格排不进网格、溢出或被压成 0 高。
  // columns * rows must cover the count, or a tile overflows or is squeezed to zero height.
  for (let count = 1; count <= 20; count++) {
    const g = layout.gridFor(count, WIDE.width, WIDE.height);
    assert.ok(g.columns * g.rows >= count,
      `${count} people need columns*rows >= count, got ${g.columns}x${g.rows}`);
    assert.strictEqual(g.emptySlots, g.columns * g.rows - count);
  }
});

test('more room gives bigger tiles', () => {
  // 同样的 9 个人，容器越大每块越大。列数变多变少是另一回事，块本身不该变小。
  // The same 9 people in a bigger container get bigger tiles. The column count may change;
  // the tile itself must not shrink.
  const small = layout.gridFor(9, 700, 500);
  const big = layout.gridFor(9, 1400, 900);
  assert.ok(big.tileWidth > small.tileWidth,
    `bigger container gave ${big.tileWidth}px against ${small.tileWidth}px`);
});

/* ---------------- 三种点击 ---------------- */

test('clicking a grid tile pins it and sends the rest to the strip', () => {
  // 未 pin 时点某个窗格：它进大窗，其余进底部那一行小窗。
  // With nothing pinned, clicking a tile puts it in the big window and the rest in the row
  // of small ones.
  assert.strictEqual(layout.nextPinned(null, 'alice'), 'alice');

  const view = layout.viewFor(['local', 'alice', 'bob'], layout.nextPinned(null, 'alice'));
  assert.strictEqual(view.pinned, 'alice');
  assert.strictEqual(view.stage, 'alice');
  assert.deepStrictEqual(view.strip, ['local', 'bob']);
  assert.strictEqual(view.grid, false, 'pinned means the plain grid is gone');
});

test('clicking the stage unpins back to the grid', () => {
  // 点大窗还原。大窗只有一个，点它没有第二种解释。
  // Clicking the big window unpins. There is one and clicking it has no other reading.
  assert.strictEqual(layout.nextPinned('alice', 'alice'), null);

  const view = layout.viewFor(['local', 'alice', 'bob'], null);
  assert.strictEqual(view.pinned, null);
  assert.strictEqual(view.stage, null);
  assert.strictEqual(view.grid, true);
  assert.deepStrictEqual(view.strip, ['local', 'alice', 'bob'],
    'unpinned puts everyone back in the grid, none in a row of small ones');
});

test('clicking a small tile swaps the big window and keeps the rest in the row', () => {
  // 点底部小窗里的另一个窗格：大窗换成它，其余仍留在那一行 —— 原大窗也要回到那一行。
  // Clicking another small tile swaps the big window; everything else stays in the row, the
  // previous big window included.
  assert.strictEqual(layout.nextPinned('alice', 'bob'), 'bob');

  const view = layout.viewFor(['local', 'alice', 'bob'], layout.nextPinned('alice', 'bob'));
  assert.strictEqual(view.stage, 'bob');
  assert.deepStrictEqual(view.strip, ['local', 'alice'],
    'the previous big window returns to the row');
});

test('the row of small tiles never contains the big window', () => {
  // 所有人数、所有点击下都要成立，否则同一个窗格会同时出现在大窗与那一行里。
  // Must hold at every occupancy for every click, or one tile appears in both places at once.
  for (let count = 1; count <= 9; count++) {
    const ids = [];
    for (let i = 0; i < count; i++) ids.push(i === 0 ? 'local' : 'seat' + i);

    for (const target of ids) {
      const view = layout.viewFor(ids, target);
      assert.ok(!view.strip.includes(view.stage),
        `${count} people, stage ${view.stage}: the row must not contain the big window`);
      assert.strictEqual(view.strip.length + 1, count,
        `${count} people, stage ${view.stage}: big window + row must cover everyone`);
    }
  }
});

/* ---------------- 被 pin 者离开 ---------------- */

test('a departed pinned tile falls back to the grid', () => {
  // 票面：「被 pin 的人离开时自动还原为网格，不留空大窗」。
  // 落点在 viewFor：pinned 不在可见集合里就等于没有 pin。
  // "Unpin when the pinned person leaves, leaving no empty big window." It lands in viewFor:
  // a pinned id absent from the visible set is not pinned at all.
  const before = layout.viewFor(['local', 'alice', 'bob'], 'alice');
  assert.strictEqual(before.stage, 'alice');

  const after = layout.viewFor(['local', 'bob'], 'alice');
  assert.strictEqual(after.pinned, null, 'the departed tile cannot stay pinned');
  assert.strictEqual(after.stage, null);
  assert.strictEqual(after.grid, true);
  assert.deepStrictEqual(after.strip, ['local', 'bob'],
    'the survivors go back to a plain grid');
});

test('a pinned tile that was never visible is ignored', () => {
  // 同一条规则的另一种触发方式：pin 状态被外部塞进一个不存在的身份。
  // The same rule from another direction: an identity forced in from outside.
  const view = layout.viewFor(['local'], 'ghost');
  assert.strictEqual(view.pinned, null);
  assert.strictEqual(view.grid, true);
});

test('pinning the only tile still works and leaves an empty row', () => {
  // 单人房间里点自己：大窗有内容，底部那一行是空的。渲染层因此必须能处理空的行，
  // 不能假设它至少有一个元素。
  // A one-person room pinned on itself: a big window with content and an empty row. The
  // renderer must therefore handle an empty row rather than assuming one element.
  const view = layout.viewFor(['local'], 'local');
  assert.strictEqual(view.stage, 'local');
  assert.deepStrictEqual(view.strip, []);
  assert.strictEqual(view.grid, false);
});

/* ---------------- 顺序 ---------------- */

test('viewFor keeps the caller\'s order', () => {
  // 渲染顺序由调用方决定（本地在前），viewFor 只做过滤、不重排。重排会让本地预览在
  // 网格里跳位置。
  // The caller owns render order (local first); viewFor filters and never resorts.
  // Resorting would make the local preview jump around the grid.
  const view = layout.viewFor(['local', 'bob', 'alice'], 'bob');
  assert.deepStrictEqual(view.strip, ['local', 'alice']);
});

test('a newly pinned id moves to the front and the rest keep their order', () => {
  // 图钉是显示顺序，不是另一套成员关系。新钉的排到最前，没钉的仍按调用方原来的顺序。
  // The pin is a display order, not a second membership. The newly pinned id leads; the
  // unpinned ids stay in the caller's order.
  assert.deepStrictEqual(
    layout.orderStrip(['local', 'bob', 'carol', 'dave'], ['carol']),
    ['carol', 'local', 'bob', 'dave']
  );
});

test('unpinning restores the caller order', () => {
  // 取消固定就是不再把这个 id 放进前置列表，那一行回到原来的顺序。
  // Unpinning is an empty front list: the row returns to the caller's order.
  assert.deepStrictEqual(
    layout.orderStrip(['local', 'bob', 'carol'], []),
    ['local', 'bob', 'carol']
  );
});

test('a front id that is not in the row is ignored', () => {
  // 被钉的人可能已经离开那一行（比如换成了大窗）。不在里面的 id 不能占一个空位。
  // The pinned person may have left the row (they took the big window). An id absent from
  // the row must not leave an empty slot.
  assert.deepStrictEqual(
    layout.orderStrip(['local', 'bob'], ['ghost', 'bob']),
    ['bob', 'local']
  );
});

test('orderStrip does not mutate its inputs', () => {
  const strip = ['local', 'bob'];
  const front = ['bob'];
  layout.orderStrip(strip, front);
  assert.deepStrictEqual(strip, ['local', 'bob']);
  assert.deepStrictEqual(front, ['bob']);
});

/* ---------------- 共享期间的视图 ---------------- */
/* ---------------- View while sharing ---------------- */

test('with a share and no pinned Member the stage is the Share', () => {
  // 有 Share 且没有 Pinned Member 时，大窗是 Share，其他人进底部条。
  // With a share and no pinned Member, the big window is the Share and everyone else
  // goes to the strip.
  const ids = ['local', 'alice', 'share'];
  const viewingShare = layout.planView(ids, 'share', true);
  assert.strictEqual(viewingShare.stage, 'share');
  assert.strictEqual(viewingShare.pinned, 'share');
  assert.deepStrictEqual(viewingShare.strip, ['local', 'alice']);
  assert.strictEqual(viewingShare.grid, false);

  // 共享开始或换成另一位共享者都清掉旧 Pin，大窗变成 Share；同一共享者的快照不动 Pin。
  // Starting a share or switching to another sharer clears the old pin so Share takes the
  // stage; a snapshot from the same sharer leaves the pin alone.
  assert.strictEqual(layout.pinnedOnShareChange('alice', '', 'bob'), 'share');
  assert.strictEqual(layout.pinnedOnShareChange('alice', 'bob', 'carol'), 'share');
  assert.strictEqual(layout.pinnedOnShareChange('alice', 'bob', 'bob'), 'alice');

  // 钉住某位 Member 时大窗是该 Member，Share 在底部条。
  // Pinning a Member puts that Member on the stage and keeps Share in the strip.
  const pinnedMember = layout.planView(ids, 'alice', true);
  assert.strictEqual(pinnedMember.stage, 'alice');
  assert.deepStrictEqual(pinnedMember.strip, ['local', 'share']);
  assert.strictEqual(pinnedMember.grid, false);

  // 被钉的人离开后没有 Pinned Member 了，大窗回到 Share，而不是留在空网格。
  // When the pinned person leaves there is no pinned Member left, so Share takes the stage
  // instead of leaving an empty grid.
  const departed = layout.planView(ids, 'ghost', true);
  assert.strictEqual(departed.stage, 'share');
  assert.deepStrictEqual(departed.strip, ['local', 'alice']);
});

test('two visible tiles with a share never collapse into the two-person pip', () => {
  // 有 Share 时两格也走大窗加底条；「网格 / 演讲」在 solo + Share 时也保持可见可用。
  // Two tiles with a share still use the stage plus strip, and the view switch stays
  // visible and usable even for a solo sharer.
  const soloShare = layout.planView(['local', 'share'], 'share', true);
  assert.strictEqual(soloShare.stage, 'share');
  assert.deepStrictEqual(soloShare.strip, ['local']);
  assert.strictEqual(soloShare.pip, false);
  assert.strictEqual(soloShare.switchHidden, false);
  assert.strictEqual(soloShare.focusPressed, true);
  assert.strictEqual(soloShare.gridPressed, false);

  const grid = layout.planView(['local', 'share'], null, true);
  assert.strictEqual(grid.grid, true);
  assert.strictEqual(grid.pip, false);
  assert.strictEqual(grid.switchHidden, false);
  assert.deepStrictEqual(grid.strip, ['local', 'share']);
  assert.strictEqual(grid.gridPressed, true);
  assert.strictEqual(grid.focusPressed, false);

  const memberStage = layout.planView(['local', 'share'], 'local', true);
  assert.strictEqual(memberStage.stage, 'local');
  assert.deepStrictEqual(memberStage.strip, ['share']);
  assert.strictEqual(memberStage.pip, false);
  assert.strictEqual(memberStage.switchHidden, false);

  // 没有 Share 的两人房保持今天的角落小窗与隐藏的切换按钮。
  // A two-person room without a share keeps today's corner pip and hidden switch.
  const plainTwo = layout.planView(['local', 'alice'], null, false);
  assert.strictEqual(plainTwo.pip, true);
  assert.strictEqual(plainTwo.switchHidden, true);
  assert.strictEqual(plainTwo.stage, 'alice');
  assert.deepStrictEqual(plainTwo.strip, ['local']);
  assert.strictEqual(plainTwo.pinned, null, 'the two-person default is not stored as a pin');
});

test('grid counts Share as an equal tile and clicking it returns to the Share stage', () => {
  // 网格里 Share 与其他人一样是一个 16:9 均等窗格；点 Share 格或「演讲」都回到 Share 大窗。
  // In the grid Share is an equal 16:9 tile like everyone else; clicking it or 演讲 returns
  // to the Share stage.
  const ids = ['local', 'alice', 'share'];
  const grid = layout.planView(ids, null, true);
  assert.strictEqual(grid.grid, true);
  assert.strictEqual(grid.stage, null);
  assert.deepStrictEqual(grid.strip, ids, 'every tile including Share belongs to the grid');
  assert.strictEqual(grid.switchHidden, false);

  const geometry = layout.gridFor(ids.length, WIDE.width, WIDE.height);
  assert.ok(geometry.columns * geometry.rows >= ids.length,
    'the grid geometry must cover Share like any other tile');

  assert.strictEqual(layout.nextPinForClick(ids, null, 'share', true), 'share');
  assert.strictEqual(
    layout.planView(ids, layout.nextPinForClick(ids, null, 'share', true), true).stage,
    'share');

  // solo + Share：网格里点本地点自己上大窗，点 Share 回 Share；演讲按钮同样回 Share。
  // Solo plus share: clicking the local tile stages it, clicking Share returns to Share, and
  // the speaker button returns to Share as well.
  const solo = ['local', 'share'];
  assert.strictEqual(layout.nextPinForClick(solo, null, 'local', true), 'local');
  assert.strictEqual(layout.nextPinForClick(solo, null, 'share', true), 'share');
  assert.strictEqual(layout.nextPinForClick(solo, 'local', 'share', true), 'share');
  assert.strictEqual(layout.nextPinForClick(solo, 'share', 'share', true), 'share',
    'clicking Share while it is already on stage keeps it there for double-click zoom');
  assert.strictEqual(layout.nextPinForClick(solo, 'local', 'local', true), null,
    'clicking the pinned Member still unpins them to the grid');

  // 两人无共享时点哪格换谁上大窗的既有行为保持不动。
  // The existing two-person toggle without a share stays unchanged.
  const two = ['local', 'alice'];
  assert.strictEqual(layout.nextPinForClick(two, null, 'alice', false), 'local');
  assert.strictEqual(layout.nextPinForClick(two, null, 'local', false), 'local');
  assert.strictEqual(layout.nextPinForClick(two, 'local', 'alice', false), 'alice');
});

test('clicking the Share tile keeps Share on stage and promotes it from everywhere else', () => {
  // Share 已经在大窗时单击不改 Pinned（不跳网格），为双击放大留出稳定画面；Share 在底条
  // 或网格时单击把它提回大窗。其它窗格的点击规则不变。
  // With Share already on stage a click leaves the pin alone so double-click zoom has a
  // stable picture; Share in the strip or grid is promoted to the stage on one click. Other
  // tiles keep their click rules.
  const ids = ['local', 'alice', 'share'];
  assert.strictEqual(layout.nextPinForClick(ids, 'share', 'share', true), 'share');
  assert.strictEqual(layout.nextPinForClick(ids, 'alice', 'share', true), 'share');
  assert.strictEqual(layout.nextPinForClick(ids, null, 'share', true), 'share');

  assert.strictEqual(layout.nextPinForClick(ids, 'share', 'alice', true), 'alice',
    'clicking a member still puts that member on stage');
  assert.strictEqual(layout.nextPinForClick(ids, 'alice', 'alice', true), null,
    'clicking the pinned member still unpins back to the grid');
  assert.strictEqual(layout.nextPinForClick(ids, 'alice', 'local', true), 'local');
});

test('zooming a share stages it without disturbing the saved pin', () => {
  // 共享放大模式把共享画面铺满、隐藏底部小窗，但不改写用户原来的 Pin；退出后按原 Pin 恢复。
  // Zoom mode gives the stage to Share and hides the strip, without overwriting the user's pin,
  // so leaving restores the previous view.
  const ids = ['local', 'alice', 'share'];
  for (const pin of [null, 'alice', 'share']) {
    const zoomed = layout.planView(ids, pin, true, true);
    assert.strictEqual(zoomed.zoom, true);
    assert.strictEqual(zoomed.grid, false);
    assert.strictEqual(zoomed.stage, 'share');
    assert.deepStrictEqual(zoomed.strip, ['local', 'alice']);
    assert.strictEqual(zoomed.pip, false);
    assert.strictEqual(zoomed.pinned, pin, 'zoom must keep the saved pin untouched');
    assert.strictEqual(zoomed.switchHidden, false);
  }
  // 退出放大回到普通规则：Pin 的人都还在时照常由它上大窗。
  // Leaving zoom goes back to the ordinary rules: a pinned Member takes the stage again.
  assert.strictEqual(layout.planView(ids, 'alice', true, false).stage, 'alice');
  // 没有共享时放大标志不生效，仍走普通规则。
  // Without a share the zoom flag has no effect and ordinary rules apply.
  const noShare = layout.planView(ids, 'alice', false, true);
  assert.strictEqual(noShare.zoom, false);
  assert.strictEqual(noShare.stage, 'alice');
});

test('ending a share clears the pin and returns to the plain view', () => {
  // Share 结束时清掉共享期间看的那个人，不恢复共享开始前的 Pin；三人及以上回网格，两人回小窗。
  // Ending a share clears whoever was pinned during it and does not restore the pre-share pin;
  // three or more return to the grid and two return to the pip.
  assert.strictEqual(layout.pinnedOnShareChange('alice', 'bob', ''), null);
  assert.strictEqual(layout.pinnedOnShareChange('alice', '', ''), 'alice',
    'a snapshot without a share does not disturb an unrelated local pin');

  const three = layout.planView(['local', 'alice', 'bob'], null, false);
  assert.strictEqual(three.grid, true);
  assert.strictEqual(three.pinned, null);
  assert.strictEqual(three.switchHidden, false);

  const two = layout.planView(['local', 'alice'], null, false);
  assert.strictEqual(two.pip, true);
  assert.strictEqual(two.pinned, null);
  assert.strictEqual(two.switchHidden, true);
  assert.strictEqual(two.grid, false);
});

test('viewFor does not mutate its input', () => {
  // 输入是渲染层持有的数组；改动它会让下一次重排基于被污染的数据。
  // The input is the array the renderer holds; mutating it would poison the next relayout.
  const ids = ['local', 'alice'];
  layout.viewFor(ids, 'alice');
  layout.viewFor(ids, null);
  assert.deepStrictEqual(ids, ['local', 'alice']);
});

/* ---------------- 两份拷贝 ---------------- */

test('the CSS fallbacks match the constants', () => {
  // 比例与间隙在 layout.js 里定义，渲染层写进 CSS 自定义属性；CSS 里另有一份兜底默认值
  // （第一次重排之前那一帧要用）。两份拷贝迟早会对不上，而对不上的表现是「算好的几何排
  // 下去多出半行」，极难排查，所以这里直接读那份 CSS 把两边钉住。
  // The ratio and the gap are defined in layout.js and written out as CSS custom
  // properties; the CSS carries a second copy as the fallback for the frame before the
  // first relayout. Two copies drift apart eventually, and the symptom of drift is "the
  // geometry that was computed leaves half a row over", which is very hard to track down.
  // So this reads that CSS and pins the two sides together.
  const fs = require('node:fs');
  const path = require('node:path');
  const css = fs.readFileSync(
    path.join(__dirname, '..', '..', 'www', 'webroom', 'css', 'style.css'), 'utf8');

  const aspect = css.match(/--webroom-tile-aspect,\s*([0-9]+)\s*\/\s*([0-9]+)/);
  assert.ok(aspect, 'the CSS must carry a fallback for the tile aspect');
  assert.strictEqual(Number(aspect[1]) / Number(aspect[2]), layout.TILE_ASPECT,
    'the CSS aspect fallback and layout.js disagree');

  const gap = css.match(/--webroom-tile-gap,\s*([0-9]+)px/);
  assert.ok(gap, 'the CSS must carry a fallback for the tile gap');
  assert.strictEqual(Number(gap[1]), layout.TILE_GAP,
    'the CSS gap fallback and layout.js disagree');
});

test('the CSS pip size matches the constants', () => {
  // 画中画小窗的尺寸在 layout.js 里定义（首定位的钳位按它算舞台内的边界），CSS 里
  // 另有一份（.stage > .tile.pip-float 的 width 与 height），窗格真正显示成多大由
  // 那份说了算。小窗贴画面时右、下的内缩 16px 同样两份：CSS 的 right/bottom 是
  // 舞台角的停靠，layout.js 的内缩常量是贴画面的默认位与放不下的判定，对不上就是
  // 小窗离画面忽远忽近、或贴画面时探出画面一截。所以这里直接读那份 CSS 把尺寸与
  // 内缩都钉在一起。拖动路径不走这些常量——它量窗格的实际尺寸，没有第二份拷贝。
  // The floating pip's size is defined in layout.js (the first placement clamps against
  // it to stay inside the stage); the CSS carries a second copy (the width and height of
  // .stage > .tile.pip-float), and that copy decides how big the tile actually renders.
  // The 16px right/bottom inset is likewise in two places: the CSS's right/bottom docks
  // the pip on the stage corner, and layout.js's inset constant drives both the
  // picture-anchored default and the fits-or-not test, so drift would put the pip at an
  // odd distance from the picture or poke it past the picture's edge. So this reads that
  // CSS and pins the size and the inset together. The drag path does not read
  // these constants — it measures the tile, so it has no second copy.
  const fs = require('node:fs');
  const path = require('node:path');
  const css = fs.readFileSync(
    path.join(__dirname, '..', '..', 'www', 'webroom', 'css', 'style.css'), 'utf8');

  const rule = css.match(/\.stage\s*>\s*\.tile\.pip-float\s*\{([^}]*)\}/);
  assert.ok(rule, 'the CSS must size the floating pip');

  const width = rule[1].match(/(?:^|[\s;])width:\s*([0-9]+)px/);
  assert.ok(width, 'the pip rule must carry a width');
  assert.strictEqual(Number(width[1]), layout.PIP_W,
    'the CSS pip width and layout.js disagree');

  const height = rule[1].match(/(?:^|[\s;])height:\s*([0-9]+)px/);
  assert.ok(height, 'the pip rule must carry a height');
  assert.strictEqual(Number(height[1]), layout.PIP_H,
    'the CSS pip height and layout.js disagree');

  const right = rule[1].match(/(?:^|[\s;])right:\s*([0-9]+)px/);
  assert.ok(right, 'the pip rule must carry a right inset');
  assert.strictEqual(Number(right[1]), layout.PIP_INSET,
    'the CSS pip right inset and layout.js disagree');

  const bottom = rule[1].match(/(?:^|[\s;])bottom:\s*([0-9]+)px/);
  assert.ok(bottom, 'the pip rule must carry a bottom inset');
  assert.strictEqual(Number(bottom[1]), layout.PIP_INSET,
    'the CSS pip bottom inset and layout.js disagree');
});

test('the strip Share tile is the same size as an ordinary strip tile', () => {
  // 底条里 Share 格与普通摄像头小窗同尺寸（200×112），没有单独的加宽覆写；CSS 与
  // layout.js 只留一份尺寸，底条滚动计算也只用这一个宽度。
  // The strip's Share tile matches an ordinary camera strip tile (200x112) with no separate
  // wider override; CSS and layout.js keep one size and the strip scroll arithmetic uses
  // that single width.
  const fs = require('node:fs');
  const path = require('node:path');
  const css = fs.readFileSync(
    path.join(__dirname, '..', '..', 'www', 'webroom', 'css', 'style.css'), 'utf8');

  const base = Array.from(
    css.matchAll(/(?:^|\n)\.strip\s*>\s*\.tile\s*\{([^}]*)\}/g))
    .find(m => /(?:^|[\s;])width:/.test(m[1]));
  assert.ok(base, 'the CSS must size ordinary strip tiles');
  const baseWidth = base[1].match(/(?:^|[\s;])width:\s*([0-9]+)px/);
  assert.ok(baseWidth, 'the ordinary strip tile rule must carry a width');
  assert.strictEqual(Number(baseWidth[1]), layout.STRIP_TILE_W,
    'the CSS strip tile width and layout.js disagree');
  assert.strictEqual(layout.STRIP_TILE_W, 200,
    'ordinary strip tiles stay 200px wide');

  const baseHeight = base[1].match(/(?:^|[\s;])height:\s*([0-9]+)px/);
  assert.ok(baseHeight, 'the ordinary strip tile rule must carry a height');
  assert.strictEqual(Number(baseHeight[1]), 112,
    'ordinary strip tiles keep their 16:9 height of 112px');

  assert.strictEqual(layout.SHARE_STRIP_TILE_W, undefined,
    'the Share strip tile must not keep a separate width constant');
  const withoutComments = css.replace(/\/\*[\s\S]*?\*\//g, '');
  const shareOverrides = Array.from(
    withoutComments.matchAll(/([^{}]+)\{([^{}]*)\}/g))
    .filter(m => /\.strip(?![\w-])/.test(m[1]) &&
      /\.share-tile(?![\w-])/.test(m[1]));
  shareOverrides.forEach(m => {
    assert.ok(
      !/(?:^|[\s;])(width|height|flex|flex-basis|min-width|max-width|aspect-ratio)\s*:/.test(m[2]),
      'the Share strip tile must not override the ordinary strip tile size');
  });
});

test('fullscreen share rules are split per vendor pseudo-class', () => {
  // 各前缀各写一条规则：把不认识的伪类放进同一选择器列表会让整条规则被丢弃，
  // 所以标准与 webkit 前缀不能合在一条里，moz 与 ms 两组也要补齐。
  // One rule per prefix: an unrecognised pseudo-class in a selector list drops the
  // whole rule, so the standard and webkit-prefixed rules must stand alone and the
  // moz and ms prefixes need their own rules too.
  const fs = require('node:fs');
  const path = require('node:path');
  const css = fs.readFileSync(
    path.join(__dirname, '..', '..', 'www', 'webroom', 'css', 'style.css'), 'utf8');
  const pseudos = [':fullscreen', ':-webkit-full-screen', ':-moz-full-screen', ':-ms-fullscreen'];
  for (const pseudo of pseudos) {
    const escaped = pseudo.replace(/[-:]/g, '\\$&');
    const rule = css.match(new RegExp(
      `(?:^|\\n)\\.tile\\.share-tile${escaped}\\s*\\{([^}]*)\\}`));
    assert.ok(rule, `the CSS must carry a standalone .tile.share-tile${pseudo} rule`);
    assert.ok(/(?:^|[;\s])width:\s*100vw/.test(rule[1]),
      `the .tile.share-tile${pseudo} rule must fill the screen`);
  }
});

/* ---------------- 大窗按画面比例收缩 ---------------- */
/* ---------------- The stage tile shrinks to the picture ---------------- */

test('the big window shrinks a 16:9 picture inside a wide stage', () => {
  // 1280×720 的视口、侧栏收起时大窗可用区域是 1256×438：16:9 画面按高度收缩成
  // 778×438，两侧各留 239px 页面底色，画面完整不裁切。
  // With the viewport at 1280x720 and the column collapsed the stage area is
  // 1256x438: a 16:9 picture shrinks by height into 778x438, leaving 239px of
  // page background on each side, and the picture stays whole.
  const fit = layout.stageFitFor(1256, 438, 1280, 720);
  assert.strictEqual(fit.width, 778);
  assert.strictEqual(fit.height, 438);
});

test('the big window shrinks a portrait picture into a narrow column', () => {
  // 竖屏画面高大于宽：按高度收缩成 246×438 的窄条站在正中，整幅画面可见，
  // 不再被裁成中间一条。
  // A portrait picture is taller than wide: it shrinks by height into a narrow
  // 246x438 column standing in the middle, the whole picture visible instead of
  // a cropped strip.
  const fit = layout.stageFitFor(1256, 438, 720, 1280);
  assert.strictEqual(fit.width, 246);
  assert.strictEqual(fit.height, 438);
});

test('the big window shrinks a 16:10 picture', () => {
  // 非 16:9 的横屏同样按画面自身比例收缩：1280×800 的画面在大窗里是 700×438。
  // A non-16:9 landscape picture shrinks by its own ratio too: a 1280x800
  // picture becomes 700x438 on the stage.
  const fit = layout.stageFitFor(1256, 438, 1280, 800);
  assert.strictEqual(fit.width, 700);
  assert.strictEqual(fit.height, 438);
});

test('the big window falls back to 16:9 before the picture size is known', () => {
  // 画面尺寸未知（第一帧还没到，或摄像头关着、窗格里只剩占位首字母）时按 16:9 摆，
  // 拿到真实尺寸后再调整。任何一边为零都算未知。
  // With the picture size unknown (the first frame has not arrived, or the
  // camera is off and only the placeholder initials are left) the box is 16:9;
  // the real size adjusts it once it arrives. A zero on either side is unknown.
  for (const [pw, ph] of [[0, 0], [1280, 0], [0, 720]]) {
    const fit = layout.stageFitFor(1256, 438, pw, ph);
    assert.strictEqual(fit.width, 778, `picture ${pw}x${ph}`);
    assert.strictEqual(fit.height, 438, `picture ${pw}x${ph}`);
  }
});

test('an unmeasured stage still yields legal values', () => {
  // 可用区域还没量出来（宽或高为零）也不能抛：与网格几何的零尺寸兜底同一条规矩，
  // 给出合法的零值；渲染层看到非正数就不写尺寸，窗格退回撑满舞台的兜底规则。
  // An area that has not been measured yet (zero width or height) must not
  // throw either: the same rule as the grid geometry's zero-size fallback gives
  // legal zeros, and the renderer, seeing a non-positive number, writes no
  // size so the tile falls back to filling the stage.
  const fit = layout.stageFitFor(0, 0, 1280, 720);
  assert.ok(Number.isFinite(fit.width) && Number.isFinite(fit.height));
  assert.strictEqual(fit.width, 0);
  assert.strictEqual(fit.height, 0);
  const half = layout.stageFitFor(0, 438, 1280, 720);
  assert.strictEqual(half.width, 0);
  assert.strictEqual(half.height, 0);
});

test('a stage that matches the picture ratio is filled exactly', () => {
  // 区域与画面恰好等比：收缩结果就是区域本身，不多留一像素。
  // When the area matches the picture's ratio exactly the fit is the area
  // itself, without a pixel of slack.
  const fit = layout.stageFitFor(800, 450, 1280, 720);
  assert.strictEqual(fit.width, 800);
  assert.strictEqual(fit.height, 450);
});

test('a stage narrower than the picture caps the width', () => {
  // 舞台比画面更「瘦」时反过来按宽度收缩：400 宽的舞台给 16:9 画面 400×225，
  // 两个方向都居中。
  // When the stage is narrower than the picture's ratio the fit caps the width
  // instead: a 400-wide stage gives a 16:9 picture 400x225. Both axes center.
  const fit = layout.stageFitFor(400, 300, 1280, 720);
  assert.strictEqual(fit.width, 400);
  assert.strictEqual(fit.height, 225);
});

test('every stage fit keeps the picture ratio and stays inside the area', () => {
  // 性质：任何画面与任何可用区域下，盒子不超出区域、永远可见，且比例与画面一致
  // （取整最多让画面推算的高差 1px）。极端细长的画面也保住一个正数盒子。
  // Property: for any picture and any area the box stays inside the area, stays
  // visible, and keeps the picture's ratio (rounding may cost at most 1px on
  // the height the width implies). A pathologically thin picture still gets a
  // positive box.
  for (const [aw, ah, pw, ph] of [
    [1256, 438, 1280, 720], [1256, 438, 720, 1280], [1256, 438, 1280, 800],
    [936, 318, 1280, 720], [616, 198, 1280, 720], [400, 900, 720, 1280],
    [1896, 798, 1280, 720], [800, 450, 1280, 720], [240, 500, 720, 1280],
    [1256, 438, 10000, 1],
  ]) {
    const fit = layout.stageFitFor(aw, ah, pw, ph);
    assert.ok(fit.width > 0 && fit.height > 0,
      `${aw}x${ah} for ${pw}x${ph}: ${fit.width}x${fit.height} is not visible`);
    assert.ok(fit.width <= aw && fit.height <= ah,
      `${aw}x${ah} for ${pw}x${ph}: ${fit.width}x${fit.height} exceeds the area`);
    const impliedHeight = fit.width * ph / pw;
    assert.ok(Math.abs(impliedHeight - fit.height) <= 1,
      `${aw}x${ah} for ${pw}x${ph}: the ratio drifts past 1px`);
  }
});

test('the stage tile rule reads the sizes the renderer writes', () => {
  // 大窗尺寸由渲染层写成两个自定义属性，CSS 只在 .stage > .tile 这一条里消费：
  // 名字写岔了大窗就静默退回撑满，极难排查。这里直接读 CSS，钉住消费这一边；
  // 渲染层写属性的那一侧要整页跑起来才看得见，浏览器用例盖住它。
  // The stage size is written by the renderer as two custom properties and
  // consumed only by the .stage > .tile rule: a name that disagrees makes the
  // big window silently fall back to filling the stage, which is hard to spot.
  // This reads the CSS and pins the consuming side; the renderer's writing
  // side only shows with the whole page running, and the browser cases cover it.
  const fs = require('node:fs');
  const path = require('node:path');
  const css = fs.readFileSync(
    path.join(__dirname, '..', '..', 'www', 'webroom', 'css', 'style.css'), 'utf8');

  const rule = css.match(/(?:^|\n)\.stage\s*>\s*\.tile\s*\{([^}]*)\}/);
  assert.ok(rule, 'the CSS must size the stage tile');
  assert.ok(/var\(--webroom-stage-w,/.test(rule[1]),
    'the stage tile rule must read --webroom-stage-w');
  assert.ok(/var\(--webroom-stage-h,/.test(rule[1]),
    'the stage tile rule must read --webroom-stage-h');
});

test('a portrait tile shows the whole picture', () => {
  // 竖屏画面在窗格里完整显示：Tile 上的朝向标记把 video 的 object-fit 从 cover 换成 contain，
  // 不带标记的窗格保持 cover。标记类名在 client.js 与 CSS 两处各有一份，迟早对不上——
  // 对不上就是竖屏照旧被裁成中间一条。这里直接读那份 CSS，钉住 CSS 这一份；
  // client.js 里打标记的那一侧要整页跑起来才看得见，浏览器用例盖住它。
  // A picture taller than wide is shown whole: the orientation mark on the tile switches
  // the video's object-fit from cover to contain, and an unmarked tile keeps cover. The
  // mark's class name exists in client.js and in the CSS, and the two copies drift
  // eventually — drift puts portrait pictures back to a cropped middle strip. This
  // reads the CSS and pins that one copy; the client.js side that toggles the mark
  // only shows with the whole page running, and the browser cases cover it.
  const fs = require('node:fs');
  const path = require('node:path');
  const css = fs.readFileSync(
    path.join(__dirname, '..', '..', 'www', 'webroom', 'css', 'style.css'), 'utf8');

  const base = css.match(/(?:^|\n)\.tile video\s*\{([^}]*)\}/);
  assert.ok(base, 'the CSS must style the tile video');
  assert.ok(/(?:^|[\s;])object-fit:\s*cover/.test(base[1]),
    'an ordinary tile keeps cover');

  const portrait = css.match(/(?:^|\n)\.tile\.portrait video\s*\{([^}]*)\}/);
  assert.ok(portrait, 'the CSS must carry a portrait rule for the tile video');
  assert.ok(/(?:^|[\s;])object-fit:\s*contain/.test(portrait[1]),
    'a portrait tile uses contain');
});

/* ---------------- 两人房角落小窗的默认位 ---------------- */
/* ---------------- The two-person corner pip's default spot ---------------- */

test('the pip anchors to a 16:9 picture that fits it', () => {
  // 16:9 画面盒 778×438 居中在舞台里：小窗默认贴画面右下角，右、下各内缩 16px，
  // 左、上至少还各留 16px 画面，整个小窗落在画面上而不是页面底色上。
  // A 16:9 picture box of 778x438 centred in its stage: the pip's default spot
  // hugs the picture's bottom-right corner inset 16px on the right and the
  // bottom, keeps at least 16px of picture to its left and above, and sits
  // fully on the picture instead of the page background.
  const anchor = layout.pipAnchorFor(1256, 438, 239, 0, 778, 438);
  assert.ok(anchor, 'a picture that fits the pip anchors it');
  assert.strictEqual(anchor.x, 701);
  assert.strictEqual(anchor.y, 253);
});

test('a portrait picture too narrow for the pip returns to the stage corner', () => {
  // 竖屏画面盒只有 246 宽：装不下小窗再加两侧各 16px 边距，退回舞台右下角。返回
  // null，调用方不写内联定位，CSS 里的舞台角停靠原样生效。
  // A portrait picture box only 246 wide cannot hold the pip with a 16px margin
  // on each side, so the pip returns to the stage's bottom-right corner. The
  // null return tells the caller to write no inline position, and the CSS
  // stage-corner dock applies as is.
  assert.strictEqual(layout.pipAnchorFor(1256, 438, 505, 0, 246, 438), null);
});

test('the pip anchor threshold has no middle ground', () => {
  // 恰好 332×201 的画面盒装得下小窗（300 加两侧各 16、169 加上下各 16），贴画面；
  // 宽或高任一差 1px 都退回舞台角，没有中间态。
  // A picture box of exactly 332x201 fits the pip (300 plus 16 on each side,
  // 169 plus 16 above and below) and anchors it; one pixel short in either
  // direction returns to the stage corner, with nothing in between.
  const anchor = layout.pipAnchorFor(1256, 558, 200, 100, 332, 201);
  assert.ok(anchor, 'a 332x201 picture box anchors the pip');
  assert.strictEqual(anchor.x, 216);
  assert.strictEqual(anchor.y, 116);
  assert.strictEqual(layout.pipAnchorFor(1256, 558, 200, 100, 331, 201), null,
    'a box one pixel too narrow falls back');
  assert.strictEqual(layout.pipAnchorFor(1256, 558, 200, 100, 332, 200), null,
    'a box one pixel too short falls back');
});

test('an unmeasured picture or stage returns to the stage corner', () => {
  // 画面盒还没量出来（宽或高为零）就没有可贴的东西：退回舞台角。舞台本身没量出来
  // 也一样，与网格几何的零尺寸兜底同一条规矩。
  // With the picture box unmeasured (a zero width or height) there is nothing
  // to anchor to: the stage corner. An unmeasured stage is the same, the same
  // rule as the grid geometry's zero-size fallback.
  assert.strictEqual(layout.pipAnchorFor(1256, 558, 0, 0, 0, 0), null);
  assert.strictEqual(layout.pipAnchorFor(1256, 558, 132, 0, 0, 558), null);
  assert.strictEqual(layout.pipAnchorFor(0, 0, 0, 0, 778, 438), null);
});

/* ---------------- 常量 ---------------- */

test('the local preview identity is distinct from every seat id', () => {
  // 'local' 与座位号（数字字符串）不会撞。撞了的话本地预览会被当成远端座位。
  // 'local' cannot collide with a seat id (a numeric string). A collision would make the
  // local preview look like a remote seat.
  assert.ok(isNaN(Number('local')), "the local identity must not parse as a seat number");
});
