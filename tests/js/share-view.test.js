#!/usr/bin/env node
/*
 * 共享画面观看端纯函数单测：contain 后的画面尺寸、平移钳制、倍率夹紧、
 * 真全屏前缀方法选择。不需要浏览器。
 *
 *     node tests/js/share-view.test.js
 *
 * Unit tests for the share viewer's pure helpers: picture size after contain,
 * pan clamping, scale clamping, and real-fullscreen prefix method selection.
 * No browser required.
 *
 *     node tests/js/share-view.test.js
 */
'use strict';

const test = require('node:test');
const assert = require('node:assert');

const shareView = require('../../www/webroom/js/share-view.js');

test('16:9 画面在 16:9 格子里铺满，没有留白', () => {
  const size = shareView.pictureSize(320, 180, 640, 360);
  assert.deepStrictEqual(size, { width: 640, height: 360 });
});

test('竖屏画面在 16:9 格子里按高度放下，左右留白', () => {
  /* 180×320 放进 640×360：高度贴齐 360，宽度 360×180/320 = 202.5。
     A 180x320 picture in a 640x360 box: height fills 360, width is 202.5. */
  const size = shareView.pictureSize(180, 320, 640, 360);
  assert.strictEqual(size.height, 360);
  assert.strictEqual(size.width, 202.5);
});

test('更宽的画面在格子里按宽度放下，上下留白', () => {
  /* 1920×800 放进 640×360：宽度贴齐 640，高度 640×800/1920 = 266.6…。
     A 1920x800 picture in a 640x360 box: width fills 640, height is 640*800/1920. */
  const size = shareView.pictureSize(1920, 800, 640, 360);
  assert.strictEqual(size.width, 640);
  assert.ok(Math.abs(size.height - (640 * 800 / 1920)) < 1e-9);
});

test('画面尺寸未知时按格子盒计算，不猜比例', () => {
  const size = shareView.pictureSize(0, 0, 640, 360);
  assert.deepStrictEqual(size, { width: 640, height: 360 });
});

test('1 倍时铺满的画面不能平移', () => {
  const clamped = shareView.clampPan(1, 80, -40, 640, 360, 640, 360);
  assert.deepStrictEqual(clamped, { x: 0, y: 0 });
});

test('4 倍时铺满画面的平移上限是溢出的一半', () => {
  /* 640×360 放大 4 倍后，左右各能移 (2560-640)/2 = 960，上下 (1440-360)/2 = 540。
     At 4x a 640x360 filled picture can move 960px horizontally and 540px vertically. */
  const inside = shareView.clampPan(4, 100, -50, 640, 360, 640, 360);
  assert.deepStrictEqual(inside, { x: 100, y: -50 });
  const edge = shareView.clampPan(4, 2000, -2000, 640, 360, 640, 360);
  assert.deepStrictEqual(edge, { x: 960, y: -540 });
});

test('竖屏画面 1 倍时不能横移，4 倍时按实际画面宽度钳制', () => {
  /* 202.5×360 的竖屏画面放在 640×360 格子里：1 倍宽度小于格子，横向边界为 0；
     4 倍后画面宽 810，横向最多移 (810-640)/2 = 85。
     A 202.5x360 portrait picture in a 640x360 box cannot pan at 1x; at 4x the
     picture is 810 wide, so the horizontal bound is 85. */
  const atOne = shareView.clampPan(1, 50, 0, 640, 360, 202.5, 360);
  assert.strictEqual(atOne.x, 0);
  const atFour = shareView.clampPan(4, -200, 0, 640, 360, 202.5, 360);
  assert.strictEqual(atFour.x, -85);
});

test('倍率夹在 1 到 8 之间', () => {
  assert.strictEqual(shareView.clampScale(0.2), 1);
  assert.strictEqual(shareView.clampScale(4), 4);
  assert.strictEqual(shareView.clampScale(12), 8);
});

test('滚轮行模式每行按 33px 换算，像素模式原样', () => {
  assert.strictEqual(shareView.wheelDeltaPixels(-3, 1, 800), -99);
  assert.strictEqual(shareView.wheelDeltaPixels(2, 1, 800), 66);
  assert.strictEqual(shareView.wheelDeltaPixels(-100, 0, 800), -100);
});

test('滚轮页模式按一屏高度换算，没有视口高度时用 800px 兜底', () => {
  assert.strictEqual(shareView.wheelDeltaPixels(1, 2, 720), 720);
  assert.strictEqual(shareView.wheelDeltaPixels(-1, 2, 0), -800);
});

test('全屏请求优先用标准接口，没有时再走 webkit 前缀', () => {
  assert.strictEqual(
    shareView.requestMethod({
      requestFullscreen: function () {},
      webkitRequestFullscreen: function () {}
    }),
    'requestFullscreen'
  );
  assert.strictEqual(
    shareView.requestMethod({
      webkitRequestFullScreen: function () {}
    }),
    'webkitRequestFullScreen'
  );
  assert.strictEqual(shareView.requestMethod({}), '');
  assert.strictEqual(shareView.requestMethod(null), '');
});

test('全屏退出跟当前全屏元素所属的那组接口走', () => {
  const standardDoc = {
    fullscreenElement: {},
    exitFullscreen: function () {},
    webkitExitFullscreen: function () {}
  };
  assert.strictEqual(shareView.exitMethod(standardDoc), 'exitFullscreen');

  const webkit = {
    webkitFullscreenElement: {},
    exitFullscreen: function () {},
    webkitExitFullscreen: function () {}
  };
  assert.strictEqual(shareView.exitMethod(webkit), 'webkitExitFullscreen');

  const moz = {
    mozFullScreenElement: {},
    mozCancelFullScreen: function () {}
  };
  assert.strictEqual(shareView.exitMethod(moz), 'mozCancelFullScreen');
});
