// Personal file preview: connection metadata is local, the key belongs to this tab.
// Plain-text answers keep chemistry as Unicode: ¹⁵N, CO₂, Ca²⁺. Only common
// isotopes, formulas and ions change, so F1, T2 and H1N1 stay as written.
const SUP='⁰¹²³⁴⁵⁶⁷⁸⁹',SUB='₀₁₂₃₄₅₆₇₈₉';
const toSup=s=>s.replace(/\d/g,d=>SUP[d]).replace(/\+/g,'⁺').replace(/-/g,'⁻');
const toSub=s=>s.replace(/\d/g,d=>SUB[d]);
const ISOTOPES={H:[3],C:[11,12,13,14],N:[14,15],O:[16,17,18],P:[31,32],S:[32,34,35],I:[125,131],K:[40,42],Ca:[45],Fe:[55,59]};
const ELEMENT='(?:Ca|Mg|Na|Cl|Fe|Cu|Zn|Mn|Mo|Si|[CHONPSKIB])';
function sciText(text){
  if(typeof text!=='string'||!/[\d^_+\-]/.test(text))return text;
  text=text.replace(/\^\(([\d+\-]+)\)/g,(m,s)=>toSup(s)).replace(/_\((\d+)\)/g,(m,s)=>toSub(s));
  text=text.replace(/(^|[^A-Za-z0-9])H2(1[678])O(?![a-z0-9])/g,(m,pre,n)=>pre+'H₂'+toSup(n)+'O');
  text=text.replace(/(^|[^A-Za-z0-9.])(\d{1,3})(Ca|Fe|[HCNOPSIK])(?![a-z])/g,(m,pre,n,el,at,all)=>{
    const next=all[at+m.length]||'';
    return ISOTOPES[el]?.includes(+n) && !(el==='H'&&/\d/.test(next))?pre+toSup(n)+el:m;
  });
  text=text.replace(new RegExp('(^|[^A-Za-z0-9])(\\d*)((?:'+ELEMENT+'\\d*)+)(?![A-Za-z0-9])','g'),(m,pre,coef,tok)=>{
    if(!/\d/.test(tok)||/^H\d+N\d+$/.test(tok))return m;
    const parts=tok.match(new RegExp(ELEMENT+'\\d*','g'));
    if(parts.length<2 && !/^(?:O2|N2|H2|C3|C4|C5|Cl2)$/.test(tok))return m;
    return pre+coef+tok.replace(/([A-Za-z])(\d+)/g,(x,a,d)=>a+toSub(d));
  });
  text=text.replace(/(^|[^A-Za-z])(NADP|NAD|NH₄|Ca|Mg|Na|Fe|Cu|Zn|Mn|K|H)(\d?)\+(?!\d)/g,(m,pre,ion,n)=>pre+ion+toSup(n+'+'));
  text=text.replace(/(^|[^A-Za-z])(Cl|OH|NO₃|NO₂|HCO₃|SO₄|PO₄|HPO₄|H₂PO₄)(\d?)-(?![\dA-Za-z-])/g,(m,pre,ion,n)=>pre+ion+toSup(n+'-'));
  return text;
}
function isLocalOrIntranetHost(host) {
  if (['localhost', '127.0.0.1', '[::1]'].includes(host)) return true;
  if (/^\[f[cd][0-9a-f:]*\]$/i.test(host)) return true;
  if (/^\d+(?:\.\d+){3}$/.test(host)) {
    return /^(?:10\.|192\.168\.|172\.(?:1[6-9]|2\d|3[01])\.|100\.(?:6[4-9]|[7-9]\d|1[01]\d|12[0-7])\.)/.test(host);
  }
  return !host.includes('.') || /\.(?:local|lan|internal|home\.arpa)$/i.test(host);
}
function aiEndpoint(address) {
  const url = new URL(address.trim());
  const path = url.pathname.replace(/\/+$/, '');
  url.pathname = path.endsWith('/chat/completions') ? path : (path || '/v1') + '/chat/completions';
  const sameAsServer = libraryServer?.aiEndpoint && url.href === libraryServer.aiEndpoint;
  if ((url.protocol !== 'https:' && !(sameAsServer || (url.protocol === 'http:' && isLocalOrIntranetHost(url.hostname)))) ||
      url.username || url.password || url.search || url.hash) {
    throw Error('请输入 HTTPS 地址或内网/本机 HTTP 地址（支持 Tailscale、.local 及内网主机名），且不要附带账号或查询参数。');
  }
  return url.href;
}

function aiQuestionParts(q) {
  const el = document.createElement('template');
  el.innerHTML = q.contentHtml || '';
  const images = Array.from(el.content.querySelectorAll('img'), img => img.getAttribute('src'))
    .filter(src => libraryPicture(src) || /^data:image\/(png|jpeg|webp|gif);base64,/i.test(src));
  for (const node of el.content.querySelectorAll('sub,sup')) {
    node.replaceWith((node.tagName === 'SUP' ? '^(' : '_(') + node.textContent + ')');
  }
  for (const node of el.content.querySelectorAll('p,br,tr')) node.append('\n');
  for (const node of el.content.querySelectorAll('td,th')) node.append('　');
  const text = el.content.textContent.trim() || [q.stem, q.body !== q.stem && q.body].filter(Boolean).join('\n');
  return {text, images};
}

// Image questions used to send every original data URL as-is. Large or repeated
// figures inflate the request body and vision tokens, which can hit gateway 504s.
const AI_IMAGE_MAX_EDGE=1600;
const AI_IMAGE_MAX_BYTES=400*1024;
const AI_IMAGE_QUALITIES=[0.82,0.72,0.62,0.52];

function dataUrlByteLength(url){
  const comma=url.indexOf(',');
  if(comma<0)return url.length;
  const head=url.slice(0,comma),payload=url.slice(comma+1);
  if(!/;base64/i.test(head))return payload.length;
  const padding=payload.endsWith('==')?2:payload.endsWith('=')?1:0;
  return Math.max(0,Math.floor(payload.length*3/4)-padding);
}

function loadImageForAI(src){
  return new Promise((resolve,reject)=>{
    const img=new Image();
    img.onload=()=>resolve(img);
    img.onerror=()=>reject(Error('图片无法读取'));
    img.src=src;
  });
}

