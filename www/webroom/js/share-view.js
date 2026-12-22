/*
 * 共享画面观看端：真全屏、缩放平移与触屏手势。
 *
 * 纯函数（contain 画面尺寸、平移钳制、倍率夹紧、全屏前缀选择）不碰页面会话，
 * Node 能直接 require。运行时要读写共享格上的倍率与平移，并请求浏览器全屏；
 * 网页全屏兜底、侧栏和悬浮层按钮仍由 client.js 处理，通过 attach 传入回调。
 *
 * Share viewer: real fullscreen, zoom/pan and touch gestures.
 *
 * Pure helpers (contained picture size, pan clamp, scale clamp, fullscreen prefix
 * selection) do not touch the page session, so Node can require them. Runtime code
 * reads and writes scale and pan on the share tile and asks the browser for
 * fullscreen; page fullscreen fallback, the sidebar and overlay buttons stay in
 * client.js and arrive through attach callbacks.
 */
(function (root, factory) {
  'use strict';
  var api = factory();
  if (typeof module === 'object' && module.exports) {
    module.exports = api;
  } else {
    root.WebRoomShareView = api;
  }
})(typeof self !== 'undefined' ? self : this, function () {
  'use strict';

  /* 共享画面缩放平移：双击在点击处步进 4 倍或复位、上限 8 倍、有界平移这三条
     照 Nextcloud Talk；滚轮灵敏度、双击 tap 的时间/距离阈值与拖拽阈值是这里
     选定的手势参数。 */
  /* Share zoom/pan: the click-point 4x double-click step/reset, the 8x cap and
     bounded panning follow Nextcloud Talk; the wheel sensitivity, double-tap
     time/distance thresholds and the drag threshold are gesture parameters chosen
     here. */
  var ZOOM_MIN = 1;
  var ZOOM_MAX = 8;
  var ZOOM_DOUBLE_CLICK_SCALE = 4;
  var ZOOM_WHEEL_SENSITIVITY = 0.0015;
  /* 滚轮事件按 deltaMode 换算成像素：行模式一行按 33px 算（像素模式一格约 100px，
     三行正好是这个量级），页模式按一屏高度，取不到视口高度时用 800px；像素模式与
     未知模式原样返回。 */
  /* Wheel events are normalised to pixels by deltaMode: a line counts as 33px
     (pixel-mode notches are about 100px, so three lines match that), a page as one
     viewport height and 800px when no viewport height is available; pixel and unknown
     modes pass through unchanged. */
  var ZOOM_WHEEL_LINE_PIXELS = 33;
  var ZOOM_WHEEL_PAGE_FALLBACK = 800;
  var ZOOM_DRAG_THRESHOLD = 5;
  var ZOOM_DOUBLE_TAP_MS = 350;
  var ZOOM_DOUBLE_TAP_DISTANCE = 30;
  /* 触屏双击 tap 由页面自己识别；浏览器随后仍可能补发兼容鼠标的 dblclick，
     这段时间内忽略它，保证一次双 tap 只切换一次。 */
  /* A touch double tap is recognised by the page itself; browsers may still emit a
     compatibility mouse dblclick right after it, so ignore that for this window and
     let one double tap toggle exactly once. */
  var TOUCH_MOUSE_GUARD_MS = 700;

  /* 浏览器真全屏的供应商前缀表：状态读取、请求/退出方法、能力开关与两类事件名都从
     这一张表派生，标准接口排在最前，随后 webkit / moz / ms。 */
  /* Vendor-prefixed fullscreen surfaces in one table: state reads, request/exit
     methods, the capability flag and both event families all derive from it; the
     standard API comes first, then webkit / moz / ms. */
  var FULLSCREEN_VENDORS = [
    {
      elements: ['fullscreenElement'],
      request: ['requestFullscreen'],
      exit: ['exitFullscreen'],
      enabled: 'fullscreenEnabled',
      change: 'fullscreenchange',
      error: 'fullscreenerror'
    },
    {
      elements: ['webkitFullscreenElement', 'webkitCurrentFullScreenElement'],
      request: ['webkitRequestFullscreen', 'webkitRequestFullScreen'],
      exit: ['webkitExitFullscreen', 'webkitCancelFullScreen'],
      enabled: 'webkitFullscreenEnabled',
      change: 'webkitfullscreenchange',
      error: 'webkitfullscreenerror'
    },
    {
      elements: ['mozFullScreenElement'],
      request: ['mozRequestFullScreen'],
      exit: ['mozCancelFullScreen'],
      enabled: 'mozFullScreenEnabled',
      change: 'mozfullscreenchange',
      error: 'mozfullscreenerror'
    },
    {
      elements: ['msFullscreenElement'],
      request: ['msRequestFullscreen'],
      exit: ['msExitFullscreen'],
      enabled: 'msFullscreenEnabled',
      change: 'MSFullscreenChange',
      error: 'MSFullscreenError'
    }
  ];
  var FULLSCREEN_CHANGE_EVENTS = FULLSCREEN_VENDORS.map(function (vendor) {
    return vendor.change;
  });
  var FULLSCREEN_ERROR_EVENTS = FULLSCREEN_VENDORS.map(function (vendor) {
    return vendor.error;
  });

  var callbacks = null;
  var listenersBound = false;
  var fullscreenPendingCleanup = null;

  function currentDocument(doc) {
    if (doc) return doc;
    if (typeof document !== 'undefined') return document;
    return null;
  }

  function pictureSize(videoWidth, videoHeight, boxWidth, boxHeight) {
    var contentWidth = boxWidth;
    var contentHeight = boxHeight;
    if (videoWidth > 0 && videoHeight > 0 && boxWidth > 0 && boxHeight > 0) {
      var videoAspect = videoWidth / videoHeight;
      if (videoAspect > boxWidth / boxHeight) {
        contentWidth = boxWidth;
        contentHeight = boxWidth / videoAspect;
      } else {
        contentHeight = boxHeight;
        contentWidth = boxHeight * videoAspect;
      }
    }
    return { width: contentWidth, height: contentHeight };
  }

  function clampPan(scale, x, y, boxWidth, boxHeight, contentWidth, contentHeight) {
    var maxX = Math.max(0, (scale * contentWidth - boxWidth) / 2);
    var maxY = Math.max(0, (scale * contentHeight - boxHeight) / 2);
    var cx = Math.max(-maxX, Math.min(maxX, x));
    var cy = Math.max(-maxY, Math.min(maxY, y));
    /* 边界为 0 时 Math.max(-0, …) 会留下 -0，对外统一成 0。 */
    /* When the bound is 0, Math.max(-0, …) can leave -0; report 0 instead. */
    return {
      x: cx === 0 ? 0 : cx,
      y: cy === 0 ? 0 : cy
    };
  }

  function clampScale(scale) {
    return Math.max(ZOOM_MIN, Math.min(ZOOM_MAX, scale));
  }

  function wheelDeltaPixels(deltaY, deltaMode, pageHeight) {
    if (deltaMode === 1) return deltaY * ZOOM_WHEEL_LINE_PIXELS;
    if (deltaMode === 2) {
      return deltaY * (pageHeight > 0 ? pageHeight : ZOOM_WHEEL_PAGE_FALLBACK);
    }
    return deltaY;
  }

  function firstMethod(target, names) {
    if (!target) return '';
    for (var i = 0; i < names.length; i++) {
      if (typeof target[names[i]] === 'function') return names[i];
    }
    return '';
  }

  function vendorWithElement(doc) {
    doc = currentDocument(doc);
    if (!doc) return null;
    for (var i = 0; i < FULLSCREEN_VENDORS.length; i++) {
      var names = FULLSCREEN_VENDORS[i].elements;
      for (var j = 0; j < names.length; j++) {
        if (doc[names[j]]) return FULLSCREEN_VENDORS[i];
      }
    }
    return null;
  }

  function fullscreenElement(doc) {
    var vendor = vendorWithElement(doc);
    if (!vendor) return null;
    doc = currentDocument(doc);
    for (var i = 0; i < vendor.elements.length; i++) {
      if (doc[vendor.elements[i]]) return doc[vendor.elements[i]];
    }
    return null;
  }

  function requestMethod(element) {
    if (!element) return '';
    for (var i = 0; i < FULLSCREEN_VENDORS.length; i++) {
      var method = firstMethod(element, FULLSCREEN_VENDORS[i].request);
      if (method) return method;
    }
    return '';
  }

  function exitMethod(doc) {
    /* 现代浏览器通常有标准 document.exitFullscreen，但旧 Safari 等只用前缀接口，
       没有标准方法；按当前全屏元素来自哪组接口选退出入口，再逐组兜底。 */
    /* Modern browsers usually expose the standard document.exitFullscreen, but older
       Safari and similar only ship a prefixed API; pick the exit entry from the group
       that supplied the active fullscreen element, then fall back group by group. */
    doc = currentDocument(doc);
    if (!doc) return '';
    var active = vendorWithElement(doc);
    if (active) {
      var method = firstMethod(doc, active.exit);
      if (method) return method;
    }
    for (var i = 0; i < FULLSCREEN_VENDORS.length; i++) {
      var fallback = firstMethod(doc, FULLSCREEN_VENDORS[i].exit);
      if (fallback) return fallback;
    }
    return '';
  }

  function fullscreenDisabled(doc) {
    doc = currentDocument(doc);
    if (!doc) return false;
    for (var i = 0; i < FULLSCREEN_VENDORS.length; i++) {
      if (doc[FULLSCREEN_VENDORS[i].enabled] === false) return true;
    }
    return false;
  }

  function tileOf() {
    return callbacks && typeof callbacks.getTile === 'function' ? callbacks.getTile() : null;
  }

  function log(level, event, detail) {
    if (callbacks && typeof callbacks.log === 'function') callbacks.log(level, event, detail);
  }

  function fallbackToPageZoom() {
    if (callbacks && typeof callbacks.fallbackToPageZoom === 'function') callbacks.fallbackToPageZoom();
  }

  function paintButton() {
    if (callbacks && typeof callbacks.paintButton === 'function') callbacks.paintButton();
  }

  function isFullscreen() {
    var tile = tileOf();
    if (!tile || !tile.element) return false;
    var active = fullscreenElement();
    return !!(active && (active === tile.element || tile.element.contains(active)));
  }

  function exitFullscreenIfOwned() {
    if (!isFullscreen()) return;
    var doc = currentDocument();
    var method = exitMethod(doc);
    if (!method) return;
    try {
      var result = doc[method]();
      if (result && typeof result.then === 'function') result.catch(function () {});
    } catch (err) {
      log('warn', 'share fullscreen exit failed', { message: err && err.message });
    }
  }

  function requestFullscreen() {
    var tile = tileOf();
    if (!tile || !tile.element) return;
    var method = requestMethod(tile.element);
    if (!method || fullscreenDisabled()) {
      /* 没有可用的全屏入口或浏览器明确说全屏被禁用：退回网页全屏。 */
      /* No usable fullscreen entry or the browser says fullscreen is disabled: fall back
         to page fullscreen. */
      fallbackToPageZoom();
      return;
    }
    if (fullscreenPendingCleanup) fullscreenPendingCleanup();
    var finished = false;
    var doc = currentDocument();
    function cleanup() {
      FULLSCREEN_ERROR_EVENTS.forEach(function (type) {
        doc.removeEventListener(type, onError);
      });
      FULLSCREEN_CHANGE_EVENTS.forEach(function (type) {
        doc.removeEventListener(type, onFullscreenChange);
      });
      if (fullscreenPendingCleanup === cleanup) fullscreenPendingCleanup = null;
    }
    function fail() {
      if (finished) return;
      finished = true;
      cleanup();
      if (tileOf() !== tile) return;
      /* 旧前缀接口没有 Promise 时靠 fullscreenerror（及厂商前缀事件）告知失败：
         和拒绝、同步抛错一样退回网页全屏兜底。 */
      /* Legacy prefixed APIs without a Promise report failure through fullscreenerror
         (and the prefixed events): fall back to page fullscreen like a rejection or a
         synchronous throw does. */
      log('warn', 'share fullscreen error event', {});
      fallbackToPageZoom();
    }
    function onError() {
      fail();
    }
    function onFullscreenChange() {
      if (finished) return;
      if (tileOf() !== tile) {
        finished = true;
        cleanup();
        return;
      }
      if (isFullscreen()) {
        finished = true;
        cleanup();
      }
    }
    FULLSCREEN_ERROR_EVENTS.forEach(function (type) {
      doc.addEventListener(type, onError);
    });
    FULLSCREEN_CHANGE_EVENTS.forEach(function (type) {
      doc.addEventListener(type, onFullscreenChange);
    });
    fullscreenPendingCleanup = cleanup;
    var result;
    try {
      result = tile.element[method]();
    } catch (err) {
      log('warn', 'share fullscreen request failed', { message: err && err.message });
      finished = true;
      cleanup();
      fallbackToPageZoom();
      return;
    }
    if (result && typeof result.then === 'function') {
      result.then(function () {
        if (finished) return;
        finished = true;
        cleanup();
        if (tileOf() !== tile) return;
        paintButton();
      }, function (err) {
        if (finished) return;
        finished = true;
        cleanup();
        if (tileOf() !== tile) return;
        log('warn', 'share fullscreen rejected', { message: err && err.message });
        /* 浏览器拒绝（例如嵌在 iframe 里没有 allowfullscreen）：退回网页全屏兜底。 */
        /* The browser refused (for example an iframe without allowfullscreen): fall back
           to page fullscreen. */
        fallbackToPageZoom();
      });
    } else {
      if (isFullscreen()) {
        finished = true;
        cleanup();
      }
      paintButton();
    }
  }

  /* 缩放状态是「倍率 + 相对中心的平移像素」，以 CSS transform 落在共享 video 节点上。
     平移边界按 object-fit: contain 后实际画面尺寸与元素盒算：画面内容不会被拖到
     完全离开可视区；非 16:9 内容有留白，边界比元素盒窄。 */
  /* Zoom state is "scale plus translation in pixels from the centre", applied as a CSS
     transform on the share video node. Pan bounds use the actual picture size after
     object-fit: contain and the element box: picture content can never be dragged
     completely out of view, and non-16:9 content's letterboxing narrows the bounds
     relative to the element box. */
  function tileBox(tile) {
    var video = tile.video;
    var width = video ? (video.clientWidth || 0) : 0;
    var height = video ? (video.clientHeight || 0) : 0;
    if ((!width || !height) && tile.element) {
      var rect = tile.element.getBoundingClientRect();
      width = rect.width;
      height = rect.height;
    }
    var content = pictureSize(
      video ? video.videoWidth : 0,
      video ? video.videoHeight : 0,
      width,
      height
    );
    return { width: width, height: height, content: content };
  }

  function clampTilePan(tile, scale, x, y) {
    var box = tileBox(tile);
    return clampPan(scale, x, y, box.width, box.height, box.content.width, box.content.height);
  }

  function applyTransform(eased) {
    var tile = tileOf();
    if (!tile) return;
    var video = tile.video;
    if (!video) return;
    var scale = tile.zoomScale || 1;
    var clamped = clampTilePan(tile, scale, tile.zoomX || 0, tile.zoomY || 0);
    tile.zoomX = clamped.x;
    tile.zoomY = clamped.y;
    if (video.classList) video.classList.toggle('share-zoom-ease', !!eased);
    if (scale === 1 && clamped.x === 0 && clamped.y === 0) {
      video.style.transform = 'none';
    } else {
      video.style.transform = 'translate(' + clamped.x + 'px, ' +
        clamped.y + 'px) scale(' + scale + ')';
    }
  }

  function resetZoom() {
    var tile = tileOf();
    if (!tile) return;
    tile.zoomScale = 1;
    tile.zoomX = 0;
    tile.zoomY = 0;
    tile.zoomDrag = null;
    tile.zoomPinch = null;
    tile.zoomLastTap = null;
    if (tile.zoomSuppressTimer) {
      clearTimeout(tile.zoomSuppressTimer);
      tile.zoomSuppressTimer = null;
    }
    if (tile.element) delete tile.element.dataset.dragged;
    applyTransform(false);
  }

  function zoomAt(clientX, clientY, nextScale, eased) {
    var tile = tileOf();
    if (!tile) return;
    var scale = tile.zoomScale || 1;
    var target = clampScale(nextScale);
    if (target <= ZOOM_MIN) {
      tile.zoomScale = 1;
      tile.zoomX = 0;
      tile.zoomY = 0;
      applyTransform(eased);
      return;
    }
    if (Math.abs(target - scale) < 1e-6) return;
    var rect = tile.element.getBoundingClientRect();
    var px = clientX - (rect.left + rect.width / 2);
    var py = clientY - (rect.top + rect.height / 2);
    var tx = tile.zoomX || 0;
    var ty = tile.zoomY || 0;
    var ratio = target / scale;
    var nx = px - (px - tx) * ratio;
    var ny = py - (py - ty) * ratio;
    var clamped = clampTilePan(tile, target, nx, ny);
    tile.zoomScale = target;
    tile.zoomX = clamped.x;
    tile.zoomY = clamped.y;
    applyTransform(eased);
  }

  function toggleZoomAt(clientX, clientY) {
    var tile = tileOf();
    if (!tile) return;
    if ((tile.zoomScale || 1) > ZOOM_MIN) {
      tile.zoomScale = 1;
      tile.zoomX = 0;
      tile.zoomY = 0;
      applyTransform(true);
      return;
    }
    zoomAt(clientX, clientY, ZOOM_DOUBLE_CLICK_SCALE, true);
  }

  function setPan(x, y, eased) {
    var tile = tileOf();
    if (!tile) return;
    var clamped = clampTilePan(tile, tile.zoomScale || 1, x, y);
    tile.zoomX = clamped.x;
    tile.zoomY = clamped.y;
    applyTransform(eased);
  }

  /* 拖拽超过阈值后的点击必须被吃掉，否则底条里的 Share 会被这次拖拽顺带提回大窗。
     标记除了被下一次点击消费，还在下一轮任务清掉：触屏拖动已经被 preventDefault 时
     浏览器通常不会再合成 click，标记不能留到之后的独立 tap 把那次点击吞掉。 */
  /* A click after a drag past the threshold has to be swallowed, or dragging Share in
     the strip would incidentally promote it. Besides being consumed by the next click,
     the flag clears on the next task: a preventDefault-ed touch drag usually synthesizes
     no click, and a stale flag must not swallow a later independent tap. */
  function suppressFollowingTileClick(element) {
    if (!element) return;
    element.dataset.dragged = '1';
    var tile = tileOf();
    if (!tile) return;
    if (tile.zoomSuppressTimer) clearTimeout(tile.zoomSuppressTimer);
    tile.zoomSuppressTimer = setTimeout(function () {
      tile.zoomSuppressTimer = null;
      if (element.dataset.dragged === '1') delete element.dataset.dragged;
    }, 0);
  }

  function touchDistance(a, b) {
    var dx = a.clientX - b.clientX;
    var dy = a.clientY - b.clientY;
    return Math.sqrt(dx * dx + dy * dy);
  }

  function touchMidpoint(a, b, rect) {
    return {
      x: (a.clientX + b.clientX) / 2 - (rect.left + rect.width / 2),
      y: (a.clientY + b.clientY) / 2 - (rect.top + rect.height / 2)
    };
  }

  /* 拖拽的阈值与平移换算在这里统一处理，指针拖拽和单指触摸拖拽共用一份。 */
  /* The drag threshold and pan update live here once, shared by pointer drags and
     one-finger touch drags. */
  function advanceDrag(drag, clientX, clientY) {
    var dx = clientX - drag.x0;
    var dy = clientY - drag.y0;
    if (drag.lastX !== undefined) {
      drag.lastX = clientX;
      drag.lastY = clientY;
    }
    if (!drag.moved && Math.abs(dx) + Math.abs(dy) > ZOOM_DRAG_THRESHOLD) {
      drag.moved = true;
    }
    if (!drag.moved) return false;
    setPan(drag.tx0 + dx, drag.ty0 + dy, false);
    return true;
  }

  function wireGestures(tile, element) {
    var lastTouchDoubleTapAt = 0;

    function gestureAllowed(event) {
      if (tileOf() !== tile) return false;
      /* 手势起点落在悬浮层上的一律忽略：点停止、画质、录制、静音不触发缩放。 */
      /* A gesture starting on the hover overlay is ignored: stop, quality, record and
         mute clicks never turn into zoom gestures. */
      if (event.target && event.target.closest &&
          event.target.closest('.share-overlay')) return false;
      return true;
    }

    element.addEventListener('dblclick', function (event) {
      if (!gestureAllowed(event)) return;
      /* 触屏双 tap 已由 touchend 处理，忽略随后可能合成的鼠标 dblclick。 */
      /* Touch double taps are handled at touchend; ignore the compatibility mouse
         dblclick a browser may synthesize afterwards. */
      if (Date.now() - lastTouchDoubleTapAt < TOUCH_MOUSE_GUARD_MS) return;
      event.preventDefault();
      toggleZoomAt(event.clientX, event.clientY);
    });

    element.addEventListener('wheel', function (event) {
      if (!gestureAllowed(event)) return;
      event.preventDefault();
      var scale = tile.zoomScale || 1;
      /* 行/页模式的滚轮先换算成像素，否则 Firefox 真实鼠标滚轮几乎不缩放。 */
      /* Line/page wheel events are converted to pixels first; otherwise a real
         Firefox mouse wheel barely zooms. */
      var pageHeight = (typeof window !== 'undefined' && window.innerHeight) || 0;
      var pixels = wheelDeltaPixels(event.deltaY, event.deltaMode, pageHeight);
      var factor = Math.exp(-pixels * ZOOM_WHEEL_SENSITIVITY);
      var clamped = clampScale(scale * factor);
      zoomAt(event.clientX, event.clientY, clamped, false);
    }, { passive: false });

    element.addEventListener('pointerdown', function (event) {
      if (!gestureAllowed(event)) return;
      if (event.pointerType === 'touch') return;
      if (event.button !== undefined && event.button !== 0) return;
      if ((tile.zoomScale || 1) <= ZOOM_MIN) return;
      tile.zoomDrag = {
        source: 'pointer',
        pointerId: event.pointerId,
        x0: event.clientX,
        y0: event.clientY,
        tx0: tile.zoomX || 0,
        ty0: tile.zoomY || 0,
        moved: false,
        element: element
      };
      try { element.setPointerCapture(event.pointerId); } catch (err) {}
    });

    function beginPinch(touches) {
      var a = touches[0];
      var b = touches[1];
      if (!a || !b) return;
      var rect = element.getBoundingClientRect();
      var mid = touchMidpoint(a, b, rect);
      var scale = tile.zoomScale || 1;
      var tx = tile.zoomX || 0;
      var ty = tile.zoomY || 0;
      var dist = touchDistance(a, b);
      if (!(dist > 0)) dist = 1;
      tile.zoomPinch = {
        dist: dist,
        scale: scale,
        anchorX: (mid.x - tx) / scale,
        anchorY: (mid.y - ty) / scale,
        moved: false
      };
      tile.zoomDrag = null;
      tile.zoomLastTap = null;
    }

    element.addEventListener('touchstart', function (event) {
      if (!gestureAllowed(event)) return;
      var touches = event.touches || [];
      if (touches.length >= 2) {
        if (event.cancelable) event.preventDefault();
        beginPinch(touches);
        return;
      }
      if (touches.length === 1) {
        var touch = touches[0];
        tile.zoomPinch = null;
        tile.zoomDrag = {
          source: 'touch',
          touchId: touch.identifier,
          x0: touch.clientX,
          y0: touch.clientY,
          lastX: touch.clientX,
          lastY: touch.clientY,
          tx0: tile.zoomX || 0,
          ty0: tile.zoomY || 0,
          moved: false
        };
      }
    }, { passive: false });

    element.addEventListener('touchmove', function (event) {
      if (!gestureAllowed(event)) return;
      var touches = event.touches || [];
      if (tile.zoomPinch && touches.length >= 2) {
        if (event.cancelable) event.preventDefault();
        var a = touches[0];
        var b = touches[1];
        var dist = touchDistance(a, b);
        var nextScale = clampScale(
          tile.zoomPinch.scale * (dist / tile.zoomPinch.dist));
        var rect = element.getBoundingClientRect();
        var mid = touchMidpoint(a, b, rect);
        var nx = mid.x - tile.zoomPinch.anchorX * nextScale;
        var ny = mid.y - tile.zoomPinch.anchorY * nextScale;
        if (nextScale <= ZOOM_MIN) {
          nextScale = 1;
          nx = 0;
          ny = 0;
        }
        var clamped = clampTilePan(tile, nextScale, nx, ny);
        tile.zoomScale = nextScale;
        tile.zoomX = clamped.x;
        tile.zoomY = clamped.y;
        tile.zoomPinch.moved = true;
        applyTransform(false);
        return;
      }
      if (!tile.zoomDrag || tile.zoomDrag.source !== 'touch' || touches.length < 1) return;
      var touch = null;
      for (var i = 0; i < touches.length; i++) {
        if (touches[i].identifier === tile.zoomDrag.touchId) {
          touch = touches[i];
          break;
        }
      }
      if (!touch) touch = touches[0];
      if (advanceDrag(tile.zoomDrag, touch.clientX, touch.clientY)) {
        if (event.cancelable) event.preventDefault();
      }
    }, { passive: false });

    function endTouch(event, canceled) {
      if (!gestureAllowed(event)) return;
      var touches = event.touches || [];
      var changed = event.changedTouches || [];
      if (tile.zoomPinch) {
        if (touches.length >= 2) {
          beginPinch(touches);
          return;
        }
        var pinch = tile.zoomPinch;
        tile.zoomPinch = null;
        if (pinch.moved && !canceled) suppressFollowingTileClick(element);
        if (touches.length === 1) {
          var remaining = touches[0];
          tile.zoomDrag = {
            source: 'touch',
            touchId: remaining.identifier,
            x0: remaining.clientX,
            y0: remaining.clientY,
            lastX: remaining.clientX,
            lastY: remaining.clientY,
            tx0: tile.zoomX || 0,
            ty0: tile.zoomY || 0,
            moved: true
          };
        }
        tile.zoomLastTap = null;
        return;
      }
      if (!tile.zoomDrag || tile.zoomDrag.source !== 'touch') return;
      if (touches.length > 0) return;
      var drag = tile.zoomDrag;
      tile.zoomDrag = null;
      if (drag.moved) {
        if (!canceled) suppressFollowingTileClick(element);
        tile.zoomLastTap = null;
        return;
      }
      if (canceled) return;
      var end = changed.length ? changed[0] : { clientX: drag.lastX, clientY: drag.lastY };
      var x = end.clientX !== undefined ? end.clientX : drag.lastX;
      var y = end.clientY !== undefined ? end.clientY : drag.lastY;
      var now = Date.now();
      var last = tile.zoomLastTap;
      if (last && now - last.time <= ZOOM_DOUBLE_TAP_MS &&
          Math.abs(x - last.x) + Math.abs(y - last.y) <= ZOOM_DOUBLE_TAP_DISTANCE) {
        tile.zoomLastTap = null;
        lastTouchDoubleTapAt = now;
        toggleZoomAt(x, y);
        return;
      }
      tile.zoomLastTap = { time: now, x: x, y: y };
    }

    element.addEventListener('touchend', function (event) {
      endTouch(event, false);
    }, { passive: false });
    element.addEventListener('touchcancel', function (event) {
      endTouch(event, true);
    }, { passive: false });
  }

  function activeDrag() {
    var tile = tileOf();
    return tile ? (tile.zoomDrag || null) : null;
  }

  function endPointerDrag(event, canceled) {
    var drag = activeDrag();
    if (!drag || drag.source !== 'pointer') return;
    if (event && drag.pointerId !== undefined && event.pointerId !== undefined &&
        drag.pointerId !== event.pointerId) return;
    if (drag.moved && !canceled) suppressFollowingTileClick(drag.element);
    var tile = tileOf();
    if (tile) tile.zoomDrag = null;
    if (drag.element && typeof drag.element.releasePointerCapture === 'function') {
      try { drag.element.releasePointerCapture(drag.pointerId); } catch (err) {}
    }
  }

  function bindDocumentListeners() {
    var doc = currentDocument();
    if (!doc || listenersBound) return;
    listenersBound = true;

    /* 共享画面拖拽平移：pointerdown 记在共享格子上，move/up 挂 document，鼠标移出格子
       仍继续平移；拖动超过阈值松手时吃掉随后的点击。 */
    /* Share drag-panning: pointerdown is recorded on the share tile, and move/up live on
       document so the pan continues outside the tile; releasing after passing the
       threshold swallows the following click. */
    doc.addEventListener('pointermove', function (event) {
      var drag = activeDrag();
      if (!drag || drag.source !== 'pointer') return;
      if (drag.pointerId !== undefined && event.pointerId !== undefined &&
          event.pointerId !== drag.pointerId) return;
      if (advanceDrag(drag, event.clientX, event.clientY) &&
          event.cancelable) event.preventDefault();
    });
    doc.addEventListener('pointerup', function (event) {
      endPointerDrag(event, false);
    });
    doc.addEventListener('pointercancel', function (event) {
      endPointerDrag(event, true);
    });

    /* 真全屏状态变化（含厂商前缀事件）重画按钮、按新尺寸重钳平移；退出后把全屏期间
       不搬动的共享节点按当前视图重新排一次。 */
    /* Real-fullscreen state changes (including vendor-prefixed events) repaint the button
       and re-clamp pan to the new size; after leaving fullscreen, schedule one relayout so
       the share tile held in place during fullscreen lands in the current view. */
    FULLSCREEN_CHANGE_EVENTS.forEach(function (type) {
      doc.addEventListener(type, function () {
        if (!callbacks) return;
        paintButton();
        if (tileOf()) applyTransform(false);
        if (!isFullscreen() && typeof callbacks.relayoutAfterFullscreenExit === 'function') {
          setTimeout(function () {
            callbacks.relayoutAfterFullscreenExit();
          }, 0);
        }
      });
    });
  }

  function attach(nextCallbacks) {
    callbacks = nextCallbacks || null;
    bindDocumentListeners();
  }

  return {
    pictureSize: pictureSize,
    clampPan: clampPan,
    clampScale: clampScale,
    wheelDeltaPixels: wheelDeltaPixels,
    requestMethod: requestMethod,
    exitMethod: exitMethod,
    attach: attach,
    isFullscreen: isFullscreen,
    requestFullscreen: requestFullscreen,
    exitFullscreenIfOwned: exitFullscreenIfOwned,
    applyTransform: applyTransform,
    resetZoom: resetZoom,
    wireGestures: wireGestures
  };
});
