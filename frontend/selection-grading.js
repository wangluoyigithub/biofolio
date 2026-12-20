// Points and marking notes belong to the edition, never to the collected original.
// Keep text offsets so a blank split across Word runs still counts as one blank.
function questionLines(root){
  const lines=[];let text='',runs=[];
  function flush(){if(text.trim())lines.push({text,runs});text='';runs=[]}
  function read(node){
    if(node.nodeType===Node.TEXT_NODE){
      runs.push({node,start:text.length});text+=node.data;return;
    }
    const boundary=['P','DIV','BR','TD','TH','IMG'].includes(node.nodeName);
    if(boundary)flush();
    for(const child of node.childNodes)read(child);
    if(boundary)flush();
  }
  read(root);flush();return lines;
}
function blankLayout(q){
  const el=document.createElement('template');el.innerHTML=editionFace(q);
  const blanks=[],marks=[];let previous='',unit=1;
  for(const line of questionLines(el.content)){
    const text=line.text;
    // A blank may run onto a line of underscores that ends with (答出两点) or (答出…).
    const writingLine=/^\s*[_＿]{2,}(?:\s*[（(]\s*答出[^）)]*[）)])?[。．.\s]*$/.test(text);
    const continuation=writingLine && (!previous || /[_＿][。．.\s]*$/.test(previous) || (/^\s*＿{8,}/.test(text) && /[。！？]$/.test(previous)));
    for(const match of text.matchAll(/[（(]\s*(共|每空|本题)?\s*(\d+(?:\.\d+)?)\s*分\s*[）)]/g)){
      marks.push({line,start:match.index,end:match.index+match[0].length});
      if(match[1]==='每空')unit=Number(match[2]);
    }
    if(!continuation)for(const match of text.matchAll(/([_＿]{2,})(?:\s*[（(]\s*(\d+(?:\.\d+)?)\s*分\s*[）)])?/g)){
      blanks.push({line,end:match.index+match[1].length,original:Number(match[2])||null});
    }
    previous=text.trim();
  }
  return {el,blanks,marks,unit};
}
function initialBlankScores(q){
  const {blanks,unit}=blankLayout(q);
  return blanks.map(b=>b.original??unit).join('，');
}
function scoreRange(line,start,end){
  const locate=offset=>line.runs.findLast(run=>run.start<offset)||line.runs[0];
  const a=locate(start),b=locate(end),r=document.createRange();
  r.setStart(a.node,start-a.start);r.setEnd(b.node,end-b.start);
  return r;
}
function parseBlankScores(raw){
  const values=String(raw).trim().split(/[，,、\s]+/);
  if(!values.every(v=>/^\d+(?:\.5)?$/.test(v) && Number(v)>0 && Number(v)<=999))return null;
  return values.map(Number);
}
function markScheme(g,id){
  const row=g?.items[id];if(!row)return '';
  if(row.kind===0)return '判断正确得 '+row.points+' 分，错误或未答得 0 分。';
  if(row.kind===1)return '选对得 '+row.points+' 分，错选或未选得 0 分。';
  if(row.kind===2)return '全选对得 '+row.points+' 分，漏选且无错选得 '+g.partial+' 分，错选或未选得 0 分。';
  if(row.isDrawing)return '作图题按要素赋分，各要素依次为 '+row.parts.join('、')+' 分。';
  return '按作答顺序，各得分点依次为 '+row.parts.join('、')+' 分。';
}
function scoredFace(q,g){
  const rule=g?.items[q.id];
  if(!rule)return editionFace(q);
  const {el,marks,blanks}=blankLayout(q);
  const aligned=rule.kind===3 && blanks.length===rule.parts.length;
  // Build live ranges before editing, so DOM offsets follow earlier changes.
  const labels=aligned?blanks.map((b,i)=>({range:scoreRange(b.line,b.end,b.end),points:rule.parts[i]})):[];
  const oldMarks=marks.map(m=>scoreRange(m.line,m.start,m.end));
  for(const range of oldMarks.reverse())range.deleteContents();
  for(const {range,points} of labels.reverse()){
    if(points!==1)range.insertNode(document.createTextNode('（'+points+' 分）'));
  }
  if(rule.kind===3 && !aligned && !rule.isDrawing){
    const note=document.createElement('p');
    note.textContent='各得分点（按作答顺序）：'+rule.parts.join('、')+' 分';
    el.content.append(note);
  }
  return el.innerHTML;
}
function paperSections(items,grading){
  const groups=[];
  for(const q of items){
    const kind=basketSection(q);
    let group=groups.at(-1);
    if(!group||group.kind!==kind){group={kind,questions:[],points:0};groups.push(group)}
    group.questions.push(q);
    group.points+=grading?.items[q.id]?.points||0;
  }
  const numerals='一二三四五六七八九十';
  for(const [index,g] of groups.entries()){
    g.title=(numerals[index]||String(index+1))+'、'+basketSections[g.kind];
    if(!grading)continue;
    const rules={0:'每题 '+(grading.judgment||1)+' 分',1:'每题 '+grading.single+' 分',2:'每题 '+grading.multi+' 分，漏选且无错选得 '+grading.partial+' 分，错选或未选得 0 分'};
    let rule=rules[g.kind];
    if(g.kind===3){
      const values=[];
      for(const q of g.questions){
        const item=grading.items?.[q.id];
        if(item&&item.kind===3&&Array.isArray(item.parts))values.push(...item.parts);
      }
      if(!values.length||values.every(v=>v===1))rule='除特别注明外，每空 1 分';
      else if(values.every(v=>v===values[0]))rule='每空 '+values[0]+' 分';
      else rule='按空赋分';
    }
    g.title+='（'+(rule||'按题赋分')+'，共 '+g.points+' 分）';
  }
  return groups;
}
// Build a preview from the current draft. Never use a model-provided total.
function readMarkProposal(raw, draft, snapshot) {
  let plan;
  try {
    plan = JSON.parse(raw.trim().replace(/^```(?:json)?\s*|\s*```$/gi, ''));
  } catch {
    throw Error('AI 没有返回可应用的分值，请重新生成。');
  }
  if (typeof plan?.reason !== 'string' || !plan.reason.trim()) throw Error('AI 未说明调分理由，请重新生成。');
  const changes = [];
  const counts = kind => draft.rows.filter(row => row.kind === kind).length;
  let total = snapshot.total;
  for (const [key, label, kind] of [['single','单选每题',1], ['multi','多选全对',2], ['partial','多选漏选',2]]) {
    const value = plan[key];
    if (value === undefined || value === snapshot[key]) continue;
    if (!counts(kind) || !Number.isSafeInteger(value) || typeof value !== 'number' ||
        value < (key === 'partial' ? 0 : 1) || value > 999) throw Error('选择题建议须为有效整分，请重新生成。');
    changes.push({key, label, before:snapshot[key], after:value});
    if (key !== 'partial') total += counts(kind) * (value - snapshot[key]);
  }
  if (counts(2) && (plan.partial ?? snapshot.partial) >= (plan.multi ?? snapshot.multi)) throw Error('漏选分必须低于多选满分，请重新生成。');
  const seen = new Set();
  if (plan.questions !== undefined && !Array.isArray(plan.questions)) throw Error('大题调分格式有误，请重新生成。');
  for (const item of plan.questions || []) {
    const number = item?.number;
    const row = draft.rows[number - 1];
    if (!Number.isInteger(number) || row?.kind !== 3 || seen.has(number)) throw Error('大题题号无效或重复，请重新生成。');
    seen.add(number);
    const before = snapshot.items[row.id].parts;
    const after = item.parts;
    if (!Array.isArray(after) || before.length !== after.length ||
        !after.every(n => typeof n === 'number' && n > 0 && Number.isSafeInteger(n)) ||
        after.reduce((a,b)=>a+b,0) > 999) throw Error('第 '+number+' 题的空数有误或分值不是有效整分，请重新生成。');
    if (before.every((n,i)=>n===after[i])) continue;
    changes.push({number, label:'第 '+number+' 题各空', before:before.join('、'), after:after.join('、'), parts:after});
    total += after.reduce((a,b)=>a+b,0) - snapshot.items[row.id].points;
  }
  return {reason:plan.reason, changes, total, base:JSON.stringify(snapshot)};
}
const examGrading={
  data(){return {gradeHost:null,gradeReturnHash:'#compose',gradeControls:false,gradeIndex:-1,examOverride:null,draftMarks:null,overviewItem:null,gradeDraft:null,gradeError:'',gradeScope:null,gradeEdition:null,gradeIds:'',gradeProposal:null,gradeFeedback:'',gradeRequests:[],gradeBusy:false,gradeRun:0,gradeBaseline:'',gradeSaveBusy:false,gradeDialog:null,gradeDialogResolve:null,reviewNotice:null,lastReviewHash:(()=>{try{return sessionStorage.getItem('biofolio-last-review-hash')||''}catch{return ''}})()}},
  mounted(){
    this._gradeBeforeUnload=event=>{if(this.page==='评分细则'&&this.gradeDraft){event.preventDefault();event.returnValue=''}};
    window.addEventListener('beforeunload',this._gradeBeforeUnload);
    this._gradePackConflictHandler=info=>this.confirmGradingPackOverwrite(info);
    window.__biofolioConfirmGradingPackOverwrite=this._gradePackConflictHandler;
  },
  beforeUnmount(){
    if(this._gradeBeforeUnload)window.removeEventListener('beforeunload',this._gradeBeforeUnload);
    if(window.__biofolioConfirmGradingPackOverwrite===this._gradePackConflictHandler)delete window.__biofolioConfirmGradingPackOverwrite;
  },
  computed:{
    gradeGroups(){return this.gradeDraft?paperSections(this.gradeDraft.rows.map(row=>this.gradingQuestion(row.id)),this.gradeSnapshot):[]},
    gradeRow(){return this.gradeDraft?.rows[this.gradeIndex]},
    gradeReading(){
      const row=this.gradeRow;if(!row)return null;
      const q=this.gradingQuestion(row.id),fix=(this.gradeEdition?.fixes||this.fixes)[row.id]||{};
      return {face:scoredFace(q,this.gradeSnapshot),
        answer:q.answerHtml||plainBlocks(fix.answer||q.answer||'待补答案'),
        analysis:q.analysisHtml||plainBlocks(fix.analysis||q.a||'待补解析')};
    },
    examMode:{get(){return this.examOverride??this.examPurposes.includes(this.paperPurpose.trim())},set(value){this.examOverride=value}},
    overviewSections(){return this.overviewItem?paperSections(this.overviewItem.ids.map(id=>this.editionQuestion(id,this.overviewItem)).filter(Boolean),this.overviewItem.grading):[]},
    reviewHeadings(){
      if(!this.review)return {};
      const questions=this.review.ids.map(id=>this.editionQuestion(id)).filter(Boolean);
      return Object.fromEntries(paperSections(questions,this.review.grading).map(group=>[group.questions[0].id,group.title]));
    },
    gradeDirty(){return !!this.gradeDraft && this.gradeDraftSnapshot()!==this.gradeBaseline},
    gradeSnapshot(){
      const d=this.gradeDraft;if(!d)return null;
      const items={};let total=0;
      const valid=v=>typeof v==='number' && v>0 && Number.isSafeInteger(v*2) && v<=999;
      for(const row of d.rows){
        const parts=row.kind===3?parseBlankScores(row.allocation):[];
        if(!parts)return null;
        const points=row.kind===3?parts.reduce((a,b)=>a+b,0):row.kind===1?d.single:row.kind===0?(d.judgment||1):d.multi;
        if(!valid(points))return null;
        if(row.kind===2 && (typeof d.partial!=='number'||!Number.isSafeInteger(d.partial*2)||d.partial<0||d.partial>=points))return null;
        items[row.id]={kind:row.kind,parts,points,note:row.note.trim(),...(row.kind===3&&row.isDrawing?{isDrawing:true}:{})};total+=points;
      }
      return {judgment:d.judgment||1,single:d.single,multi:d.multi,partial:d.partial,target:d.target,total,items};
    }
  },
  methods:{
    markScheme,scoredFace,parseBlankScores,
    plainGradeText(text){return plainBlocks(text)},
    gradeDraftSnapshot(d=this.gradeDraft){
      if(!d)return '';
      return JSON.stringify({
        judgment:d.judgment??1,single:d.single,multi:d.multi,partial:d.partial,target:d.target??'',
        rows:d.rows.map(row=>({id:row.id,allocation:row.allocation??'',note:row.note??'',isDrawing:!!row.isDrawing}))
      });
    },
    gradeSnapshotIssue(){
      const d=this.gradeDraft;
      if(!d)return '评分草稿尚未准备好，请重新进入评分细则。';
      const valid=v=>typeof v==='number'&&v>0&&Number.isSafeInteger(v*2)&&v<=999;
      const has=kind=>d.rows.some(r=>r.kind===kind);
      if(has(0)&&!valid(d.judgment||1))return '判断题每题分值必须是大于 0 的整分或半分，请检查「整卷评分」。';
      if(has(1)&&!valid(d.single))return '单选题每题分值必须是大于 0 的整分或半分，请检查「整卷评分」。';
      if(has(2)&&!valid(d.multi))return '多选题全对分值必须是大于 0 的整分或半分，请检查「整卷评分」。';
      if(has(2)&&(typeof d.partial!=='number'||!Number.isSafeInteger(d.partial*2)||d.partial<0||d.partial>=d.multi))return '多选题漏选分必须是大于等于 0 且低于多选满分的整分或半分，请检查「整卷评分」。';
      for(let i=0;i<d.rows.length;i++){
        const row=d.rows[i];if(row.kind!==3)continue;
        const parts=parseBlankScores(row.allocation);
        if(!parts)return '第 '+(i+1)+' 题的'+(row.isDrawing?'各要素分值':'各空分值')+'格式不正确，请填写用逗号或空格分隔的正数（如 1，2，2）。';
        if(parts.reduce((a,b)=>a+b,0)>999)return '第 '+(i+1)+' 题各空分值合计超过 999 分，请检查分值。';
      }
      return '';
    },
    async askGradeDialog({title,message,buttons}){
      if(this.gradeDialogResolve){this.gradeDialogResolve(null);this.gradeDialogResolve=null}
      return new Promise(resolve=>{
        this.gradeDialogResolve=resolve;
        this.gradeDialog={title,message,buttons:buttons||[]};
        this.$nextTick(()=>{const d=this.$refs.gradeDialog;if(d&&!d.open)d.showModal()});
      });
    },
    answerGradeDialog(value){
      const d=this.$refs.gradeDialog;if(d?.open)d.close();
      const resolve=this.gradeDialogResolve;
      this.gradeDialogResolve=null;this.gradeDialog=null;
      if(resolve)resolve(value);
    },
    effectiveRubricText(id, edition=null){
      for(const fix of [this.fixes?.[id], edition?.fixes?.[id]]){
        const agent = typeof fix?.agentRubric === 'string' ? fix.agentRubric.trim() : '';
        if (agent) return agent;
      }
      const note = edition?.grading?.items?.[id]?.note;
      return typeof note === 'string' ? note.trim() : '';
    },
    showGradeSnapshotError(){
      const issue=this.gradeSnapshotIssue()||'请核对分值，每道大题至少填写一个得分点。';
      this.gradeError=issue;
      this.notify(issue);
      void this.askGradeDialog({title:'无法保存评分细则',message:issue,buttons:[{value:'ok',label:'我知道了',primary:true}]});
    },
    clearGradeState(){
      this.gradeHost=null;this.gradeRun++;this.gradeBusy=false;this.gradeSaveBusy=false;
      this.gradeDraft=null;this.gradeEdition=null;this.gradeScope=null;this.gradeIds='';
      this.gradeIndex=-1;this.gradeControls=false;this.gradeProposal=null;this.gradeError='';
      this.gradeFeedback='';this.gradeRequests=[];this.gradeBaseline='';this.overviewItem=null;
    },
    beginGrading(questions,scope=null,edition=null){
      if(!questions.length||questions.some(q=>!q)){this.notify('请等卷内题目载入后再设置评分');return false}
      const ids=JSON.stringify(questions.map(q=>[q.id,q.revision||0]));
      const same=this.gradeDraft && ids===this.gradeIds && this.gradeEdition?.id===edition?.id && JSON.stringify(scope)===JSON.stringify(this.gradeScope);
      if(location.hash!=='#grading')this.gradeReturnHash=location.hash||(edition?'#review/'+encodeURIComponent(edition.id):'#compose');
      this.gradeControls=false;this.gradeIndex=-1;
      if(!same){
        const prior=edition?edition.grading:this.draftMarks;
        this.gradeEdition=edition;this.gradeScope=scope;this.gradeIds=ids;
        this.gradeProposal=null;this.gradeError=this.gradeFeedback='';this.gradeRequests=[];this.gradeRun++;this.gradeBusy=false;
        this.gradeDraft={judgment:prior?.judgment??1,single:prior?.single??2,multi:prior?.multi??3,partial:prior?.partial??1,target:prior?.target??'',rows:questions.map(q=>{
          const kind=basketSection(q),old=prior?.items[q.id];
          const original=String(q.stem||'').match(/^\s*(?:\d+[．.]\s*)?[（(](\d+(?:\.\d+)?)\s*分[）)]/);
          return {id:q.id,kind,stem:q.stem,original:original?Number(original[1]):null,allocation:kind===3?(old?.parts.join('，')??initialBlankScores(q)):'',note:this.effectiveRubricText(q.id,edition)||old?.note||'',isDrawing:kind===3?Boolean(old?.isDrawing || q.type==='作图题' || q.category==='作图题'):false};
        })};
        this.gradeBaseline=this.gradeDraftSnapshot();
      }
      if(this.$refs.scopeDialog?.open)this.$refs.scopeDialog.close();
      location.hash='grading';
      this.syncPage();
      return true;
    },
    async closeGradeTab(skipNav=false){
      if(skipNav){
        this.gradeHost=null;this.gradeRun++;this.gradeBusy=false;this.gradeSaveBusy=false;
        return;
      }
      if(this.gradeEdition){
        const edition=this.gradeEdition;
        if(this.gradeDirty){
          const choice=await this.askGradeDialog({
            title:'放弃修改并返回',
            message:'还有未保存的评分细则改动，放弃后本次修改会丢失，确定返回吗？',
            buttons:[
              {value:'keep',label:'继续修改'},
              {value:'discard',label:'放弃并返回',danger:true}
            ]
          });
          if(choice!=='discard')return;
        }
        this.clearGradeState();
        if(location.hash==='#grading'){
          location.hash='review/'+encodeURIComponent(edition.id);
          this.syncPage();
        }
        return;
      }
      this.gradeHost=null;this.gradeRun++;this.gradeBusy=false;
      if(location.hash==='#grading'){
        const back=this.gradeReturnHash||'#compose';
        location.hash=back.replace(/^#/,'');
        this.syncPage();
      }
    },
    selectGrade(index){
      this.gradeControls=false;this.gradeIndex=index;
      this.$nextTick(()=>{for(const pane of document.querySelectorAll('.grade-work .grade-pane'))pane.scrollTop=0});
    },
    gradingQuestion(id){
      return this.gradeEdition?this.editionQuestion(id,this.gradeEdition):this.qs.find(q=>q.id===id);
    },
    async draftRule(row){
      if(row.kind!==3)return;
      const run=this.gradeRun;
      const previous=row.proposal?.note||row.note;
      const feedback=(row.feedback||'').trim();
      row.busy=true;row.error='';
      try{
        const q=this.gradingQuestion(row.id),fix=this.gradeEdition?.fixes?.[row.id]||this.fixes[row.id]||{};
        const parts=parseBlankScores(row.allocation);
        if(!parts)throw Error('请先填好本卷各空分值，再起草细则。');
        if(!parts.every(Number.isInteger))throw Error('AI 细则按整分起草，请先把本卷各空分值改为整数。');
        const points=parts.reduce((sum,value)=>sum+value,0);
        const grading={items:{[q.id]:{kind:3,parts,points}}};
        const face=aiQuestionParts({contentHtml:scoredFace(q,grading)});
        const answer=aiQuestionParts({contentHtml:q.answerHtml,stem:fix.answer||q.answer});
        const analysis=aiQuestionParts({contentHtml:q.analysisHtml,stem:fix.analysis||q.a});
        if(!answer.text && !answer.images.length)throw Error('请先补充参考答案，再起草评分细则。');
        const prompt=row.isDrawing
          ? '本卷本题为高中生物作图题，满分 '+points+' 分，各作图得分要素分值依次为 '+parts.join('、')+' 分。分值已由教师确定，原卷及参考材料中的分数仅是历史标注。按本卷分值逐项说明必须画出的作图要素及给分条件（如坐标轴标注、箭头方向、曲线趋势等），部分给分也只用整数，不给半分。各要素的分数由系统显示。按顺序只返回 JSON {"items":[{"rule":"要素名与给分条件"}]}，一个得分要素一项。确实缺少作答依据时返回 {"error":"缺少什么依据"}。题面：'+face.text+'。答案：'+answer.text+'。解析：'+analysis.text
          : '本卷本题满分 '+points+' 分，各空分值依次为 '+parts.join('、')+' 分。分值已由教师确定，原卷及参考材料中的分数仅是历史标注。按本卷分值逐空说明答到什么才给分，部分给分也只用整数，不给半分。可说明合理同义表述。各空的分数由系统显示。按顺序只返回 JSON {"items":[{"rule":"给分条件"}]}，一个空一项。确实缺少作答依据时返回 {"error":"缺少什么依据"}。题面：'+face.text+'。答案：'+answer.text+'。解析：'+analysis.text;
        const raw=await requestQuestionAI(this.aiConnection,prompt+'\n当前草案与教师意见：'+JSON.stringify({当前草案:previous,此前意见:row.requests||[],本次意见:feedback}),[...face.images,...answer.images,...analysis.images]);
        if(run!==this.gradeRun)return;
        const data=JSON.parse(raw.trim().replace(/^```(?:json)?\s*|\s*```$/gi,''));
        if(data.error)throw Error(String(data.error));
        if(!Array.isArray(data.items)||data.items.length!==parts.length||
           !data.items.every((item,i)=>typeof item?.rule==='string' && item.rule.trim() &&
             (item.points===undefined || item.points===parts[i])))throw Error('AI 返回的细则与本卷各空分值不一致，请重新起草。');
        // Only match score expressions, so scientific quantities such as 0.5 mol remain valid.
        const fractionalMark=/(?:半\s*分|[点點][五伍]\s*分|(?:\d*\.\d*[1-9]\d*|\d+\s*\/\s*\d+)\s*分)/;
        if(data.items.some(item=>fractionalMark.test(item.rule.normalize('NFKC'))))throw Error('AI 细则中包含非整分，请按整分重新起草。');
        if(feedback)(row.requests||=[]).push(feedback);
        row.feedback='';
        const note=data.items.map((item,i)=>item.rule+'（'+parts[i]+' 分）').join('\n');
        row.proposal={base:parts.join(','),note};
        (row.dialogue||=[]).push({teacher:feedback||'起草本题细则',reply:note});
      }catch(e){if(run===this.gradeRun)row.error=e.message}finally{row.busy=false}
    },
    async suggestMarks(){
      if(this.gradeBusy || !this.gradeSnapshot)return;
      const d=this.gradeDraft,g=this.gradeSnapshot,run=++this.gradeRun;
      const feedback=this.gradeFeedback.trim();
      const requests=feedback?[...this.gradeRequests,feedback]:this.gradeRequests;
      const previous=this.gradeProposal;
      this.gradeError='';this.gradeBusy=true;
      try{
        const rows=d.rows.map((r,i)=>{
          const q=this.gradingQuestion(r.id),fix=(this.gradeEdition?.fixes||this.fixes)[r.id]||{};
          return {题号:i+1,题型:basketSections[r.kind],满分:g.items[r.id].points,题面:aiQuestionParts({contentHtml:scoredFace(q,g)}).text,答案:fix.answer||q.answer||aiQuestionParts({contentHtml:q.answerHtml}).text,解析:fix.analysis||q.a||aiQuestionParts({contentHtml:q.analysisHtml}).text,...(r.kind===3?{各空分值:r.allocation}:{})};
        });
        const sections=paperSections(d.rows.map(r=>this.gradingQuestion(r.id)),g).map(s=>s.title);
        const prompt='为高中生物教师建议怎样调整本卷分值。单选题、多选题和大题均可调整，只考虑卷中实际存在的题型。单选、多选各自统一每题分值，调整时按该类题数计算总分变化，不要单独调整某道选择题。多选漏选分必须小于每题满分，错选或未选得0分，改漏选分不改变卷面总分。大题可以针对具体空的独立得分点调分。所有建议分值只用整数，包括漏选分和各空分。每题每空满分至少1分。依据考查内容和各类题权重给出合理方案，列明改前、改后、理由和复算后的总分；不必每类都改。不能合理达到目标时说明差额并建议增减题，不编造题目。当前总分 '+g.total+'，目标 '+d.target+'。当前各类评分：'+sections.join('；')+'。卷内题目：\n'+JSON.stringify(rows);
        const format='只返回 JSON 对象。reason 是简短中文理由。只提供相对当前实际分值需要调整的字段：single 单选每题、multi 多选全对、partial 漏选（均为数字）；questions 数组每项为 {"number":本卷题号,"parts":[按原空序的全部新分值]}，不可改变空数。无法满足时在 reason 中说明。不使用 Markdown 或 LaTeX。';
        const context={历次教师意见:requests,上次建议:previous?{理由:previous.reason,调整:previous.changes}:null};
        const result=await requestQuestionAI(this.aiConnection,prompt+'\n'+format+'\n'+JSON.stringify(context));
        if(run!==this.gradeRun)return;
        if(JSON.stringify(g)!==JSON.stringify(this.gradeSnapshot))throw Error('评分已修改，请按当前分值重新生成。');
        this.gradeProposal=readMarkProposal(result,d,g);
        this.gradeRequests=requests;this.gradeFeedback='';
      }catch(e){if(run===this.gradeRun)this.gradeError=e.message}
      finally{if(run===this.gradeRun)this.gradeBusy=false}
    },
    applyMarkProposal(){
      const proposal=this.gradeProposal;
      if(!proposal || this.gradeBusy || !proposal.changes.length ||
          proposal.base!==JSON.stringify(this.gradeSnapshot))return;
      for(const change of proposal.changes){
        if(change.key)this.gradeDraft[change.key]=change.after;
        else this.gradeDraft.rows[change.number-1].allocation=change.parts.join('，');
      }
      this.gradeProposal=null;this.gradeRequests=[];this.gradeFeedback='';
      const gap=this.gradeDraft.target-proposal.total;
      this.gradeError=gap?'已应用，当前合计 '+proposal.total+' 分，'+(gap>0?'距目标还差 ':'超出目标 ')+Math.abs(gap)+' 分。':'已应用，已达到目标总分。';
    },
    gradingCopyName(raw=''){
      const existing=new Set(this.editions.map(e=>String(e.name||'').trim()));
      let base=String(raw||'未命名试卷').trim();
      let had=false;
      const anySuffix=/（评分版(?:\s*\d+)?）/g;
      if(anySuffix.test(base)){had=true;base=base.replace(anySuffix,'').replace(/\s{2,}/g,' ').trim()}
      base=base||'未命名试卷';
      if(!had){
        const first=base+'（评分版）';
        if(!existing.has(first))return first;
        for(let n=2;;n++){
          const candidate=base+'（评分版 '+n+'）';
          if(!existing.has(candidate))return candidate;
        }
      }
      for(let n=2;;n++){
        const candidate=base+'（评分版 '+n+'）';
        if(!existing.has(candidate))return candidate;
      }
    },
    async confirmGradingPackOverwrite(info={}){
      const batches=Number(info?.batchCount)||0;
      const countText='（及 '+batches+' 批阅卷成绩）';
      const choice=await this.askGradeDialog({
        title:'批改包覆盖确认',
        message:'这份试卷已有旧批改包'+countText+'，直接覆盖会影响已印出的旧卷。只有在确认纸卷尚未印出时，才点『确认覆盖』。',
        buttons:[
          {value:'cancel',label:'取消（保留旧包）'},
          {value:'confirm',label:'确认覆盖',danger:true}
        ]
      });
      return choice==='confirm';
    },
    async saveGradeDraftSnapshot(){
      const edition=this.gradeEdition;
      const g=this.gradeSnapshot;
      if(!edition||!g)return null;
      const oldPaperId=await computePaperId(edition);
      const newPaperId=await computePaperId({...edition,grading:g});
      return {edition,grading:g,oldPaperId,newPaperId};
    },
    async requestSaveGradeInPlace(){
      if(this.gradeSaveBusy||!this.gradeEdition)return;
      const g=this.gradeSnapshot;
      if(!g){this.showGradeSnapshotError();return}
      if(g.target!==''&&g.target!==g.total){this.gradeError='合计与目标总分不符，请调整分值或清空目标。';return}
      const edition=this.gradeEdition;
      const dirty=this.gradeDirty;
      this.gradeSaveBusy=true;
      let oldPaperId='',newPaperId='',packExists=false,batchCount=0,localStats=false;
      try{
        oldPaperId=await computePaperId(edition);
        newPaperId=await computePaperId({...edition,grading:g});
        const status=libraryServer&&typeof fetchGradingPackStatusFromServer==='function'
          ? await fetchGradingPackStatusFromServer(oldPaperId).catch(()=>null)
          : null;
        localStats=Array.isArray(edition.stats)&&edition.stats.length>0;
        const knownRemote=this.remoteGradingStats?.editionId===edition.id?Number(this.remoteGradingStats?.batchCount)||0:0;
        packExists=status?.exists===true;
        batchCount=Math.max(Number(status?.batchCount)||0,knownRemote);
      }catch(e){
        this.gradeSaveBusy=false;
        this.gradeError='无法计算或核对试卷编号：'+(e?.message||e);
        this.notify(this.gradeError);
        return;
      }
      this.gradeSaveBusy=false;
      const hasOld=packExists||batchCount>0||localStats;
      const changedId=oldPaperId!==newPaperId;
      if(dirty&&changedId&&hasOld){
        const choice=await this.askGradeDialog({
          title:'修改分值会影响试卷编号',
          message:'修改分值/空数后会生成新的试卷编号。如果纸卷已经印出，旧卷仍按原编号阅卷、原成绩留在原编号下；新卷保存后需要重新导出并同步批改包、重印带新二维码的卷子。',
          buttons:[
            {value:'update',label:'确认更新本卷',primary:true},
            {value:'copy',label:'改用另存为新卷（保留旧卷）'},
            {value:'cancel',label:'取消'}
          ]
        });
        if(choice==='update')return this.saveGradeInPlace();
        if(choice==='copy')return this.saveGradeAsCopy();
        return;
      }
      if(dirty&&!changedId&&hasOld){
        const choice=await this.askGradeDialog({
          title:'已印旧卷保护',
          message:'这份试卷已经有同步过的批改包或阅卷成绩，且本次修改不会改变试卷编号。如果纸卷已经印出，后续覆盖同步会改变旧卷阅卷标准——建议『另存为新卷』；只有尚未印卷时才选『确认更新本卷』。',
          buttons:[
            {value:'copy',label:'另存为新卷（推荐保护旧卷）',primary:true},
            {value:'update',label:'确认更新本卷（尚未印卷）'},
            {value:'cancel',label:'取消'}
          ]
        });
        if(choice==='copy')return this.saveGradeAsCopy();
        if(choice==='update')return this.saveGradeInPlace();
        return;
      }
      return this.saveGradeInPlace();
    },
    async saveGradeInPlace(){
      if(this.gradeSaveBusy)return false;
      const g=this.gradeSnapshot;
      if(!g){this.showGradeSnapshotError();return false}
      if(g.target!==''&&g.target!==g.total){this.gradeError='合计与目标总分不符，请调整分值或清空目标。';return false}
      const edition=this.gradeEdition;
      if(!edition)return false;
      this.gradeSaveBusy=true;
      try{
        const oldPaperId=await computePaperId(edition);
        const newPaperId=await computePaperId({...edition,grading:g});
        const prev={grading:edition.grading,updatedAt:edition.updatedAt,statsStale:edition.statsStale,date:edition.date,name:edition.name,id:edition.id};
        edition.grading=JSON.parse(JSON.stringify(g));
        edition.updatedAt=new Date().toLocaleString('zh-CN');
        if(oldPaperId!==newPaperId&&Array.isArray(edition.stats)&&edition.stats.length)edition.statsStale=true;
        const prevFixes={};
        for(const id of Object.keys(g.items||{})){
          const fix=this.fixes?.[id];
          if(!fix || typeof fix.agentRubric!=='string')continue;
          prevFixes[id]=fix;
          const nextNote=String(g.items[id]?.note||'').trim();
          const nextFix={...fix};
          if(nextNote)nextFix.agentRubric=nextNote;else delete nextFix.agentRubric;
          if(Object.keys(nextFix).length)this.fixes[id]=nextFix;else delete this.fixes[id];
        }
        const undo=()=>{
          if(prev.grading===undefined)delete edition.grading;else edition.grading=prev.grading;
          if(prev.updatedAt===undefined)delete edition.updatedAt;else edition.updatedAt=prev.updatedAt;
          if(prev.statsStale===undefined)delete edition.statsStale;else edition.statsStale=prev.statsStale;
          edition.date=prev.date;edition.name=prev.name;edition.id=prev.id;
          for(const [id,fix] of Object.entries(prevFixes))this.fixes[id]=fix;
        };
        try{this.save(undo)}catch(e){undo();this.gradeError=e.message;this.notify(e.message);return false}
        const id=edition.id;
        const notice=oldPaperId!==newPaperId
          ? '评分细则已更新，试卷编号已变化；如需最新卷面或批改包，请重新导出并同步批改包、重印带新二维码的卷子。'
          : '评分细则已更新；如需最新卷面或批改包，请重新导出。';
        this.reviewNotice={id,text:notice};
        this.clearGradeState();
        this.lastReviewHash='#review/'+encodeURIComponent(id);
        try{sessionStorage.setItem('biofolio-last-review-hash',this.lastReviewHash)}catch{}
        location.hash='review/'+encodeURIComponent(id);
        this.syncPage();
        if(libraryServer&&typeof this.loadRemoteGradingStats==='function')void this.loadRemoteGradingStats(edition);
        this.notify(notice);
        return true;
      }finally{this.gradeSaveBusy=false}
    },
    async requestSaveGradeAsCopy(){
      if(this.gradeSaveBusy||!this.gradeEdition)return;
      const g=this.gradeSnapshot;
      if(!g){this.showGradeSnapshotError();return}
      if(g.target!==''&&g.target!==g.total){this.gradeError='合计与目标总分不符，请调整分值或清空目标。';return}
      return this.saveGradeAsCopy();
    },
    async saveGradeAsCopy(){
      if(this.gradeSaveBusy)return false;
      const g=this.gradeSnapshot;
      if(!g){this.showGradeSnapshotError();return false}
      if(g.target!==''&&g.target!==g.total){this.gradeError='合计与目标总分不符，请调整分值或清空目标。';return false}
      const src=this.gradeEdition;
      if(!src)return false;
      this.gradeSaveBusy=true;
      try{
        const copy=JSON.parse(JSON.stringify(src));
        copy.id=selectionUUID();
        copy.name=this.gradingCopyName(src.name);
        copy.date=new Date().toLocaleString('zh-CN');
        copy.updatedAt=new Date().toLocaleString('zh-CN');
        copy.grading=JSON.parse(JSON.stringify(g));
        delete copy.stats;
        delete copy.statsStale;
        const undo=()=>{const idx=this.editions.indexOf(copy);if(idx>=0)this.editions.splice(idx,1)};
        this.editions.unshift(copy);
        try{this.save(undo)}catch(e){undo();this.gradeError=e.message;this.notify(e.message);return false}
        const notice='已另存为新卷「'+copy.name+'」。原卷及其批改包、成绩保持不变；新卷未带入旧卷成绩，需重新导出并同步批改包。';
        this.reviewNotice={id:copy.id,text:notice};
        this.clearGradeState();
        this.lastReviewHash='#review/'+encodeURIComponent(copy.id);
        try{sessionStorage.setItem('biofolio-last-review-hash',this.lastReviewHash)}catch{}
        location.hash='review/'+encodeURIComponent(copy.id);
        this.syncPage();
        this.notify('已另存为新卷「'+copy.name+'」，原卷及其批改包、成绩未受影响');
        return true;
      }finally{this.gradeSaveBusy=false}
    },
    finishGrading(){
      const g=this.gradeSnapshot;
      if(!g){this.showGradeSnapshotError();return}
      if(g.target!==''&&g.target!==g.total){this.gradeError='合计与目标总分不符，请调整分值或清空目标。';return}
      if(this.gradeEdition){void this.requestSaveGradeInPlace();return}
      this.draftMarks=g;
      if(!this.saveEdition(this.gradeScope,g)){this.gradeError=this.msg;return}
    }
  }
};