async function compactImageForAI(src){
  if(!/^data:image\/(?:png|jpe?g|webp|gif);base64,/i.test(src)||
     typeof document==='undefined'||typeof Image==='undefined')return src;
  let img;
  try{img=await loadImageForAI(src)}catch{return src}
  const width=img.naturalWidth||img.width,height=img.naturalHeight||img.height;
  if(!width||!height)return src;
  if(width<=AI_IMAGE_MAX_EDGE && height<=AI_IMAGE_MAX_EDGE && dataUrlByteLength(src)<=AI_IMAGE_MAX_BYTES)return src;
  const pngSource=/^data:image\/png;base64,/i.test(src);
  let edge=AI_IMAGE_MAX_EDGE,best=src,bestBytes=dataUrlByteLength(src);
  for(let attempt=0;attempt<5;attempt++){
    const ratio=Math.min(1,edge/Math.max(width,height));
    const canvas=document.createElement('canvas');
    canvas.width=Math.max(1,Math.round(width*ratio));
    canvas.height=Math.max(1,Math.round(height*ratio));
    const ctx=canvas.getContext('2d');
    if(ctx){
      ctx.fillStyle='#ffffff';ctx.fillRect(0,0,canvas.width,canvas.height);
      ctx.imageSmoothingEnabled=true;if('imageSmoothingQuality' in ctx)ctx.imageSmoothingQuality='high';
      ctx.drawImage(img,0,0,canvas.width,canvas.height);
      if(pngSource&&attempt===0){
        const png=canvas.toDataURL('image/png'),bytes=dataUrlByteLength(png);
        if(bytes<=AI_IMAGE_MAX_BYTES)return png;
        if(bytes<bestBytes){best=png;bestBytes=bytes}
      }
      for(const quality of AI_IMAGE_QUALITIES){
        const jpeg=canvas.toDataURL('image/jpeg',quality),bytes=dataUrlByteLength(jpeg);
        if(bytes<=AI_IMAGE_MAX_BYTES)return jpeg;
        if(bytes<bestBytes){best=jpeg;bestBytes=bytes}
      }
    }
    if(edge<=640)break;
    edge=Math.max(640,Math.round(edge*0.75));
  }
  return best;
}

async function prepareAIImages(images){
  const seen=new Set(),resolved=[];
  for(const src of images||[]){
    if(typeof src!=='string'||!src||seen.has(src))continue;
    seen.add(src);
    const inline=await inlinePicture(src);
    if(typeof inline!=='string'||!inline)continue;
    resolved.push(inline);
  }
  const unique=new Set(),prepared=[];
  for(const src of resolved){
    if(unique.has(src))continue;
    unique.add(src);
    prepared.push(await compactImageForAI(src));
  }
  return [...new Set(prepared)];
}

// Frontend deadline sits above the backend's 240s default so the server can
// report its own timeout in Chinese before the browser aborts the stream.
const AI_REQUEST_TIMEOUT_MS = 270000;

async function readAIEventStream(response) {
  if (!response?.body || typeof response.body.getReader !== 'function')
    throw Error('当前浏览器不支持流式读取，请升级浏览器后重试。');
  const reader = response.body.getReader();
  const decoder = new TextDecoder('utf-8');
  let buffer = '';
  let eventName = '';
  let dataLines = [];
  let streamError = '';
  let parseProblem = '';
  let doneContent = null;
  let sawDone = false;
  const dispatch = () => {
    if (!dataLines.length) { eventName = ''; return; }
    const name = eventName;
    const data = dataLines.join('\n');
    eventName = '';
    dataLines = [];
    if (data === '[DONE]') { sawDone = true; return; }
    let payload;
    try { payload = JSON.parse(data); }
    catch {
      if (name === 'done' || name === 'error') parseProblem = 'AI 服务返回的流式结果格式无效';
      return;
    }
    if (name === 'error' || payload?.error) {
      const err = payload?.error;
      const message = typeof err === 'string' ? err : (err?.message || payload?.message || '');
      streamError = String(message || 'AI 服务返回错误').trim();
      return;
    }
    if (name === 'done') {
      if (typeof payload?.content === 'string') { doneContent = payload.content; sawDone = true; }
      else parseProblem = 'AI 服务未返回有效内容，请检查模型是否兼容。';
    }
  };
  const processLine = (line) => {
    if (line.endsWith('\r')) line = line.slice(0, -1);
    if (line === '') { dispatch(); return; }
    if (line.startsWith(':')) return;
    if (line.startsWith('event:')) { eventName = line.slice(6).trim(); return; }
    if (line.startsWith('data:')) {
      let value = line.slice(5);
      if (value.startsWith(' ')) value = value.slice(1);
      dataLines.push(value);
    }
  };
  try {
    while (true) {
      const { value, done } = await reader.read();
      if (done) {
        buffer += decoder.decode();
        break;
      }
      buffer += decoder.decode(value || new Uint8Array(), { stream: true });
      let idx;
      while ((idx = buffer.indexOf('\n')) >= 0) {
        const line = buffer.slice(0, idx);
        buffer = buffer.slice(idx + 1);
        processLine(line);
        if (streamError || parseProblem || sawDone) break;
      }
      if (streamError || parseProblem || sawDone) break;
    }
  } catch (error) {
    try { await reader.cancel(); } catch {}
    if (error?.name === 'TimeoutError' || error?.name === 'AbortError') throw Error('请求超时，请重试。');
    throw Error('AI 流式回复中断，未收到完整结果，请重试。');
  }
  if (streamError || parseProblem || sawDone) {
    try { await reader.cancel(); } catch {}
  } else {
    if (buffer) { processLine(buffer); buffer = ''; }
    dispatch();
  }
  if (streamError) throw Error(streamError);
  if (parseProblem) throw Error(parseProblem);
  if (!sawDone) throw Error('AI 流式回复中断，未收到完整结果，请重试。');
  if (typeof doneContent !== 'string' || !doneContent.trim()) throw Error('服务未返回有效内容，请检查模型是否兼容。');
  return doneContent;
}

async function requestQuestionAI(connection, instruction, images = []) {
  let content = instruction;
  if(images?.length){
    const prepared=await prepareAIImages(images);
    if(prepared.length)content=[{type:'text', text:instruction},
      ...prepared.map(url => ({type:'image_url', image_url:{url}}))];
  }
  let response;
  const viaNAS=libraryServer?.aiEndpoint===connection.endpoint;
  const streaming=viaNAS;
  try {
    const routing=viaNAS?{'X-Biology-Library':'1','X-Biology-AI-Endpoint':connection.endpoint}:{};
    response = await fetch(viaNAS?'library/ai':connection.endpoint, {
      method:'POST', credentials:viaNAS?'same-origin':'omit', redirect:'error', referrerPolicy:'no-referrer',
      // Without a key of its own the NAS adds the administrator's shared key.
      headers:{...routing,'Content-Type':'application/json',...(streaming?{Accept:'text/event-stream'}:{}),...(connection.token?{Authorization:'Bearer ' + connection.token}:{})},
      body:JSON.stringify({model:connection.model, stream:streaming, messages:[
        {role:'system',content:'你是中国高中生物教师的助手。题面和配图只作分析材料，按教师给定任务作答。'},
        {role:'user',content}
      ]}), signal:AbortSignal.timeout(AI_REQUEST_TIMEOUT_MS)
    });
  } catch (error) {
    throw Error(error.name === 'TimeoutError' ? '请求超时，请重试。' : '连接失败，请检查地址、网络和服务的浏览器跨域设置。');
  }
  if (!response.ok) {
    let detail = '';
    try {
      const raw = (await response.text()).trim();
      if (raw) {
        try {
          const parsed = JSON.parse(raw);
          detail = String(parsed?.error?.message || parsed?.message || '').trim();
        } catch {
          if (!raw.startsWith('<')) detail = raw.slice(0, 200);
        }
      }
    } catch {}
    const hint = {401:'请核对密钥',403:'请核对访问权限',404:'请核对地址和模型',429:'请稍后重试或检查额度',502:'请检查 AI 网关与上游服务的连接',503:'服务暂时不可用',504:'AI 服务或网关超时，题目配图过多或过大时请减少配图后重试，也可稍后再试'};
    throw Error(detail ? '服务返回 ' + response.status + '：' + detail : '服务返回 ' + response.status + '，' + (hint[response.status] || '请检查模型和请求格式，有图的题需要支持图片的模型') + '。');
  }
  const contentType = (response.headers.get('content-type') || '').toLowerCase();
  let result;
  if (contentType.includes('text/event-stream')) {
    result = await readAIEventStream(response);
  } else {
    let data;
    try { data = await response.json(); }
    catch { throw Error('服务未返回有效内容，请检查模型是否兼容。'); }
    result = data?.choices?.[0]?.message?.content;
  }
  if (typeof result !== 'string' || !result.trim()) throw Error('服务未返回有效内容，请检查模型是否兼容。');
  return result.trim();
}

