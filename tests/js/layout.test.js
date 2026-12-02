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

const layout = require('../../www/webrtc_sfu/js/layout.js');

/* ---------------- 列数 ---------------- */

test('column count follows the ticket table', () => {
  // 票面逐条：1 人 1 列、2 人 2 列、3–4 人 2 列、5–6 人 3 列、7 人以上 3 列。
  // The ticket table, one row at a time.
  assert.strictEqual(layout.columnsFor(1), 1, '1 person is 1 column');
  assert.strictEqual(layout.columnsFor(2), 2, '2 people are 2 columns');
  assert.strictEqual(layout.columnsFor(3), 2, '3 people are still 2 columns');
  assert.strictEqual(layout.columnsFor(4), 2, '4 people are 2 columns');
  assert.strictEqual(layout.columnsFor(5), 3, '5 people are 3 columns');
  assert.strictEqual(layout.columnsFor(6), 3, '6 people are 3 columns');
  assert.strictEqual(layout.columnsFor(7), 3, '7 people are 3 columns');
  assert.strictEqual(layout.columnsFor(9), 3, '9 people are still 3 columns, never 4');
});

test('column count never returns zero', () => {
  // 空房间也要有一个合法几何：0 列会让 grid-template-columns 变成非法值，整块塌陷。
  // An empty room still needs a legal geometry: zero columns makes grid-template-columns
  // invalid and the whole thing collapses.
  assert.strictEqual(layout.columnsFor(0), 1);
  assert.strictEqual(layout.gridFor(0).columns, 1);
  assert.strictEqual(layout.gridFor(0).rows, 1);
});

/* ---------------- 行数 ---------------- */

test('row count rounds up so no tile is lost', () => {
  // 关键性质：columns * rows 必须 >= 人数，否则有窗格排不进网格、溢出或被压成 0 高。
  // The property that matters: columns * rows must cover the count, or a tile overflows or
  // is squeezed to zero height.
  for (let count = 0; count <= 20; count++) {
    const g = layout.gridFor(count);
    assert.ok(g.columns * g.rows >= Math.max(1, count),
      `${count} people need columns*rows >= count, got ${g.columns}x${g.rows}`);
  }
});

test('grid geometry for every occupancy from 1 to 9', () => {
  // 票面要求的「各人数下的列数与行数」逐条固定下来。写成表而不是重算，因为这里要固定
  // 的是行为，不是公式。
  // The ticket's "columns and rows at every occupancy", pinned as a table rather than
  // recomputed: what is being fixed is the behaviour, not the formula.
  const expected = {
    1: [1, 1, 0],
    2: [2, 1, 0],
    3: [2, 2, 1],
    4: [2, 2, 0],
    5: [3, 2, 1],
    6: [3, 2, 0],
    7: [3, 3, 2],
    8: [3, 3, 1],
    9: [3, 3, 0],
  };

  for (const count of Object.keys(expected)) {
    const [columns, rows, emptySlots] = expected[count];
    const g = layout.gridFor(Number(count));
    assert.deepStrictEqual(
      { columns: g.columns, rows: g.rows, emptySlots: g.emptySlots },
      { columns, rows, emptySlots },
      `${count} people`);
  }
});

/* ---------------- 三种点击 ---------------- */

test('clicking a grid tile pins it and sends the rest to the strip', () => {
  // 未 pin 时点某个窗格：它进主舞台，其余进胶片条。
  // With nothing pinned, clicking a tile puts it on the stage and the rest in the strip.
  assert.strictEqual(layout.nextPinned(null, 'alice'), 'alice');

  const view = layout.viewFor(['local', 'alice', 'bob'], layout.nextPinned(null, 'alice'));
  assert.strictEqual(view.pinned, 'alice');
  assert.strictEqual(view.stage, 'alice');
  assert.deepStrictEqual(view.strip, ['local', 'bob']);
  assert.strictEqual(view.grid, false, 'pinned means the plain grid is gone');
});

test('clicking the stage unpins back to the grid', () => {
  // 点主舞台还原。主舞台只有一个，点它没有第二种解释。
  // Clicking the stage unpins. There is one stage and clicking it has no other reading.
  assert.strictEqual(layout.nextPinned('alice', 'alice'), null);

  const view = layout.viewFor(['local', 'alice', 'bob'], null);
  assert.strictEqual(view.pinned, null);
  assert.strictEqual(view.stage, null);
  assert.strictEqual(view.grid, true);
  assert.deepStrictEqual(view.strip, ['local', 'alice', 'bob'],
    'unpinned puts everyone back in the grid, none in a strip');
});

