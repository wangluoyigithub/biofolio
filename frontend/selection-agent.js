// 中文原生智能体入口。所有数据请求都走登录后的同源业务接口；写入永远
// 先生成草案，再由教师明确确认，并交回 BIO-022 页面完成最终保存。
const agentAssistant={
  data(){return{agentExams:[],agentTarget:'',agentKind:'question',agentInstruction:'',agentRubricText:'',agentBusy:false,agentNotice:'',agentResult:null,agentDraft:null,agentOpen:false}},
  methods:{
    async openAgent(){
      this.agentOpen=true;this.agentNotice='';this.agentResult=null;
      if(this.agentExams.length)return;
      try{
        const r=await fetch('library/agent/state',{credentials:'same-origin',cache:'no-store'});
        if(!r.ok)throw Error('无法读取智能体状态');
        const data=await r.json();this.agentExams=data.exams||[];
      }catch(error){this.agentNotice=error.message||'智能体暂时不可用，请重试。'}
    },
    closeAgent(){if(!this.agentBusy)this.agentOpen=false},
    async runAgentRead(){
      if(!this.agentTarget){this.agentNotice='请先选一份题目或试卷。';return}
      this.agentBusy=true;this.agentNotice='正在读取本地资料…';this.agentResult=null;
      try{
        const r=await libraryPost('agent/read',{kind:this.agentKind,target:this.agentTarget});
        const data=await r.json();this.agentResult=data.data;this.agentNotice='已读取完成，结果只作参考。';
      }catch(error){this.agentNotice=error.message||'读取失败，请重试。'}finally{this.agentBusy=false}
    },
    async runAgentAnalysis(){
      if(!this.agentTarget){this.agentNotice='请先选一份题目或试卷。';return}
      this.agentBusy=true;this.agentNotice='正在检查本地资料…';this.agentResult=null;
      try{
        const r=await libraryPost('agent/analyze',{kind:this.agentKind,target:this.agentTarget});
        const data=await r.json();this.agentResult=data.analysis;this.agentNotice='本地检查完成，不会自动修改题目。';
      }catch(error){this.agentNotice=error.message||'检查失败，请重试。'}finally{this.agentBusy=false}
    },
    async makeAgentDraft(){
      if(!this.agentTarget||!this.agentInstruction.trim()){this.agentNotice='请填写目标和希望智能体做什么。';return}
      this.agentBusy=true;this.agentNotice='正在生成待核对草案…';this.agentDraft=null;
      try{
        const r=await libraryPost('agent/draft',{kind:this.agentKind,target:this.agentTarget,instruction:this.agentInstruction,proposedRubric:this.agentRubricText});
        const data=await r.json();this.agentDraft=data.draft;this.agentNotice='草案已生成，尚未写入正式资料。';
      }catch(error){this.agentNotice=error.message||'草案生成失败，请重试。'}finally{this.agentBusy=false}
    },
    async applyAgentDraft(){
      const d=this.agentDraft;if(!d||!confirm('这一步只会记录“交给 BIO-022 页面确认”的操作，不会绕过保护直接改正式评分数据。确认继续吗？'))return
      this.agentBusy=true;this.agentNotice='正在记录确认…';
      try{
        const r=await libraryPost('agent/apply',{draftId:d.draftId,confirmed:true,idempotencyKey:(crypto.randomUUID?.()||String(Date.now())),expectedHash:d.baseHash,reason:this.agentInstruction,newRubric:d.newRubric||this.agentRubricText});
        const data=await r.json();this.agentResult=data.result;this.agentNotice='已记录确认，请回到评分细则页面核对并完成受保护保存。';
      }catch(error){this.agentNotice=error.message||'确认失败，未写入。'}finally{this.agentBusy=false}
    }
  }
};
// A small DOM fallback keeps the entry usable in older embedded WebViews that
// do not activate Vue event bindings until the first navigation.
(function attachAgentFallback(){
  const attach=()=>{
    const launch=document.getElementById('agent-launch'), overlay=document.querySelector('[data-agent-overlay]');
    if(!launch||!overlay||overlay.dataset.fallbackAttached)return;
    overlay.dataset.fallbackAttached='1';
    const notice=()=>overlay.querySelector('[role="status"]');
    const result=()=>overlay.querySelector('.agent-result');
    const selects=overlay.querySelectorAll('select'), textarea=overlay.querySelector('textarea');
    const show=()=>{overlay.style.display='grid';overlay.setAttribute('aria-hidden','false');fetch('library/agent/state',{credentials:'same-origin'}).then(r=>r.json()).then(d=>{const list=d.exams||[];if(selects[1])selects[1].innerHTML='<option value="">请选择</option>'+list.map(e=>'<option value="'+String(e.id).replace(/"/g,'&quot;')+'">'+String(e.name||e.id).replace(/</g,'&lt;')+' · '+e.questionCount+' 题</option>').join('')}).catch(()=>{})};
    launch.addEventListener('click',e=>{e.preventDefault();show()});
    overlay.querySelector('#agent-close')?.addEventListener('click',()=>{overlay.style.display='none';overlay.setAttribute('aria-hidden','true')});
    const request=(path,body)=>fetch('library/'+path,{method:'POST',headers:{'Content-Type':'application/json','X-Biology-Library':'1'},body:JSON.stringify(body)}).then(async r=>{const d=await r.json();if(!r.ok)throw Error(d.error||'请求失败');return d});
    overlay.querySelector('[data-agent-action="read"]')?.addEventListener('click',async()=>{try{const d=await request('agent/read',{kind:selects[0]?.value||'question',target:selects[1]?.value||''});if(result())result().textContent=JSON.stringify(d.data||d,null,2);if(notice())notice().textContent='已读取完成，结果只作参考。'}catch(e){if(notice())notice().textContent=e.message}});
    overlay.querySelector('[data-agent-action="analyze"]')?.addEventListener('click',async()=>{try{const d=await request('agent/analyze',{kind:selects[0]?.value||'question',target:selects[1]?.value||''});if(result())result().textContent=JSON.stringify(d.analysis||d,null,2);if(notice())notice().textContent='本地检查完成，不会自动修改题目。'}catch(e){if(notice())notice().textContent=e.message}});
    overlay.querySelector('[data-agent-action="draft"]')?.addEventListener('click',async()=>{try{const d=await request('agent/draft',{kind:selects[0]?.value||'question',target:selects[1]?.value||'',instruction:textarea?.value||''});if(result())result().textContent=JSON.stringify(d.draft||d,null,2);if(notice())notice().textContent='草案已生成，尚未写入正式资料。'}catch(e){if(notice())notice().textContent=e.message}});
  };
  if(document.readyState==='loading')document.addEventListener('DOMContentLoaded',attach);else setTimeout(attach,0);
})();