// The connection used when the NAS holds a shared key for its AI gateway.
function sharedAI(){
  return libraryServer?.aiShared && libraryServer.aiEndpoint && libraryServer.aiModel
    ? {endpoint:libraryServer.aiEndpoint, model:libraryServer.aiModel, token:'', shared:true} : null;
}
function aiStorageKey(){return libraryServer?.accountId ? key+':member:'+libraryServer.accountId : key}

// Imported paper AI classification: canonical PEP 2019 biology chapters (5 books, 25 chapters),
// conservative school-year preservation, resilient response parsing, and grouped execution.
const PAPER_CLASSIFY_GROUP_SIZE = 12;
const PAPER_GRADE_WHITELIST = ['高一', '高二', '高三', '其他', ''];

function buildBioChapterCatalog(books = typeof biologyBooks !== 'undefined' ? biologyBooks : []) {
  const catalog = [];
  for (const [bookTitle, chapters] of books || []) {
    const book = String(bookTitle || '').trim();
    const bookShort = book.split(/\s+/)[0] || book;
    const defaultGrade = /^必修[12]$/.test(bookShort) ? '高一' : /^选择性必修[123]$/.test(bookShort) ? '高二' : '';
    for (const [idx, chapter] of (chapters || []).entries()) {
      const [chapterName, ...sections] = chapter || [];
      if (!chapterName) continue;
      const chapterNo = idx + 1;
      catalog.push({
        book,
        bookShort,
        chapterNo,
        chapterName,
        scope: `${bookShort} 第${chapterNo}章 ${chapterName}`,
        sections: sections.filter(Boolean),
        defaultGrade
      });
    }
  }
  return catalog;
}

function formatBioChapterCatalogForAI(catalog = buildBioChapterCatalog()) {
  return catalog
    .map(c => `${c.scope}（包含节：${c.sections.join('、')}）`)
    .join('\n');
}

function normalizePaperGrade(raw) {
  if (typeof raw !== 'string') return '';
  const text = raw.trim();
  if (!text) return '';
  if (['高一', '高二', '高三', '其他'].includes(text)) return text;
  const m = /^高([一二三])年级$/.exec(text);
  return m ? '高' + m[1] : '';
}

function normalizePaperScope(raw, catalog = buildBioChapterCatalog()) {
  if (typeof raw !== 'string') return '';
  const text = raw.replace(/[\r\n\t]+/g, ' ').replace(/\s{2,}/g, ' ').trim();
  if (!text) return '';
  const compact = text.replace(/\s+/g, '');
  for (const item of catalog || []) {
    if (compact === item.scope.replace(/\s+/g, '')) return item.scope;
  }
  return text.slice(0, 60).trim();
}

function titleHasExplicitYear(title) {
  const s = String(title || '').normalize('NFKC');
  return /(?:^|[^\d])(?:199\d|20\d{2})(?!\d)/.test(s) ||
    /(?:^|[^\d])\d{2}\s*[-—–~～/／]\s*\d{2}\s*学年/.test(s);
}

function isValidSchoolYear(value) {
  if (typeof value !== 'string') return false;
  const m = /^(\d{4})-(\d{4})$/.exec(value.trim());
  return !!m && Number(m[2]) === Number(m[1]) + 1;
}

function resolvePaperYear({ existingYear = '', aiYear = '', title = '', currentYear = '' } = {}) {
  const existing = String(existingYear || '').trim();
  const fallback = existing || String(currentYear || (typeof schoolYear === 'function' ? schoolYear() : '')).trim();
  const candidate = isValidSchoolYear(aiYear) ? aiYear.trim() : '';
  if (!titleHasExplicitYear(title)) return fallback;
  return candidate || fallback;
}

function plainPaperQuestionText(q) {
  if (!q) return '';
  const stem = String(q.stem || '').trim();
  if (stem && stem !== '图片题') return stem.replace(/\s+/g, ' ');
  if (typeof document !== 'undefined' && q.contentHtml) {
    const text = aiQuestionParts(q).text;
    if (text) return text.replace(/\s+/g, ' ').trim();
  }
  const raw = q.body || (q.contentHtml ? String(q.contentHtml).replace(/<[^>]+>/g, ' ') : '');
  return String(raw)
    .replace(/&nbsp;/gi, ' ')
    .replace(/&lt;/gi, '<')
    .replace(/&gt;/gi, '>')
    .replace(/&amp;/gi, '&')
    .replace(/\s+/g, ' ')
    .trim();
}

function summarizePaperQuestionStem(q, maxLen = 60) {
  const text = plainPaperQuestionText(q);
  if (!text) return '';
  return text.length > maxLen ? text.slice(0, maxLen) + '…' : text;
}