test('clicking a strip tile swaps the stage and keeps the rest in the strip', () => {
  // 点胶片条里的另一个窗格：主舞台换成它，其余仍留在胶片条 —— 原主舞台也要回到胶片条。
  // Clicking another strip tile swaps the stage; everything else stays in the strip,
  // the previous stage included.
  assert.strictEqual(layout.nextPinned('alice', 'bob'), 'bob');

  const view = layout.viewFor(['local', 'alice', 'bob'], layout.nextPinned('alice', 'bob'));
  assert.strictEqual(view.stage, 'bob');
  assert.deepStrictEqual(view.strip, ['local', 'alice'],
    'the previous stage returns to the strip');
});

test('the strip never contains the stage tile', () => {
  // 所有人数、所有点击下都要成立，否则同一个窗格会同时出现在主舞台与胶片条里。
  // Must hold at every occupancy for every click, or one tile appears on the stage and in
  // the strip at once.
  for (let count = 1; count <= 9; count++) {
    const ids = [];
    for (let i = 0; i < count; i++) ids.push(i === 0 ? 'local' : 'seat' + i);

    for (const target of ids) {
      const view = layout.viewFor(ids, target);
      assert.ok(!view.strip.includes(view.stage),
        `${count} people, stage ${view.stage}: the strip must not contain the stage`);
      assert.strictEqual(view.strip.length + 1, count,
        `${count} people, stage ${view.stage}: stage + strip must cover everyone`);
    }
  }
});

/* ---------------- 被 pin 者离开 ---------------- */

test('a departed pinned tile falls back to the grid', () => {
  // 票面：「被 pin 的人离开时自动还原为网格，不留空主舞台」。
  // 落点在 viewFor：pinned 不在可见集合里就等于没有 pin。
  // "Unpin when the pinned person leaves, leaving no empty stage." It lands in viewFor:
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

test('pinning the only tile still works and leaves an empty strip', () => {
  // 单人房间里点自己：主舞台有内容，胶片条为空。渲染层因此必须能处理空胶片条的布局，
  // 不能假设它至少有一个元素。
  // A one-person room pinned on itself: a stage with content and an empty strip. The
  // renderer must therefore handle an empty strip rather than assuming one element.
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

test('a newly pinned strip id moves to the front and the rest keep their order', () => {
  // 图钉是显示顺序，不是另一套成员关系。新钉的排到最前，没钉的仍按调用方原来的顺序。
  // The pin is a display order, not a second membership. The newly pinned id leads; the
  // unpinned ids stay in the caller's order.
  assert.deepStrictEqual(
    layout.orderStrip(['local', 'bob', 'carol', 'dave'], ['carol']),
    ['carol', 'local', 'bob', 'dave']
  );
});

test('unpinning restores the caller order', () => {
  // 取消固定就是不再把这个 id 放进前置列表，底条回到原来的顺序。
  // Unpinning is an empty front list: the strip returns to the caller's order.
  assert.deepStrictEqual(
    layout.orderStrip(['local', 'bob', 'carol'], []),
    ['local', 'bob', 'carol']
  );
});

test('a front id that is not in the strip is ignored', () => {
  // 被钉的人可能已经离开底条（比如换成了大窗）。不在底条里的 id 不能占一个空位。
  // The pinned person may have left the strip (they took the stage). An id absent from
  // the strip must not leave an empty slot.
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

test('viewFor does not mutate its input', () => {
  // 输入是渲染层持有的数组；改动它会让下一次重排基于被污染的数据。
  // The input is the array the renderer holds; mutating it would poison the next relayout.
  const ids = ['local', 'alice'];
  layout.viewFor(ids, 'alice');
  layout.viewFor(ids, null);
  assert.deepStrictEqual(ids, ['local', 'alice']);
});

/* ---------------- 常量 ---------------- */

test('the local preview identity is distinct from every seat id', () => {
  // 'local' 与座位号（数字字符串）不会撞。撞了的话本地预览会被当成远端座位。
  // 'local' cannot collide with a seat id (a numeric string). A collision would make the
  // local preview look like a remote seat.
  assert.ok(isNaN(Number('local')), "the local identity must not parse as a seat number");
});
