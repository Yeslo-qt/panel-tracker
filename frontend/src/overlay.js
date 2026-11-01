// Overlay comparison engine.
// Both drawings are converted to "ink on white" bitmaps tinted red (primary) / green (secondary)
// and composited with `multiply`: coincident lines turn black, differences stay red or green.
//
// Items are plain objects { id, label, url }: a tracked panel drawing (/drawing/N001),
// a picked file (/compare/<handle>) or a file inside a picked folder (/compare/<handle>?p=...).

const RED = [220, 38, 38];
const GREEN = [22, 163, 74];
const MAX_SIDE = 6144;          // keep canvases within browser limits
const SOURCE_CACHE_LIMIT = 12;

// ── Drawing loaders ──────────────────────────────────────────────────────────
// A loader takes an item and returns a CanvasImageSource (HTMLImageElement | HTMLCanvasElement | ImageBitmap).
// Default: raster/SVG served by the Go asset middleware. For PDF plug in pdf.js via setDrawingLoader().
function loadImage(url) {
  return new Promise((resolve, reject) => {
    const img = new Image();
    img.onload = () => resolve(img);
    img.onerror = () => reject(new Error('cannot decode drawing (unsupported format, too large or file missing)'));
    img.src = url;
  });
}
const bust = (url) => `${url}${url.includes('?') ? '&' : '?'}t=${Date.now()}`;
let loader = (item) => loadImage(bust(item.url));
export function setDrawingLoader(fn) { loader = fn; }

const sourceCache = new Map(); // item.id -> Promise<CanvasImageSource> (insertion order = LRU)
function getSource(item) {
  const key = item.id;
  if (sourceCache.has(key)) {
    const hit = sourceCache.get(key);
    sourceCache.delete(key);
    sourceCache.set(key, hit);
    return hit;
  }
  const p = Promise.resolve(loader(item)).catch((err) => {
    sourceCache.delete(key);
    throw new Error(`${item.label}: ${err.message}`);
  });
  sourceCache.set(key, p);
  while (sourceCache.size > SOURCE_CACHE_LIMIT) sourceCache.delete(sourceCache.keys().next().value);
  return p;
}

function dims(src) {
  const w = src.naturalWidth || src.width;
  const h = src.naturalHeight || src.height;
  const k = Math.min(1, MAX_SIDE / Math.max(w, h));
  return { w: Math.max(1, Math.round(w * k)), h: Math.max(1, Math.round(h * k)) };
}

// Luminance → ink coverage → tinted opaque bitmap on white.
function tint(src, w, h, [cr, cg, cb]) {
  const c = document.createElement('canvas');
  c.width = w; c.height = h;
  const g = c.getContext('2d', { willReadFrequently: true });
  g.fillStyle = '#fff';
  g.fillRect(0, 0, w, h);
  g.drawImage(src, 0, 0, w, h);
  const img = g.getImageData(0, 0, w, h);
  const d = img.data;
  for (let i = 0; i < d.length; i += 4) {
    const ink = 1 - (d[i] * 0.299 + d[i + 1] * 0.587 + d[i + 2] * 0.114) / 255;
    d[i] = 255 - ink * (255 - cr);
    d[i + 1] = 255 - ink * (255 - cg);
    d[i + 2] = 255 - ink * (255 - cb);
    d[i + 3] = 255;
  }
  g.putImageData(img, 0, 0);
  return c;
}

const LAYERS = ['both', 'primary', 'secondary'];
const LAYER_LABEL = { both: 'both layers', primary: 'primary only', secondary: 'secondary only' };