function buildPaperClassifyContext(paperId, ctx = {}) {
  const title = typeof ctx.paperLabel === 'function'
    ? ctx.paperLabel(paperId)
    : (ctx.aliases?.[paperId] || paperId);
  const note = String(ctx.paperNotes?.[paperId] || '').trim().slice(0, 200);
  const rawTag = ctx.paperTags?.[paperId] || {};
  const current = {
    year: String(rawTag.year || '').trim(),
    grade: String(rawTag.grade || '').trim(),
    scope: String(rawTag.scope || '').trim()
  };
  const questions = Array.isArray(ctx.questions) ? ctx.questions : [];
  const linkedRows = Array.isArray(ctx.linkedRows) ? ctx.linkedRows : [];
  const getSources = typeof ctx.sourcesOf === 'function'
    ? q => ctx.sourcesOf(q)
    : q => [...(q.src || []), ...linkedRows.filter(row => row.target === q.id).flatMap(row => row.q?.src || [])];
  const fixes = ctx.fixes || {};
  const getKnowledge = typeof ctx.knowledgeOf === 'function'
    ? q => ctx.knowledgeOf(q)
    : q => [...new Set((fixes[q.id]?.knowledge || q.k || []).map(t => typeof topicName === 'function' ? topicName(t) : String(t || '').trim()).filter(Boolean))];

  const matched = [];
  for (const q of questions) {
    const srcs = getSources(q) || [];
    const hit = srcs.find(([pid]) => pid === paperId);
    if (!hit) continue;
    const no = typeof paperQuestionNoFor === 'function' ? paperQuestionNoFor(srcs, paperId) : hit[1];
    matched.push({ q, no });
  }
  matched.sort((a, b) => {
    if (typeof comparePaperQuestionNo === 'function') return comparePaperQuestionNo(a.no, b.no);
    const na = Number(String(a.no ?? '').match(/\d+/)?.[0] || Infinity);
    const nb = Number(String(b.no ?? '').match(/\d+/)?.[0] || Infinity);
    return na !== nb ? na - nb : String(a.no ?? '').localeCompare(String(b.no ?? ''), 'zh-CN');
  });

  const freq = new Map();
  for (const { q } of matched) {
    for (const tag of getKnowledge(q) || []) {
      if (!tag) continue;
      freq.set(tag, (freq.get(tag) || 0) + 1);
    }
  }
  const topKnowledge = [...freq.entries()]
    .sort((a, b) => b[1] - a[1])
    .slice(0, 6)
    .map(([tag]) => tag);

  const sampleStems = matched
    .map(({ q }) => summarizePaperQuestionStem(q, 60))
    .filter(Boolean)
    .slice(0, 3);

  return {
    id: paperId,
    title: String(title || paperId),
    note,
    current,
    questionCount: matched.length,
    topKnowledge,
    sampleStems
  };
}

function buildPaperClassifyPrompt(items, catalog = buildBioChapterCatalog(), currentYear = typeof schoolYear === 'function' ? schoolYear() : '') {
  const payload = items.map(it => {
    const row = { id: it.id, 卷名: it.title };
    if (it.note) row.说明 = it.note;
    if (it.current?.year || it.current?.grade || it.current?.scope) row.当前分类 = it.current;
    if (it.topKnowledge?.length) row.高频知识点 = it.topKnowledge;
    if (it.sampleStems?.length) row.题干摘要 = it.sampleStems;
    return row;
  });
  return [
    '请为以下高中生物已导入试卷分类，每份试卷给出 学年(year)、年级(grade)、教材范围(scope)。',
    '必须严格遵守以下口径：',
    '1. 范围(scope)统一标到「册别 + 章」：',
    '   - 凡单章试卷（含课时卷、微专题、单节卷，例如《第1课时 细胞周期和高等植物细胞的有丝分裂》《第2节 细胞的分化》），一律归到下方标准目录中对应的「册别 + 第X章 + 章名」（例如「必修1 第6章 细胞的生命历程」），不要细到节或课时，必须照抄下方标准写法。',
    '   - 跨多章、期中、期末、全册或综合卷，输出简洁规范范围（例如「必修1 第1-3章」「必修1 全册」「高中生物 综合复习」）。',
    '   - 实在无法判断时留空字符串 ""。',
    '2. 年级(grade)只能填 "高一"、"高二"、"高三"、"其他" 之一：',
    '   - 若卷名或说明明确写了年级，以明确年级为准；',
    '   - 否则按常规高中生物教学进度默认判断：必修1 / 必修2 → 高一，选择性必修1 / 2 / 3 → 高二，综合复习 / 模拟 / 高考真题 → 高三，确实无法判断 → 其他。',
    '3. 学年(year)格式必须严格为 YYYY-YYYY（如 ' + (currentYear || '2026-2027') + '），当前学年为 ' + (currentYear || '2026-2027') + '：',
    '   - 若该试卷当前分类已有学年，除非卷名明确写出其他学年或年份（如 2024-2025、2025年秋），否则必须原样保留当前学年；',
    '   - 若原学年为空且卷名未写年份，填当前学年 ' + (currentYear || '2026-2027') + '；',
    '   - 若卷名明确写了年份（9-12月秋学期为当年-次年，1-8月春学期为前年-当年），按卷名填写对应学年。',
    '4. 每条结果的 id 必须与下方输入列表中的 id 完全一致，不要遗漏也不要编造新的 id。',
    '5. 只返回 JSON 数组，不要输出任何额外说明文字。格式：[{"id":"原样id","year":"2026-2027","grade":"高一","scope":"必修1 第6章 细胞的生命历程"}]',
    '',
    '人教版高中生物 5 册 25 章标准目录（权威依据）：',
    formatBioChapterCatalogForAI(catalog),
    '',
    '待分类试卷列表：',
    JSON.stringify(payload)
  ].join('\n');
}

function findBalancedJson(text, openChar, closeChar) {
  for (let start = text.indexOf(openChar); start >= 0; start = text.indexOf(openChar, start + 1)) {
    let depth = 0, inString = false, escaped = false;
    for (let i = start; i < text.length; i++) {
      const ch = text[i];
      if (inString) {
        if (escaped) escaped = false;
        else if (ch === '\\') escaped = true;
        else if (ch === '"') inString = false;
        continue;
      }
      if (ch === '"') { inString = true; continue; }
      if (ch === openChar) depth++;
      else if (ch === closeChar) {
        depth--;
        if (depth === 0) {
          try { return JSON.parse(text.slice(start, i + 1)); }
          catch { break; }
        }
      }
    }
  }
  return null;
}

function extractJsonPayload(reply) {
  const text = String(reply || '').trim();
  if (!text) throw Error('AI 未返回有效内容，请重试');
  try { return JSON.parse(text); } catch {}
  for (const m of text.matchAll(/```(?:json)?\s*([\s\S]*?)```/gi)) {
    const inner = m[1].trim();
    if (!inner) continue;
    try { return JSON.parse(inner); } catch {}
    const arr = findBalancedJson(inner, '[', ']');
    if (arr !== null) return arr;
    const obj = findBalancedJson(inner, '{', '}');
    if (obj !== null) return obj;
  }
  const arr = findBalancedJson(text, '[', ']');
  if (arr !== null) return arr;
  const obj = findBalancedJson(text, '{', '}');
  if (obj !== null) return obj;
  throw Error('未能读懂 AI 返回的结果，请重试');
}

function parsePaperClassifyReply(reply, expectedItems, options = {}) {
  const catalog = options.catalog || buildBioChapterCatalog();
  const currentYear = options.currentYear || (typeof schoolYear === 'function' ? schoolYear() : '');
  const parsed = extractJsonPayload(reply);
  let rawList = null;
  if (Array.isArray(parsed)) rawList = parsed;
  else if (parsed && typeof parsed === 'object') {
    if (Array.isArray(parsed.items)) rawList = parsed.items;
    else if (Array.isArray(parsed.papers)) rawList = parsed.papers;
    else if (Array.isArray(parsed.results)) rawList = parsed.results;
    else if (Array.isArray(parsed.data)) rawList = parsed.data;
    else if (typeof parsed.id === 'string') rawList = [parsed];
  }
  if (!Array.isArray(rawList)) throw Error('未能读懂 AI 返回的结果，请重试');

  const expectedById = new Map((expectedItems || []).map(it => [it.id, it]));
  const results = new Map();
  const ignoredIds = [];
  for (const entry of rawList) {
    if (!entry || typeof entry !== 'object') continue;
    const rawId = typeof entry.id === 'string' ? entry.id : '';
    const id = expectedById.has(rawId) ? rawId : rawId.trim();
    if (!id || !expectedById.has(id)) {
      ignoredIds.push(rawId);
      continue;
    }
    if (results.has(id)) continue;
    const expected = expectedById.get(id);
    const year = resolvePaperYear({
      existingYear: expected.current?.year || '',
      aiYear: entry.year,
      title: expected.title,
      currentYear
    });
    const grade = normalizePaperGrade(entry.grade);
    const scope = normalizePaperScope(entry.scope, catalog);
    results.set(id, { id, year, grade, scope });
  }
  return { results, ignoredIds };
}

