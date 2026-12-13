// BIO-011 内嵌字体：消灭「同一个字体名在不同系统落到不同回退字形」导致的出卷分页漂移。
// 字体为 Noto Serif CJK SC Regular（SIL Open Font License 1.1）子集，见 third_party/fonts/README.md。
// 构建时 scripts/build-page.py 把 __BIOFOLIO_FONT_WOFF2_B64__ 换成 woff2 的 base64 data URI；
// 未构建的开发预览里占位符保留，字体加载失败后自然回落到下面的系统字体栈（仅供开发，正式产物必须内嵌）。
const BIOFOLIO_EMBEDDED_FONT_FAMILY = 'Biofolio Noto Serif SC';
const BIOFOLIO_FONT_PLACEHOLDER = '__BIOFOLIO_FONT_WOFF2_B64__';
const BIOFOLIO_EMBEDDED_FONT_WOFF2_B64 = BIOFOLIO_FONT_PLACEHOLDER;
// 正式构建产物里 base64 已被替换；开发预览（占位符还在）不强制要求内嵌字体可用。
const BIOFOLIO_FONT_EMBEDDED = BIOFOLIO_EMBEDDED_FONT_WOFF2_B64 !== BIOFOLIO_FONT_PLACEHOLDER;
const BIOFOLIO_FONT_FACE_CSS = `@font-face { font-family: "${BIOFOLIO_EMBEDDED_FONT_FAMILY}"; src: url(data:font/woff2;base64,${BIOFOLIO_EMBEDDED_FONT_WOFF2_B64}) format("woff2"); font-weight: 400; font-style: normal; font-display: swap; }`;
// 出卷正文/标题统一字体栈：内嵌字体永远排第一，系统字体只做后备（老产物、缺字兜底）。
const BIOFOLIO_SERIF_FONT_STACK = `"${BIOFOLIO_EMBEDDED_FONT_FAMILY}", "Songti SC", "SimSun", "Noto Serif CJK SC", "Times New Roman", serif`;

// 在宿主页面注册内嵌字体（打印 iframe 的 srcdoc 里由各打印 CSS 自己再带一份 @font-face）。
if (typeof document !== 'undefined' && document.head && !document.getElementById('biofolio-embedded-font')) {
  const style = document.createElement('style');
  style.id = 'biofolio-embedded-font';
  style.textContent = BIOFOLIO_FONT_FACE_CSS;
  document.head.appendChild(style);
}

// 显式把内嵌字体拉起来并回报是否真的可用（分页测量前调用，避免用回退字形量尺寸）。
async function biofolioEnsureEmbeddedFont(targetDoc) {
  const doc = targetDoc || (typeof document !== 'undefined' ? document : null);
  if (!doc || !doc.fonts) return { available: false, embedded: BIOFOLIO_FONT_EMBEDDED, reason: 'no-font-api' };
  const sample = '生物试卷 0123456789 ABC abc ＋－×÷°㎡μ';
  try {
    if (typeof doc.fonts.load === 'function') {
      await doc.fonts.load(`12pt "${BIOFOLIO_EMBEDDED_FONT_FAMILY}"`, sample);
    }
    if (doc.fonts.ready) await Promise.race([doc.fonts.ready, new Promise(r => setTimeout(r, 1500))]);
  } catch {}
  let available = false;
  try {
    available = typeof doc.fonts.check === 'function'
      ? doc.fonts.check(`12pt "${BIOFOLIO_EMBEDDED_FONT_FAMILY}"`, sample)
      : false;
  } catch {}
  return { available, embedded: BIOFOLIO_FONT_EMBEDDED, family: BIOFOLIO_EMBEDDED_FONT_FAMILY };
}