export function createOverlay() {
  const $ = (id) => document.getElementById(id);
  const root = $('overlay'), stage = $('ov-stage'), canvas = $('ov-canvas'), msg = $('ov-message');
  const g = canvas.getContext('2d');

  const s = {
    open: false, primary: null, others: [], index: 0, layers: 'both',
    view: { x: 0, y: 0, k: 1 }, token: 0, size: { w: 0, h: 0 },
    primaryTint: null, secondaryTint: null,
  };

  const applyView = () => {
    canvas.style.transform = `translate(${s.view.x}px, ${s.view.y}px) scale(${s.view.k})`;
  };

  function fitView() {
    if (!s.size.w) return;
    const r = stage.getBoundingClientRect();
    const k = Math.min(r.width / s.size.w, r.height / s.size.h) * 0.98;
    s.view = { k, x: (r.width - s.size.w * k) / 2, y: (r.height - s.size.h * k) / 2 };
    applyView();
  }

  function showMessage(text) {
    msg.textContent = text;
    msg.classList.remove('hidden');
    msg.classList.add('flex');
  }
  const hideMessage = () => { msg.classList.add('hidden'); msg.classList.remove('flex'); };

  function compose() {
    if (!s.primaryTint || !s.secondaryTint) return;
    const { w, h } = s.size;
    g.globalCompositeOperation = 'source-over';
    g.fillStyle = '#fff';
    g.fillRect(0, 0, w, h);
    if (s.layers !== 'secondary') g.drawImage(s.primaryTint, 0, 0);
    if (s.layers !== 'primary') {
      g.globalCompositeOperation = s.layers === 'both' ? 'multiply' : 'source-over';
      g.drawImage(s.secondaryTint, 0, 0);
    }
    g.globalCompositeOperation = 'source-over';
    $('ov-layers').textContent = LAYER_LABEL[s.layers];
  }

  async function render(fit = false) {
    const token = ++s.token; // arrow-key spam: only the latest request may paint
    const sec = s.others[s.index];
    $('ov-primary').textContent = `${s.primary.label} (primary)`;
    $('ov-secondary').textContent = `${sec.label} (secondary)`;
    $('ov-counter').textContent = `${s.index + 1} / ${s.others.length}`;
    try {
      const [pSrc, sSrc] = await Promise.all([getSource(s.primary), getSource(sec)]);
      if (token !== s.token) return;
      const { w, h } = dims(pSrc);
      if (!s.primaryTint || s.size.w !== w || s.size.h !== h) {
        s.primaryTint = tint(pSrc, w, h, RED);
        s.size = { w, h };
        canvas.width = w;
        canvas.height = h;
        fit = true;
      }
      s.secondaryTint = tint(sSrc, w, h, GREEN); // secondary is stretched to the primary's size
      hideMessage();
      compose();
      if (fit) fitView();
      if (s.others.length > 1) getSource(s.others[(s.index + 1) % s.others.length]).catch(() => {}); // prefetch
    } catch (err) {
      if (token === s.token) showMessage(err.message);
    }
  }

  function step(dir) {
    if (!s.others.length) return;
    s.index = (s.index + dir + s.others.length) % s.others.length;
    render();
  }

  function onKey(e) {
    switch (e.key) {
      case 'Escape': close(); break;
      case 'ArrowRight': case 'ArrowDown': step(1); break;
      case 'ArrowLeft': case 'ArrowUp': step(-1); break;
      case ' ': s.layers = LAYERS[(LAYERS.indexOf(s.layers) + 1) % LAYERS.length]; compose(); break;
      case 'f': case 'F': fitView(); break;
      default: return;
    }
    e.preventDefault();
    e.stopPropagation();
  }

  /** primary / others: items { id, label, url }. Returns false when there is nothing to compare with. */
  function open(primary, others) {
    s.primary = primary;
    s.others = others.filter((o) => o.id !== primary.id);
    if (!s.others.length) return false;
    Object.assign(s, { index: 0, layers: 'both', primaryTint: null, secondaryTint: null, size: { w: 0, h: 0 }, open: true });
    sourceCache.clear(); // files may have changed on disk
    root.classList.remove('hidden');
    root.classList.add('flex');
    document.addEventListener('keydown', onKey, true);
    render(true);
    return true;
  }

  function close() {
    s.open = false;
    s.token++;
    root.classList.add('hidden');
    root.classList.remove('flex');
    document.removeEventListener('keydown', onKey, true);
  }

  // Wheel zoom around the cursor.
  stage.addEventListener('wheel', (e) => {
    e.preventDefault();
    const r = stage.getBoundingClientRect();
    const px = e.clientX - r.left, py = e.clientY - r.top;
    const k = Math.exp(-e.deltaY * 0.0015);
    s.view.x = px - (px - s.view.x) * k;
    s.view.y = py - (py - s.view.y) * k;
    s.view.k *= k;
    applyView();
  }, { passive: false });

  // Drag pan.
  let drag = null;
  stage.addEventListener('pointerdown', (e) => {
    drag = { x: e.clientX - s.view.x, y: e.clientY - s.view.y };
    stage.setPointerCapture(e.pointerId);
  });
  stage.addEventListener('pointermove', (e) => {
    if (!drag) return;
    s.view.x = e.clientX - drag.x;
    s.view.y = e.clientY - drag.y;
    applyView();
  });
  stage.addEventListener('pointerup', () => { drag = null; });
  $('ov-close').addEventListener('click', close);
  window.addEventListener('resize', () => { if (s.open) fitView(); });

  return { open, close, isOpen: () => s.open };
}