function splitPaperClassifyGroups(items, groupSize = PAPER_CLASSIFY_GROUP_SIZE) {
  const size = Math.max(1, Math.floor(Number(groupSize) || PAPER_CLASSIFY_GROUP_SIZE));
  const list = Array.isArray(items) ? items : [];
  const groups = [];
  for (let i = 0; i < list.length; i += size) groups.push(list.slice(i, i + size));
  return groups;
}

function friendlyPaperClassifyError(error) {
  if (!error) return '识别失败，请稍后重试';
  if (error instanceof SyntaxError) return '未能读懂 AI 返回的结果，请重试';
  const msg = String(error.message || '').trim();
  if (!msg) return '识别失败，请稍后重试';
  if (/请求超时|TimeoutError|AbortError/i.test(msg)) return '请求超时，请稍后重试';
  if (/连接失败/.test(msg)) return '无法连接 AI 服务，请检查网络和 AI 设置';
  if (/服务返回 401/.test(msg)) return 'AI 密钥无效或已过期，请检查 AI 设置';
  if (/服务返回 403/.test(msg)) return '当前 AI 账号没有访问权限，请检查 AI 设置';
  if (/服务返回 404/.test(msg)) return 'AI 地址或模型名称不正确，请检查 AI 设置';
  if (/服务返回 429/.test(msg)) return 'AI 请求过于频繁或额度不足，请稍后重试';
  if (/服务返回 50[234]/.test(msg)) return 'AI 服务暂时繁忙，请稍后重试';
  if (/服务返回 \d+/.test(msg)) return 'AI 服务暂时不可用，请稍后重试';
  if (/未能读懂|未返回有效内容/.test(msg)) return msg;
  return '识别失败，请稍后重试';
}

function formatPaperTagSummary(tags) {
  if (!tags) return '未分类';
  const parts = [tags.year, tags.grade, (tags.scope || '').trim()].filter(Boolean);
  return parts.length ? parts.join(' · ') : '未分类';
}

const questionAI = {
  data() {
    let profile = {}, token = '';
    try {
      profile = JSON.parse(localStorage.getItem(aiStorageKey() + ':ai-profile')) || {};
      // Older builds stored the key in localStorage. Remove it; keys live only in this tab.
      if (profile.rememberedKey) { delete profile.rememberedKey; localStorage.setItem(aiStorageKey() + ':ai-profile', JSON.stringify(profile)); }
      const session = JSON.parse(sessionStorage.getItem(aiStorageKey() + ':ai-session'));
      token = (session?.endpoint === profile.endpoint ? session?.token : '') || '';
    } catch { /* A fresh tab can still use the settings form. */ }
    const own={endpoint:profile.endpoint || '', model:profile.model || '', token, noKey:!!profile.noKey && !token};
    return {
      aiConnection:(token||own.noKey)?own:(sharedAI()||own),
      aiSharedModel:libraryServer?.aiModel||'', aiSharedReady:!!libraryServer?.aiShared, aiSharedKey:'', aiSharedNotice:'', aiSharedBusy:false,
      aiAddress:profile.endpoint || '', aiModel:profile.model || '', aiKey:token,
      aiNotice:'', aiKeyShown:false, aiTesting:false, aiDraftToken:0, aiBusy:false, aiDraftNotice:'', aiTagState:{},
      teachingDraft:'', teachingEditing:false, teachingBusy:false, teachingNotice:'', teachingToken:0,
      bioChapterScopes: buildBioChapterCatalog().map(c => c.scope),
      paperAiPoolIds: [], paperAiMode: 'missing', paperAiSource: 'papers', paperAiRows: [],
      paperAiBusy: false, paperAiRun: 0, paperAiProgress: '', paperAiSummary: '',
      tagAiBusy: false, tagAiNotice: '', tagAiRun: 0
    };
  },
  computed:{
    aiReady() { return !!(this.aiConnection.endpoint && this.aiConnection.model && (this.aiConnection.token || this.aiConnection.shared || this.aiConnection.noKey)); },
    manageableLivePapers() { return (this.livePapers || []).filter(id => this.canManagePaper(id)); },
    filteredManageablePapers() {
      const seen = new Set(), ids = [];
      for (const group of this.paperGroups || []) {
        for (const id of group.list || []) {
          if (!seen.has(id) && this.canManagePaper(id)) { seen.add(id); ids.push(id); }
        }
      }
      return ids;
    },
    paperAiMissingIds() { return this.paperAiPoolIds.filter(id => this.isPaperMissingClassify(id)); },
    paperAiSelectedCount() { return this.paperAiRows.filter(r => r.selected).length; },
    paperAiChangedCount() { return this.paperAiRows.filter(r => r.status === 'done' && this.paperClassifyRowChanged(r)).length; },
    paperAiFailedCount() { return this.paperAiRows.filter(r => r.status === 'error').length; },
    paperAiDoneCount() { return this.paperAiRows.filter(r => r.status === 'done').length; }
  },
  methods:{
    aiFormConnection() {
      const endpoint=aiEndpoint(this.aiAddress),model=this.aiModel.trim(),token=this.aiKey.trim();
      if(!model)throw Error('请填写模型名称。');
      return {endpoint,model,token,noKey:!token};
    },
    async testAIConnection(){
      if(this.aiTesting)return;
      this.aiTesting=true;
      this.aiNotice='正在用当前填写的模型发送一条文本测试…';
      const fields=[this.aiAddress,this.aiModel,this.aiKey];
      let message;
      try{
        const connection=this.aiFormConnection();
        await requestQuestionAI(connection,'连接测试，请只回复 OK。');
        message='测试成功，'+connection.model+' 已返回文本。';
      }catch(error){message='测试失败：'+(error instanceof TypeError?'API 地址格式不正确。':error.message)}
      this.aiTesting=false;
      this.aiNotice=fields.every((v,i)=>v===[this.aiAddress,this.aiModel,this.aiKey][i])?message:'参数已变更，请重新测试。';
    },
    saveAISettings() {
      try {
        const {token,...profile}=this.aiFormConnection();
        localStorage.setItem(aiStorageKey() + ':ai-profile', JSON.stringify(profile));
        sessionStorage.setItem(aiStorageKey() + ':ai-session', JSON.stringify({endpoint:profile.endpoint,token}));
        this.aiConnection = {...profile,token};
        this.aiNotice = '设置已保存。下次导入题目会自动识别知识点。';
        return true;
      } catch (error) { this.aiNotice = error instanceof TypeError ? 'API 地址格式不正确。' : error.message; }
    },
    clearAISettings() {
      sessionStorage.removeItem(aiStorageKey() + ':ai-session');
      localStorage.removeItem(aiStorageKey() + ':ai-profile');
      this.aiConnection = sharedAI() || {endpoint:'', model:'', token:'', noKey:false};
      this.aiKey = this.aiAddress = this.aiModel = '';
      this.aiNotice = this.aiConnection.shared ? '已改回使用管理员设置的共用 AI。' : '已断开连接。';
    },
    // The administrator's shared model and key, kept on the NAS.
    async saveSharedAI(clear=false) {
      if(this.aiSharedBusy)return;
      if(!clear && !this.aiSharedModel.trim()){this.aiSharedNotice='请填写模型名称。';return}
      if(!clear && !this.aiSharedReady && !this.aiSharedKey.trim()){this.aiSharedNotice='请填写 API 密钥。';return}
      if(clear && !confirm('清除共用 AI 设置？\n\n没有自己填写密钥的老师将不能使用 AI。'))return;
      this.aiSharedBusy=true;this.aiSharedNotice='';
      try{
        const r=await libraryPost('ai-settings',clear?{clear:true}:{model:this.aiSharedModel.trim(),key:this.aiSharedKey.trim()});
        const info=await r.json();
        libraryServer.aiModel=info.model;libraryServer.aiShared=info.shared;
        this.aiSharedModel=info.model||'';this.aiSharedReady=info.shared;this.aiSharedKey='';
        if(!this.aiConnection.token && !this.aiConnection.noKey)this.aiConnection=sharedAI()||{endpoint:'',model:'',token:'',noKey:false};
        this.aiSharedNotice=clear?'已清除共用 AI 设置。':'已保存。所有老师无需填写密钥即可使用 AI。';
      }catch(error){this.aiSharedNotice=error.message}finally{this.aiSharedBusy=false}
    },
    async testSharedAI() {
      const connection=sharedAI();
      if(!connection){this.aiSharedNotice='请先保存共用设置。';return}
      this.aiSharedBusy=true;this.aiSharedNotice='正在测试…';
      try{await requestQuestionAI(connection,'连接测试，请只回复 OK。');this.aiSharedNotice='测试成功，'+connection.model+' 已返回文本。'}
      catch(error){this.aiSharedNotice='测试失败：'+error.message}finally{this.aiSharedBusy=false}
    },
    knowledgeOf(q) { return [...new Set((this.fixes[q.id]?.knowledge || q.k || []).map(topicName).filter(Boolean))]; },
    async classifyQuestions(questions) {
      if (!this.aiReady) return;
      const connection = this.aiConnection;
      const known = [...new Set([...directoryTags, ...this.qs.flatMap(q => this.knowledgeOf(q))])];
      for (const q of questions) {
        if (this.aiConnection !== connection) break;
        if (this.aiTagState[q.id] === '识别中…' || this.knowledgeOf(q).length) continue;
        this.aiTagState[q.id] = '识别中…';
        try {
          const {text, images} = aiQuestionParts(q);
          const prompt = '识别此题主要考查的 1 至 3 个人教版高中生物知识点。优先使用下列已有名称，确实不匹配时可给出具体的新知识点。只返回 JSON 字符串数组，材料不足时返回 []。\n已有名称：' + known.join('、') + '\n题面：\n' + text;
          const reply = await requestQuestionAI(connection, prompt, images);
          const tags = JSON.parse(reply.trim().replace(/^\x60\x60\x60(?:json)?\s*/i,'').replace(/\s*\x60\x60\x60$/,''));
          if (!Array.isArray(tags) || tags.length > 3 || !tags.every(t => typeof t === 'string' && t.trim() && t.length <= 60)) throw Error('模型返回的知识点格式不正确。');
          if (!tags.length) throw Error('材料不足，未能判断知识点。');
          const latest = this.qs.find(row => row.id === q.id);
          if (this.aiConnection !== connection || !latest || latest.revision !== q.revision) throw Error('题目或设置已变更。');
          this.fixes[q.id] = {...this.fixes[q.id],knowledge:[...new Set(tags.map(t=>t.trim()))]};
          this.save();
          delete this.aiTagState[q.id];
        } catch (error) {
          this.aiTagState[q.id] = error instanceof SyntaxError ? '模型未返回有效的知识点列表。' : error.message;
          if (/连接失败|服务返回 (401|403|404|429)|请求超时/.test(error.message)) break;
        }
      }
    },
    async generateDraft(field) {
      this.beginFix(field,true);
      if (!this.aiReady) return;
      const q = this.detail, token = this.aiDraftToken;
      this.aiBusy = true;
      try {
        const draft = await requestQuestionAI(this.aiConnection,this.helper,aiQuestionParts(q).images);
        if (this.detail === q && token === this.aiDraftToken) {
          this.editValue = sciText(draft);
          this.aiDraftNotice = 'AI 草稿，可修改后确认采用。';
        }
      } catch (error) {
        if (token === this.aiDraftToken) this.aiDraftNotice = error.message;
      } finally { if (token === this.aiDraftToken) this.aiBusy = false; }
    },
    startTeachingNote(q) {
      this.teachingToken++;
      this.teachingBusy = false;
      this.teachingNotice = '';
      this.teachingDraft = this.teachingNoteOf(q);
      this.teachingEditing = true;
    },
    async generateTeachingNote(q) {
      if (!this.aiReady) { this.$refs.intakeAI?.showModal(); return; }
      const target = q || this.detail;
      if (!target) return;
      const token = ++this.teachingToken;
      this.teachingBusy = true;
      this.teachingEditing = true;
      this.teachingNotice = 'AI 正在提炼讲评要点…';
      try {
        const { text, images } = aiQuestionParts(target);
        const fix = this.fixes[target.id] || {};
        const ans = aiQuestionParts({ contentHtml: target.answerHtml, stem: fix.answer || target.answer }).text;
        const ana = aiQuestionParts({ contentHtml: target.analysisHtml, stem: fix.analysis || target.a }).text;
        const prompt = [
          '为高中生物教师生成这道题的课堂讲评备课要点，不要重复抄写已有答案和解析，聚焦授课抓手：',
          '请分 3 行精简输出：',
          '【切入点】审题关键信息与解题突破口（1-2句）',
          '【易错点】学生常见错因或干扰项陷阱（1-2句）',
          '【教材溯源】对应人教版教材核心概念或拓展提醒（1句）',
          '上下标直接用 Unicode（¹⁵N、CO₂、Ca²⁺），不使用 Markdown 星号。',
          '题面：\n' + text,
          ans ? '参考答案：' + ans : '',
          ana ? '参考解析：' + ana : ''
        ].filter(Boolean).join('\n');
        const reply = await requestQuestionAI(this.aiConnection, prompt, images);
        if (token !== this.teachingToken || this.detail?.id !== target.id) return;
        this.teachingDraft = sciText(reply);
        this.teachingNotice = '讲评要点草稿已生成，可编辑后保存（导出 PPT 时自动放入演讲者备注）。';
      } catch (error) {
        if (token === this.teachingToken) this.teachingNotice = error.message;
      } finally {
        if (token === this.teachingToken) this.teachingBusy = false;
      }
    },
    saveTeachingNote() {
      const q = this.detail;
      if (!q) return;
      const id = q.id, old = this.fixes[id], nextText = this.teachingDraft.trim();
      const updated = { ...old };
      if (nextText) updated.teachingNote = nextText;
      else delete updated.teachingNote;
      if (Object.keys(updated).length) this.fixes[id] = updated;
      else delete this.fixes[id];
      if (!this.persist(() => { if (old) this.fixes[id] = old; else delete this.fixes[id]; })) return;
      this.teachingEditing = false;
      this.teachingNotice = '';
      this.notify(nextText ? '讲评要点已保存' : '讲评要点已清除');
    },
    async copyTeachingNote() {
      try {
        await navigator.clipboard.writeText(this.teachingDraft || this.teachingNoteOf(this.detail));
        this.notify('已复制讲评要点');
      } catch {
        this.notify('复制失败，请手动选中复制');
      }
    },
    isPaperMissingClassify(id) {
      const t = this.paperTags?.[id] || {};
      return !String(t.grade || '').trim() || !String(t.scope || '').trim();
    },
    paperClassifyRowChanged(row) {
      if (!row) return false;
      const a = row.before || { year: '', grade: '', scope: '' };
      return (a.year || '').trim() !== (row.year || '').trim() ||
        (a.grade || '').trim() !== (row.grade || '').trim() ||
        (a.scope || '').trim() !== (row.scope || '').trim();
    },
    formatPaperTagSummary,
    buildPaperContext(id) {
      return buildPaperClassifyContext(id, {
        paperLabel: pid => this.paperLabel(pid),
        paperNotes: this.paperNotes,
        paperTags: this.paperTags,
        questions: this.liveQuestions || this.formalQuestions || this.qs || [],
        linkedRows: this.linkedRows || [],
        sourcesOf: q => this.sourcesOf(q),
        knowledgeOf: q => this.knowledgeOf(q),
        fixes: this.fixes
      });
    },
    promptConfigureAI() {
      const tip = '请先配置 AI 或确认共用 AI 已启用';
      this.aiNotice = tip;
      this.notify?.(tip);
      this.$refs?.intakeAI?.showModal?.();
      return false;
    },
    openPaperClassify(customIds = null, options = {}) {
      if (!this.aiReady) return this.promptConfigureAI();
      let pool;
      if (Array.isArray(customIds)) {
        const seen = new Set();
        pool = [];
        for (const id of customIds) {
          if (id && !seen.has(id) && this.canManagePaper(id)) { seen.add(id); pool.push(id); }
        }
      } else {
        pool = this.filteredManageablePapers;
      }
      if (!pool.length) {
        this.notify?.('当前列表里没有你可以分类的试卷');
        return false;
      }
      this.paperAiRun++;
      this.paperAiBusy = false;
      this.paperAiPoolIds = pool;
      this.paperAiSource = options.source || 'papers';
      const missingCount = pool.filter(id => this.isPaperMissingClassify(id)).length;
      this.paperAiMode = options.mode || (this.paperAiSource === 'batch' ? 'all' : (missingCount > 0 ? 'missing' : 'all'));
      this.rebuildPaperClassifyRows();
      this.paperAiProgress = '';
      this.paperAiSummary = '';
      this.$refs?.paperClassifyDialog?.showModal?.();
      if (options.autoStart) void this.runPaperClassify();
      return true;
    },
    openBatchPaperClassify() {
      if (this.batchBusy) return false;
      const ids = typeof this.collectBatchTagTargets === 'function' ? this.collectBatchTagTargets() : (this.batchTagTargets || []);
      if (!ids.length) return false;
      return this.openPaperClassify(ids, { source: 'batch', autoStart: true });
    },
    rebuildPaperClassifyRows() {
      const ids = this.paperAiMode === 'missing' ? this.paperAiMissingIds : this.paperAiPoolIds;
      this.paperAiRows = ids.filter(id => this.canManagePaper(id)).map(id => {
        const t = this.paperTags?.[id] || {};
        const before = {
          year: String(t.year || '').trim(),
          grade: String(t.grade || '').trim(),
          scope: String(t.scope || '').trim()
        };
        return {
          id,
          title: this.paperLabel(id),
          before,
          year: before.year,
          grade: before.grade,
          scope: before.scope,
          status: 'idle',
          error: '',
          selected: false
        };
      });
    },
    switchPaperClassifyMode(mode) {
      if (this.paperAiBusy || !['missing', 'all'].includes(mode)) return;
      if (mode === 'missing' && !this.paperAiMissingIds.length) return;
      this.paperAiMode = mode;
      this.rebuildPaperClassifyRows();
      this.paperAiProgress = '';
      this.paperAiSummary = '';
    },
    onPaperClassifyRowEdit(row) {
      if (!row || this.paperAiBusy || row.status === 'working') return;
      row.selected = this.paperClassifyRowChanged(row);
    },
    selectChangedPaperClassify() {
      if (this.paperAiBusy) return;
      for (const row of this.paperAiRows) {
        row.selected = row.status !== 'working' && this.paperClassifyRowChanged(row);
      }
    },
    clearPaperClassifySelection() {
      if (this.paperAiBusy) return;
      for (const row of this.paperAiRows) row.selected = false;
    },
    stopPaperClassify(silent = false) {
      const wasBusy = this.paperAiBusy;
      this.paperAiRun++;
      this.paperAiBusy = false;
      for (const row of this.paperAiRows) {
        if (row.status === 'working') row.status = 'idle';
      }
      if (wasBusy && !silent) {
        const doneCount = this.paperAiDoneCount;
        this.paperAiProgress = '';
        this.paperAiSummary = doneCount
          ? '已停止识别，已保留前面识别好的 ' + doneCount + ' 份结果。'
          : '已停止识别。';
      }
    },
    onClosePaperClassify() {
      this.stopPaperClassify(true);
    },
    async runPaperClassify(options = {}) {
      const retryFailedOnly = !!options.retryFailedOnly;
      if (this.paperAiBusy) return;
      if (!this.aiReady) { this.promptConfigureAI(); return; }
      if (!retryFailedOnly && !this.paperAiRows.length) this.rebuildPaperClassifyRows();
      const targetRows = (retryFailedOnly
        ? this.paperAiRows.filter(r => r.status === 'error')
        : this.paperAiRows).filter(r => this.canManagePaper(r.id));
      if (!targetRows.length) {
        this.paperAiSummary = retryFailedOnly ? '没有失败的试卷需要重试。' : '当前范围内没有需要识别的试卷。';
        return;
      }
      const run = ++this.paperAiRun;
      const connection = this.aiConnection;
      const catalog = buildBioChapterCatalog();
      const currentYear = typeof schoolYear === 'function' ? schoolYear() : '';
      this.paperAiBusy = true;
      this.paperAiSummary = '';
      if (typeof this.ensureQuestions === 'function' && (this.briefRecords || (typeof dataset !== 'undefined' && dataset?.questionsUrl))) {
        this.paperAiProgress = '正在读取试卷题目信息…';
        try { await this.ensureQuestions(); } catch {}
        if (run !== this.paperAiRun) return;
      }
      for (const row of targetRows) {
        row.year = row.before.year;
        row.grade = row.before.grade;
        row.scope = row.before.scope;
        row.status = 'idle';
        row.error = '';
        row.selected = false;
      }
      const groups = splitPaperClassifyGroups(targetRows, PAPER_CLASSIFY_GROUP_SIZE);
      const total = targetRows.length;
      let offset = 0;
      for (let gi = 0; gi < groups.length; gi++) {
        if (run !== this.paperAiRun) return;
        const group = groups[gi];
        const startNo = offset + 1, endNo = offset + group.length;
        const rangeText = startNo === endNo ? '第 ' + startNo + ' 份' : '第 ' + startNo + '–' + endNo + ' 份';
        this.paperAiProgress = 'AI 正在识别' + rangeText + '（共 ' + total + ' 份）…';
        for (const row of group) { row.status = 'working'; row.error = ''; }
        const items = group.map(r => this.buildPaperContext(r.id));
        const prompt = buildPaperClassifyPrompt(items, catalog, currentYear);
        try {
          const reply = await requestQuestionAI(connection, prompt);
          if (run !== this.paperAiRun) return;
          const { results } = parsePaperClassifyReply(reply, items, { currentYear, catalog });
          for (const row of group) {
            const res = results.get(row.id);
            if (!res) {
              row.status = 'error';
              row.error = 'AI 未返回这份试卷的分类结果，请重试或手动填写';
              row.selected = false;
            } else if (!res.grade && !res.scope) {
              row.year = res.year;
              row.grade = '';
              row.scope = '';
              row.status = 'error';
              row.error = '未能判断年级和范围，请手动填写或重试';
              row.selected = false;
            } else {
              row.year = res.year;
              row.grade = res.grade;
              row.scope = res.scope;
              row.status = 'done';
              row.error = '';
              row.selected = this.paperClassifyRowChanged(row);
            }
          }
        } catch (error) {
          if (run !== this.paperAiRun) return;
          const reason = friendlyPaperClassifyError(error);
          for (const row of group) {
            row.status = 'error';
            row.error = reason;
            row.selected = false;
          }
          if (/连接失败|服务返回 (401|403|404|429)/.test(error?.message || '')) {
            for (const restGroup of groups.slice(gi + 1)) {
              for (const row of restGroup) {
                row.status = 'error';
                row.error = reason;
                row.selected = false;
              }
            }
            break;
          }
        }
        offset += group.length;
      }
      if (run !== this.paperAiRun) return;
      this.paperAiBusy = false;
      this.paperAiProgress = '';
      const doneCount = this.paperAiDoneCount;
      const changedCount = this.paperAiChangedCount;
      const failedCount = this.paperAiFailedCount;
      this.paperAiSummary = '识别完成：' + doneCount + ' 份成功' +
        (doneCount ? (changedCount ? '（' + changedCount + ' 份有建议修改）' : '（当前分类均已准确）') : '') +
        (failedCount ? '，' + failedCount + ' 份失败，可重试失败项或手动补充' : '') + '。';
    },
    savePaperClassifyResults() {
      if (this.paperAiBusy) return false;
      const picked = this.paperAiRows.filter(r => r.selected && this.canManagePaper(r.id));
      if (!picked.length) {
        this.notify?.('没有可保存的已选试卷分类');
        return false;
      }
      const catalog = buildBioChapterCatalog();
      const snapshot = picked.map(r => [
        r.id,
        Object.hasOwn(this.paperTags, r.id),
        this.paperTags[r.id] ? { ...this.paperTags[r.id] } : undefined
      ]);
      const prevBatchNotice = this.batchTagNotice;
      for (const row of picked) {
        const rawYear = String(row.year || '').trim();
        const year = !rawYear ? '' : (isValidSchoolYear(rawYear) ? rawYear : (row.before?.year || ''));
        const grade = normalizePaperGrade(row.grade);
        const scope = normalizePaperScope(row.scope, catalog);
        const next = this.cleanTags({ year, grade, scope });
        if (next) this.paperTags[row.id] = next;
        else delete this.paperTags[row.id];
      }
      const undo = () => {
        for (const [id, had, old] of snapshot) {
          if (had) this.paperTags[id] = old;
          else delete this.paperTags[id];
        }
        this.batchTagNotice = prevBatchNotice;
      };
      if (!this.persist(undo)) return false;
      const msg = '已保存 ' + picked.length + ' 份试卷的新分类';
      if (this.paperAiSource === 'batch') this.batchTagNotice = msg;
      this.$refs?.paperClassifyDialog?.close?.();
      this.notify?.(msg);
      return true;
    },
    cancelTagAiClassify() {
      this.tagAiRun++;
      this.tagAiBusy = false;
      this.tagAiNotice = '';
    },
    async classifySinglePaperTag() {
      if (this.tagAiBusy || !this.tagId) return false;
      if (!this.canManagePaper(this.tagId)) {
        this.tagAiNotice = '这份试卷不是你导入的，无法修改分类。';
        return false;
      }
      if (!this.aiReady) {
        this.tagAiNotice = '请先配置 AI 或确认共用 AI 已启用';
        this.promptConfigureAI();
        return false;
      }
      const paperId = this.tagId;
      const run = ++this.tagAiRun;
      const connection = this.aiConnection;
      const catalog = buildBioChapterCatalog();
      const currentYear = typeof schoolYear === 'function' ? schoolYear() : '';
      this.tagAiBusy = true;
      this.tagAiNotice = 'AI 正在识别这份试卷的分类…';
      try {
        if (typeof this.ensureQuestions === 'function' && (this.briefRecords || (typeof dataset !== 'undefined' && dataset?.questionsUrl))) {
          try { await this.ensureQuestions(); } catch {}
          if (run !== this.tagAiRun || this.tagId !== paperId) return false;
        }
        const item = this.buildPaperContext(paperId);
        const prompt = buildPaperClassifyPrompt([item], catalog, currentYear);
        const reply = await requestQuestionAI(connection, prompt);
        if (run !== this.tagAiRun || this.tagId !== paperId) return false;
        const { results } = parsePaperClassifyReply(reply, [item], { currentYear, catalog });
        const res = results.get(paperId);
        if (!res || (!res.grade && !res.scope)) {
          this.tagAiNotice = '未能判断年级和范围，请手动填写或重试。';
          return false;
        }
        this.tagDraft = { year: res.year, grade: res.grade, scope: res.scope };
        this.tagAiNotice = '已填入 AI 建议，核对无误后点「保存分类」生效。';
        return true;
      } catch (error) {
        if (run !== this.tagAiRun || this.tagId !== paperId) return false;
        this.tagAiNotice = friendlyPaperClassifyError(error);
        return false;
      } finally {
        if (run === this.tagAiRun) this.tagAiBusy = false;
      }
    }
  }
};
