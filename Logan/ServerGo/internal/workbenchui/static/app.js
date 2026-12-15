import {virtualEvents} from './virtual-events.mjs';
import {filterIssues,eventSummary,createNavigation,beijingInput,beijingISO,unavailableReason} from './reader-state.mjs';
import {pageDiagnostic,groupPageAttempts,filterPageAttempt} from './page-diagnostics.mjs';
import {createCollectionUI} from './collection.mjs';
import {collectionActive} from './collection-state.mjs';
import {createDraftAutosaver,pick as pickDraft} from './drafts.mjs';
import {preflightFiles,uploadRequest,storageDescription} from './upload.mjs';
import {createAPI,idempotencyKey,supportedFormats,filtersQuery,evidenceDelta,evidenceChanges,readable,active,list} from './api.mjs';
const $=id=>document.getElementById(id);
const route=new URLSearchParams(location.hash.slice(1));
const state={token:sessionStorage.getItem('logan-workbench-token')||'',project:route.get('project')||'',session:null,workspace:{},page:route.get('page')||'reader',tool:route.get('tool')||'evidence',issueId:route.get('issue')||'',runId:route.get('run')||'',eventId:route.get('event')||'',pageAttemptId:route.get('attempt')||'',issueQuery:'',events:[],total:0,nextCursor:'',histogram:null,filters:{},selected:new Set(),eventDetails:null,source:null,draft:null,handoffKeys:new Map(),handoffEdits:new Map(),pendingImportId:route.get('batch')||'',eventsLoading:false,busy:false,library:false,issueDetail:route.get('detail')==='1',issueRuns:{},parseAssetId:route.get('asset')||'',aiDrafts:{},aiIncludeSource:{}};
if(!['reader','issues','collection'].includes(state.page))state.page='reader';
if(!['ai','source','evidence','collect','verify','handoff','parse','result'].includes(state.tool))state.tool='evidence';
const api=createAPI({token:()=>state.token,project:()=>state.project});
const names={investigating:'调查中',awaiting_fix:'待修复',reopened:'重新调查',awaiting_verification:'待验证',resolved:'已解决',queued:'排队中',running:'处理中',succeeded:'完成',partial:'部分完成',failed:'失败',canceled:'已取消',completed:'完成',interrupted:'已中断',supported:'支持',refuted:'反驳',uncertain:'无法确定',pass:'通过',fail:'未通过',fact:'日志事实',hypothesis:'候选假设',inference:'推断',matched:'已匹配',candidate:'候选，尚未核验',missing:'缺少映射',unavailable:'当前不可用',available:'可用',pending:'待验证',created:'新建问题',edited:'编辑问题',handoff:'保存调查更新'};
const text=v=>v===null||v===undefined||v===''?'未知':String(v);
const label=v=>names[v]||text(v);
const all=key=>state.workspace[key]||[];
const issue=()=>all('issues').find(x=>x.id===state.issueId);
const run=()=>all('parseRuns').find(x=>x.id===state.runId);
const asset=()=>all('assets').find(x=>x.id===(run()?.assetId||state.parseAssetId));
const expired=object=>Boolean(object?.expiresAt&&Date.parse(object.expiresAt)<=Date.now());
const currentEvidence=()=>all('evidence').filter(x=>issue()?.evidenceIds?.includes(x.id));
function el(tag,attrs={},...children){const n=document.createElement(tag);for(const [k,v] of Object.entries(attrs)){if(k==='class')n.className=v;else if(k.startsWith('on'))n.addEventListener(k.slice(2).toLowerCase(),event=>{if(k==='onClick'||k==='onChange')navigation.capture();v(event);});else if(k==='checked'||k==='disabled'||k==='selected'||k==='hidden')n[k]=Boolean(v);else if(v!==undefined)n.setAttribute(k,v);}for(const child of children.flat(Infinity)){if(child!==null&&child!==undefined)n.append(child instanceof Node?child:document.createTextNode(String(child)));}return n;}
const button=(title,fn,kind='',disabled=false)=>el('button',{type:'button',class:kind,disabled,onClick:()=>task(fn)},title);
const pill=value=>el('span',{class:'badge pill '+value},label(value));
const note=value=>el('p',{class:'muted'},value);
const empty=value=>el('div',{class:'empty'},value);
const heading=(title,...actions)=>el('div',{class:'section-head'},el('h2',{},title),el('div',{class:'actions'},actions));
const pre=value=>el('pre',{},typeof value==='string'?value:JSON.stringify(value,null,2));
function notify(message,error=false){$('notice').className=error?'error':'';$('notice').textContent=message;}
function clearContent(){state.readController?.abort();state.window?.stop?.();state.pageIndex=null;state.restoreWindow=0;state.pendingReadingView=null;state.connection={status:'unknown'};state.workspace={};state.window=null;state.events=[];state.pageAttemptId='';state.parseAssetId='';state.filters={};state.eventsReadKey='';state.pageAttempts=[];state.issueQuery='';state.attemptsReadKey='';state.assetQuery='';state.assetStatus='';state.newSDKAssets=0;state.total=0;state.nextCursor='';state.histogram=null;state.eventId='';state.eventsLoading=false;state.issueRuns={};state.eventsRequest=(state.eventsRequest||0)+1;state.eventDetails=null;state.source=null;state.draft=null;state.selected.clear();state.handoffEdits.clear();state.handoffKeys.clear();state.aiDrafts={};state.aiIncludeSource={};for(const saver of draftAutosavers.values())saver.dispose();draftAutosavers.clear();if($('dialog').open)$('dialog').close();}
async function task(fn){try{await fn();}catch(e){
 if(!e.status&&e instanceof TypeError||e.status>=500){state.connection={...state.connection,status:'error'};}
 if(e.status===401){clearContent();state.session=null;}
 else if(e.status===403||e.status===410){state.readController?.abort();state.window?.stop?.();state.pageIndex=null;state.window=null;state.eventsReadKey='';state.events=[];state.source=null;state.eventDetails=null;if($('dialog').open)$('dialog').close();try{await refresh();}catch{clearContent();state.session=null;}}
 render();notify(`${e.code?e.code+' · ':''}${e.message}${e.traceId?' · 追踪 '+e.traceId:''}`,true);
}}
function field(name,title,value='',type='text',options){const input=options?el('select',{name},options.map(o=>el('option',{value:typeof o==='string'?o:o.value,selected:(typeof o==='string'?o:o.value)===String(value)},typeof o==='string'?label(o):o.label))):el(type==='textarea'?'textarea':'input',{name,type:type==='textarea'?undefined:type,value:type==='textarea'?undefined:value},type==='textarea'?value:null);input.setAttribute('aria-label',title);return el('label',{},el('span',{},title),input);}
function timeField(name,title,value=''){const f=field(name,title+'（北京时间）',beijingInput(value),'datetime-local');f.querySelector('input').step='1';return f;}
function normalizeTimes(v,keys){for(const key of keys)if(Object.hasOwn(v,key))v[key]=beijingISO(v[key]);if(keys.length===2&&v[keys[0]]&&v[keys[1]]&&Date.parse(v[keys[0]])>Date.parse(v[keys[1]]))throw new Error('开始时间不能晚于结束时间');return v;}
function values(form){return Object.fromEntries(new FormData(form));}
function form(fields,title,submit,blocked=''){const reason=blocked||unavailableReason(capabilities(),state.session?.permissions,title);const f=el('form',{'data-form':title},fields,reason?note(reason):null,el('button',{type:'submit',class:'primary',disabled:Boolean(reason),title:reason||undefined},title));if(title==='发送本轮问题'){const question=f.querySelector('[name=question]');const running=all('turns').some(t=>t.issueId===state.issueId&&active(t));question.disabled=running;f.querySelector('button[type=submit]').disabled=running||Boolean(reason);question.setAttribute('maxlength','1600');question.setAttribute('placeholder','结合左侧事件，继续追问…');question.addEventListener('keydown',e=>{if(e.key==='Enter'&&!e.shiftKey&&!e.isComposing){e.preventDefault();f.requestSubmit();}});f.addEventListener('input',()=>{state.aiDrafts[state.issueId]=values(f).question;});}if(title==='生成 / 更新预览')f.addEventListener('input',()=>rememberHandoff(values(f)));f.addEventListener('submit',e=>{e.preventDefault();if(reason)return;task(async()=>{const b=f.querySelector('button[type=submit]');b.disabled=true;try{await submit(values(f),f);}finally{b.disabled=false;}});});return f;}
function modal(title,content){$('dialog').className='';$('dialog-content').replaceChildren(heading(title,button('关闭',()=>{$('dialog').close();})),content);$('dialog').showModal();$('dialog').scrollTop=0;}
let lastWorkspaceRefresh=0;
async function refresh({background=false}={}){
 const project=state.project,token=state.token;
 const before=JSON.stringify([state.workspace,state.session,state.eventDetails,state.source]);
 let workspace,session;state.connection={...state.connection,status:'syncing'};const badge=$('global-status');if(badge)badge.textContent='正在同步…';try{[workspace,session]=await Promise.all([api('/workspace'),api('/session')]);}catch(error){if(project===state.project&&token===state.token)state.connection={...state.connection,status:'error'};throw error;}
 if(project!==state.project||token!==state.token)return;
 const knownAssets=new Set(all('assets').map(a=>a.id));const newSDKAssets=state.session?(workspace.assets||[]).filter(a=>a.origin==='sdk'&&!knownAssets.has(a.id)):[];if(newSDKAssets.length){state.newSDKAssets=(state.newSDKAssets||0)+newSDKAssets.length;notify(`收到 ${newSDKAssets.length} 份 SDK上报日志，可在切换日志中查看；当前调查与阅读保持。`);}
 const previousEvidence=new Map(all('evidence').map(e=>[e.id,e.availability]));const priorSourcePermission=state.session?.permissions?.includes('source');state.workspace=workspace;state.session=session;lastWorkspaceRefresh=Date.now();
 const previousRunId=state.runId;if(state.issueId&&!issue())state.issueId='';if(state.runId&&!run())state.runId='';if(state.page==='reader'&&!state.issueId&&!state.runId&&!state.parseAssetId)state.runId=all('parseRuns').filter(r=>readable(r)&&!expired(r)).at(-1)?.id||'';if(previousRunId!==state.runId)state.pageAttemptId='';if(state.parseAssetId&&!all('assets').some(a=>a.id===state.parseAssetId))state.parseAssetId='';
 if(state.draft){const fresh=all('handoffDrafts').find(d=>d.id===state.draft.id);state.draft=fresh||null;}
 const newlyRestricted=all('evidence').some(e=>(e.availability!=='available'||expired(e))&&previousEvidence.get(e.id)==='available');
 if((newlyRestricted||priorSourcePermission&&!session.permissions?.includes('source'))&&$('dialog').open)$('dialog').close();
 for(const draft of all('handoffDrafts').filter(d=>['restricted','expired','unavailable'].includes(d.availability)||expired(d))){const key=project+'/'+draft.issueId;const saver=draftAutosavers.get(key);if(saver?.state().draft?.id===draft.id){state.handoffEdits.delete(draft.issueId);saver.dispose();draftAutosavers.delete(key);}}
 if(readable(run())&&!expired(run())){const key=JSON.stringify([state.project,state.token,state.runId,filtersQuery({...state.filters,pageAttemptId:state.pageAttemptId})]);if(key!==state.eventsReadKey)await loadEvents();}else{state.window=null;state.events=[];state.histogram=null;state.eventDetails=null;if(state.pendingReadingView)state.pendingReadingView.ready=true;}
 const readingScope={issueId:state.issueId,runId:state.runId,eventId:state.eventId,source:state.source};
 let freshSource=state.source;if(state.source?.id){try{freshSource=await api(`/source-fragments/${state.source.id}`);}catch{freshSource=null;}}
 let freshDetails=state.eventDetails;
 if(state.eventDetails&&readingScope.issueId===state.issueId&&readingScope.runId===state.runId&&readingScope.eventId===state.eventId){
  try{const [context,related]=await Promise.all([api(`/events/${state.eventId}/context`),api(`/events/${state.eventId}/related`)]);const event=list(context,'events').find(e=>e.id===state.eventId);freshDetails=event?{event,context,related}:null;}catch{freshDetails=null;}
 }
 if(project!==state.project||token!==state.token)return;
 if(readingScope.issueId===state.issueId&&readingScope.runId===state.runId&&readingScope.eventId===state.eventId){if(readingScope.source===state.source)state.source=freshSource;state.eventDetails=freshDetails;}state.connection={status:'connected',lastSyncedAt:new Date().toISOString()};if(badge)badge.textContent=connectionText();if(!background||before!==JSON.stringify([state.workspace,state.session,state.eventDetails,state.source]))render({history:background?'replace':'push'});
}
async function loadEvents(append=false){
 state.readController?.abort();
 const controller=state.readController=globalThis.AbortController?new AbortController():null;
 const signal=controller?.signal;
 const requestId=state.eventsRequest=(state.eventsRequest||0)+1;
 const token=state.token,project=state.project,issueId=state.issueId,selectedRun=state.runId;
 if(!readable(run())){state.window=null;state.events=[];state.histogram=null;return;}
 const query=filtersQuery({...state.filters,pageAttemptId:state.pageAttemptId});
 const key=JSON.stringify([project,token,selectedRun,query]);
 const scopeCurrent=()=>requestId===state.eventsRequest&&token===state.token&&project===state.project&&issueId===state.issueId&&selectedRun===state.runId&&query===filtersQuery({...state.filters,pageAttemptId:state.pageAttemptId});
 if(append&&state.eventsReadKey!==key)append=false;
 const same=state.eventsReadKey===key;
 const index=state.pageIndex??=new Map();
 const saved=index.get(key);
 const restore=state.pendingReadingView?.loaded||0;
 const prior=append?state.window?.pages:restore?saved?.pages.filter(p=>p.start+p.count<=restore):same?state.window?.pages:null;
 const pages=prior?[...prior]:[];
 const suffix=query?query+'&':'';
 const read=(cursor,signal)=>api(`/parse-runs/${selectedRun}/events?${suffix}limit=200${cursor?'&cursor='+encodeURIComponent(cursor):''}`,{signal});
 const histogramPromise=append&&same&&state.histogram?Promise.resolve(state.histogram):api(`/parse-runs/${selectedRun}/histogram?${suffix}bins=24`,{signal});
 const last=pages.at(-1);
 const cursor=append?state.nextCursor:last?.cursor||'';
 const eventsPromise=read(cursor,signal);
 const baseQuery=filtersQuery(state.filters),attemptKey=JSON.stringify([project,selectedRun,baseQuery]);
 const attemptsPromise=state.attemptsReadKey===attemptKey?Promise.resolve(null):api(`/parse-runs/${selectedRun}/page-attempts?${baseQuery}`,{signal});
 let page,histogram,attempts;
 try{
  [page,histogram,attempts]=await Promise.all([eventsPromise,histogramPromise,attemptsPromise]);
 }catch(error){
  if(!scopeCurrent()||signal?.aborted)return;
  controller?.abort();
  throw error;
 }
 if(!page||!scopeCurrent())return;
 if(page.filterHash!==histogram.filterHash)throw new Error('日志与时间分布范围不一致，请重新筛选');
 if(!append&&last)pages.pop();
 const start=pages.length?pages.at(-1).start+pages.at(-1).count:0;
 const current={start,cursor,count:page.events.length,rows:page.events,layout:{}};
 if(!append&&last&&last.count===current.count)current.layout=last.layout;
 pages.push(current);
 for(let i=0;i<pages.length-3;i++)delete pages[i].rows;
 const published=pages.slice(-3).flatMap(p=>p.rows||[]);
 let restoredSelection=null;
 if(state.pendingReadingView){const view=state.pendingReadingView,readableIds=new Set(published.map(e=>e.id));const extra=await Promise.all(view.selected.filter(id=>!readableIds.has(id)).map(async id=>{try{const context=await api(`/events/${encodeURIComponent(id)}/context`,{signal});return list(context,'events').some(e=>e.id===id&&e.runId===selectedRun)?id:null;}catch{return null;}}));if(!scopeCurrent()||view!==state.pendingReadingView)return;for(const id of extra)if(id)readableIds.add(id);restoredSelection=new Set(view.selected.filter(id=>readableIds.has(id)));}
 const loaded=start+current.count;
 state.window?.stop?.();
 state.window={pages,loaded,scope:same?state.window?.scope||{}:{},read:async(p,signal)=>{
  const reply=await read(p.cursor,signal);
  if(reply.filterHash!==page.filterHash||reply.events.length!==p.count)throw new Error('日志范围变化，请重新筛选');
  return reply.events;
 }};
 index.delete(key);
 index.set(key,{pages:pages.map(({rows,...meta})=>meta)});
 while(index.size>6)index.delete(index.keys().next().value);
 state.events=published;state.total=page.total;state.nextCursor=page.nextCursor||'';state.histogram=histogram;state.eventsReadKey=key;if(attempts){state.pageAttempts=attempts.attempts||[];state.attemptsReadKey=attemptKey;}state.restoreWindow=0;if(restoredSelection)state.selected=restoredSelection;if(state.pendingReadingView)state.pendingReadingView.ready=true;
}

async function selectRun(id){state.restoreWindow=0;state.pendingReadingView=null;const project=state.project,issueId=state.issueId;state.library=false;state.parseAssetId='';state.runId=id;state.pageAttemptId='';state.eventId='';state.selected.clear();state.eventDetails=null;state.source=null;state.window=null;state.events=[];state.histogram=null;state.pageAttempts=[];state.eventsReadKey='';state.attemptsReadKey='';state.eventsLoading=true;render({preserveInputs:false});try{await loadEvents();}finally{if(project===state.project&&issueId===state.issueId&&id===state.runId){state.eventsLoading=false;render();}}}
let renderScope='';
function inputKey(n){return `${n.form?.dataset.form||''}:${n.name}:${['checkbox','radio'].includes(n.type)?n.value:''}`;}
function preserveRender(fn,{preserveInputs=true}={}){
 const scope=[state.project,state.issueId,state.page,state.tool].join('/');
 const sameScope=renderScope===scope;renderScope=scope;const root=$('app');
 const active=document.activeElement?.closest?.('[data-event-id]');
 const focus=active?{id:active.dataset.eventId,checkbox:document.activeElement.type==='checkbox'}:null;
 const scrolls=[...root.querySelectorAll('[data-scroll]')].filter(n=>n.dataset.scroll!=='events'||n.firstElementChild?.scope===state.window?.scope).map(n=>[n.dataset.scroll,n.scrollTop]);
 const detailStates=sameScope?[...root.querySelectorAll('details')].map(n=>[n.querySelector('summary')?.textContent,n.open]):[];
 const inputs=sameScope&&preserveInputs?[...root.querySelectorAll('input[name],textarea[name],select[name]')].map(n=>[inputKey(n),n.value,n.checked]):[];
 const focused=document.activeElement?.name?inputKey(document.activeElement):null;
 const selection=focused?[document.activeElement.selectionStart,document.activeElement.selectionEnd]:null;
 $('logs')?.firstElementChild?.stop?.();
 fn();
 const details=[...root.querySelectorAll('details')];
 for(const [title,open]of detailStates){const index=details.findIndex(n=>n.querySelector('summary')?.textContent===title);if(index>=0){details[index].open=open;details.splice(index,1);}}
 const nodes=[...root.querySelectorAll('[name]')];
 for(const [key,value,checked]of inputs){const n=nodes.find(n=>inputKey(n)===key);if(n&&n.name!=='project'&&n.type!=='file'){n.value=value;if(n.type==='checkbox')n.checked=checked;}}
 for(const [id,top]of scrolls){const n=[...root.querySelectorAll('[data-scroll]')].find(n=>n.dataset.scroll===id);if(n)n.scrollTop=top;}
 if(state.pendingReadingView?.ready){for(const [id,top]of Object.entries(state.pendingReadingView.scrolls)){const n=[...root.querySelectorAll('[data-scroll]')].find(n=>n.dataset.scroll===id);if(n)n.scrollTop=top;}window.scrollTo(0,state.pendingReadingView.pageScroll);state.pendingReadingView=null;}
 const virtual=$('logs')?.firstElementChild;
 if(virtual?.start)virtual.scope=state.window?.scope;
 virtual?.start?.(focus);
 if(state.window)state.window.stop=virtual?.stop;
 if(focused){const n=nodes.find(n=>inputKey(n)===focused);n?.focus({preventScroll:true});if(n?.setSelectionRange&&selection[0]!==null)n.setSelectionRange(...selection);}
}
function render(options={}){if(state.session)navigation.sync(options.history||'push');if(!state.session){renderLogin();return;}preserveRender(()=>{document.body.classList.add('desk-app');$('app').replaceChildren(...shell());},options);}
function renderLogin(){const login=form([field('token','访问令牌',state.token,'password'),field('project','项目 ID',state.project)],'连接工作台',async v=>{state.token=v.token.trim();state.project=v.project.trim();if(!state.token||!state.project)throw new Error('请输入访问令牌与项目 ID');const session=await api('/session');state.session=session;state.project=session.projectId||state.project||session.projects?.[0]?.id||'';sessionStorage.setItem('logan-workbench-token',state.token);if(history.state?.loganNavigation?.project===state.project)await navigation.restore(history.state);else await refresh();notify('');if(readable(run())&&!expired(run())){if(!state.eventsReadKey)await loadEvents();if(state.eventId)await openEvent({id:state.eventId});render();}});$('app').replaceChildren(el('main',{class:'login'},el('div',{class:'brand'},'L / LOGAN'),el('h1',{},'从现场日志，到可核对的结论。'),note('使用管理员提供的令牌连接授权项目。令牌仅保存在本次浏览器会话；调查材料保存在服务器。'),login));}
function navigatePage(page){navigation.capture();state.page=page;state.issueDetail=false;state.library=false;render();}
async function openIssue(id){
 if(state.issueId&&state.runId)state.issueRuns[state.issueId]=state.runId;
 const changed=state.issueId!==id;state.issueId=id;state.page='issues';state.issueDetail=true;state.library=false;
 if(changed){state.draft=null;state.source=null;state.eventDetails=null;state.tool='evidence';const target=state.issueRuns[id]||all('parseRuns').filter(r=>all('assets').some(a=>a.id===r.assetId&&(a.issueId===id||issue()?.assetIds?.includes(a.id)))).at(-1)?.id;state.parseAssetId='';state.filters={};await selectRun(target||'');}
 render();
}
function notificationList(){return el('div',{},heading('站内提醒'),all('notifications').length?all('notifications').map(n=>el('article',{class:'notification'},el('p',{},n.message||n.title||'调查结果已更新'),button('查看结果',async()=>{const turn=all('turns').find(t=>t.id===n.targetId),targetRun=all('parseRuns').find(r=>r.id===n.targetId),targetIssue=all('issues').find(i=>i.id===n.targetId);$('dialog').close();if(turn){await openIssue(turn.issueId);state.tool='ai';render();}else if(targetRun){const asset=all('assets').find(a=>a.id===targetRun.assetId);const linked=all('issues').find(i=>i.id===asset?.issueId)||all('issues').find(i=>i.assetIds?.includes(targetRun.assetId));await openIssue(linked?.id||'');state.page='reader';state.issueDetail=false;await selectRun(targetRun.id);}else if(targetIssue)await openIssue(targetIssue.id);else throw new Error('原结果当前不可用，请刷新或检查访问权限');}),button(n.read?'已读':'标记已读',async()=>{await api(`/notifications/${n.id}/read`,{method:'POST',body:{}});await refresh();modal('站内提醒',notificationList());}))):empty('暂无提醒'));}
function connectionText(){const c=state.connection||{};return c.status==='error'?'同步失败 · 当前为上次读取的资料':c.status==='syncing'?'正在同步…':c.lastSyncedAt?'已连接 · 最近同步 '+formatClock(c.lastSyncedAt):'等待同步';}
function shell(){
 const title={reader:'日志阅读',issues:'问题调查',collection:'日志回捞'}[state.page];
 const sidebar=el('aside',{},el('h2',{},'LOGAN'),el('small',{},'问题排查工作台'),el('nav',{id:'nav','aria-label':'主要导航'},[['reader','日志阅读','≋'],['collection','日志回捞','⇣'],['issues','问题调查','◎']].map(([id,title,icon])=>el('button',{type:'button',class:state.page===id?'active':'','aria-current':state.page===id?'page':undefined,onClick:()=>navigatePage(id)},el('span',{},icon),title))),el('div',{class:'sidebar-bottom'},el('p',{},'调查材料按操作保存；回写草稿单独显示状态'),el('select',{name:'project','aria-label':'当前项目',onChange:e=>task(async()=>{const nextProject=e.target.value;clearContent();state.project=nextProject;state.issueId='';state.runId='';state.issueDetail=false;state.issueRuns={};state.pendingImportId='';state.session=await api('/session');await refresh();})},(state.session.projects||[]).map(p=>el('option',{value:p.id,selected:p.id===state.project},p.name+(p.demo?' · 演示':'')))),button('退出',()=>{sessionStorage.removeItem('logan-workbench-token');state.token='';state.session=null;clearContent();document.body.classList.remove('desk-app');render();})));
 const main=el('main',{},el('header',{},el('span',{},'现场排查 / ',el('b',{id:'crumb'},title)),el('div',{class:'header-tools'},el('small',{id:'global-status',role:'status'},connectionText()),button('站内提醒'+(all('notifications').filter(n=>!n.read).length?' · '+all('notifications').filter(n=>!n.read).length:''),()=>modal('站内提醒',notificationList())),button('刷新',async()=>{await refresh();notify('');}))),el('section',{id:'view'},state.page==='collection'?collection():state.page==='issues'&&!state.issueDetail?issuesPage():workbench()),el('footer',{},'Logan · 问题排查工作台 · 时间采用北京时间'));
 return [sidebar,main];
}
function latestAnswer(id){return all('turns').filter(t=>t.issueId===id&&t.status==='completed'&&t.answer).at(-1);}
function nextStep(i){const available=record=>record&&(!record.availability||record.availability==='available')&&(!record.expiresAt||Date.parse(record.expiresAt)>Date.now())&&(!record.snapshot?.expiresAt||Date.parse(record.snapshot.expiresAt)>Date.now());const latest=latestAnswer(i.id),answer=available(latest)?latest:null;const manual=all('updates').filter(u=>u.issueId===i.id&&u.mode==='manual'&&u.summary&&available(u)).at(-1);if(manual&&(!answer||Date.parse(manual.createdAt)>=Date.parse(answer.createdAt)))return manual.summary;return (answer?.answer?.nextSteps||[]).map(v=>typeof v==='string'?v:JSON.stringify(v)).join('；')||(i.assetIds?.length?'阅读日志，确认异常范围。':'获取故障时间段的日志。');}

function issuesPage(){const rows=filterIssues(all('issues'),state.issueQuery);const search=el('input',{name:'issueQuery',value:state.issueQuery||'','aria-label':'搜索工单',placeholder:'问题、设备或工单编号',onInput:e=>{state.issueQuery=e.target.value;render({history:'replace'});}});return el('div',{},el('div',{class:'desk-page-heading'},el('div',{},el('span',{class:'eyebrow'},'ISSUES & INVESTIGATIONS'),el('h1',{},'问题调查'),note('接着上一次判断，推动问题走向解决。')),button('新建工单',()=>editIssue(),'primary')),el('div',{class:'toolbar'},search),el('div',{id:'issue-list',class:'desk-issue-list'},rows.length?rows.map(issueCard):empty(all('issues').length?'没有匹配工单，请调整关键词。':'还没有问题。新建问题，保存现场范围与调查记录。')));}

function issueCard(i){return el('article',{'data-issue-search':[i.id,i.title,i.context?.device,i.owner,i.description].join(' ').toLowerCase()},el('div',{},el('small',{},i.priority||'未设优先级'),el('h2',{},i.title),el('p',{},`${text(i.context?.device)} · ${text(i.owner)} · ${text(i.context?.begin)}`),el('p',{class:'issue-next'},el('span',{},'最新进展 / 下一步'),nextStep(i))),el('div',{},pill(i.status),button('继续调查',()=>openIssue(i.id),'primary'),el('small',{},`${i.evidenceIds?.length||0} 项证据 · ${all('updates').filter(u=>u.issueId===i.id).length} 次更新`)));}
function editIssue(existing,associate=false){const c=existing?.context||{},readingRun=state.runId,readingAsset=asset()?.id;modal(existing?'编辑问题':'新建问题',form([field('title','标题',existing?.title||''),field('description','现象与影响',existing?.description||'','textarea'),field('owner','负责人',existing?.owner||''),field('priority','优先级',existing?.priority||'P2','text',['P0','P1','P2','P3']),...['app','platform','environment','device','version','build','begin','end'].map(k=>['begin','end'].includes(k)?timeField(k,k==='begin'?'开始时间':'结束时间',c[k]||''):field(k,({app:'应用',platform:'平台',environment:'环境',device:'设备',version:'版本',build:'构建'})[k],c[k]||''))],existing?'保存修改':'创建问题',async v=>{if(!v.title.trim())throw new Error('请输入问题标题');normalizeTimes(v,['begin','end']);const context={};for(const k of ['app','platform','environment','device','version','build','begin','end']){context[k]=v[k];delete v[k];}const result=await api(existing?`/issues/${existing.id}`:'/issues',{method:existing?'PATCH':'POST',body:{...v,context},revision:existing?.revision});$('dialog').close();await refresh();if(associate&&readingRun===state.runId&&readingAsset===asset()?.id)await linkCurrentReading(result.id);else await openIssue(result.id);notify('');}));}
function deskLibrary(){return el('section',{class:'desk-library'},el('div',{class:'desk-library-head'},el('b',{},'日志资料库 ',el('small',{},`${all('assets').length} 份日志 · 历史批次归档保留`)),button('收起资料库',()=>{state.library=false;render();})),form([field('assetQuery','查找日志资料',state.assetQuery||''),field('assetStatus','最新解析状态',state.assetStatus||'','text',[{value:'',label:'全部状态'},{value:'none',label:'待解析'},'queued','running','succeeded','partial','failed','canceled'])],'筛选资料',v=>{state.assetQuery=v.assetQuery;state.assetStatus=v.assetStatus;render();}),el('div',{class:'desk-library-list','data-scroll':'library'},all('assets').filter(a=>(!state.assetQuery||[a.name,a.device,a.build,a.version,a.platform,a.origin].join(' ').toLowerCase().includes(state.assetQuery.toLowerCase()))&&(!state.assetStatus||(all('parseRuns').filter(r=>r.assetId===a.id).at(-1)?.status||'none')===state.assetStatus)).map(assetCard)),heading('历史日志（只读）'),capabilities().legacy?.available?button('读取已授权旧任务',legacyTasks):note('旧日志连接尚未配置。'),state.pendingImportId?button('核对上次上传批次',recoverPendingImport):null);}
function formatClock(value){if(!value||!Number.isFinite(Date.parse(value)))return '未知';return new Intl.DateTimeFormat('en-GB',{timeZone:'Asia/Shanghai',hour:'2-digit',minute:'2-digit',second:'2-digit',fractionalSecondDigits:3,hourCycle:'h23'}).format(new Date(value));}
function formatTimestamp(value){if(!value||!Number.isFinite(Date.parse(value)))return '未知';const parts=new Intl.DateTimeFormat('en-CA',{timeZone:'Asia/Shanghai',year:'numeric',month:'2-digit',day:'2-digit',hour:'2-digit',minute:'2-digit',hourCycle:'h23'}).formatToParts(new Date(value));const p=Object.fromEntries(parts.map(p=>[p.type,p.value]));return `${p.year}-${p.month}-${p.day} ${p.hour}:${p.minute}`;}
function readingIdentity(assetRecord,problemContext={}){const c=assetRecord||problemContext;return {device:c.device||'设备未知',platform:c.platform||'平台未知',version:c.version||'版本未知',build:c.build||'构建未知',reason:assetRecord?.identitySource==='sdk_reported'?'设备、版本与构建为 SDK 上报，未经设备或 CI 认证；应用与环境由上传凭据配置限定':assetRecord?.identitySource==='operator_declared'?'导入时人工声明，尚非设备或发布系统认证身份':assetRecord?'原文件记录身份':'问题现场线索，尚未选择日志'};}
function deskScope(){const c=issue()?.context||{},a=asset(),identity=readingIdentity(a,c);return el('section',{class:'desk-scope'},el('div',{class:'scope-main'},el('span',{class:'scope-marker'}),el('div',{},el('strong',{},identity.device),el('span',{},`${identity.platform} · ${identity.version} / ${identity.build}`),el('small',{class:'identity-note muted'},identity.reason)),el('div',{class:'scope-time'},el('small',{},'问题现场时间 · 北京时间'),el('b',{},`${formatTimestamp(c.begin)} — ${formatTimestamp(c.end)}`))),el('div',{class:'scope-link'},issue()?pill(issue().status):null,issue()?el('div',{},button(issue().title,()=>openIssue(issue().id),'textbutton'),a?el('details',{},el('summary',{},'问题现场线索'),el('small',{},`${text(c.device)} · ${text(c.platform)} · ${text(c.version)} / ${text(c.build)}（不作为文件身份）`)):null):el('small',{},'独立阅读 · 可关联问题')));}

function judgmentIsStale(answer,currentIssue){return Boolean(answer&&answer.snapshot?.contextRevision!==currentIssue.contextRevision);}
function deskSummary(){
 const usable=record=>record&&(!record.availability||record.availability==='available')&&!expired(record)&&!expired(record.snapshot);
 const latest=latestAnswer(issue().id);
 const candidate=all('updates').filter(u=>u.issueId===issue().id&&u.mode==='manual'&&u.summary&&usable(u)).at(-1);
 const manual=candidate&&(!usable(latest)||Date.parse(candidate.createdAt)>=Date.parse(latest.createdAt))?candidate:null;
 const answer=!manual&&usable(latest)?latest:null;
 const judgment=answer||manual;
 return el('section',{class:'desk-summary'},el('div',{},el('small',{},'当前判断'),answer?el('div',{class:'judgment-scope'},'依据本轮固定证据快照 · 切换阅读日志不会改写此判断'):manual?el('div',{class:'judgment-scope'},'已保存的人工调查摘要'):null,judgmentIsStale(judgment,issue())?el('p',{class:'notice'},manual?'有新增证据或验证尚未纳入已保存的人工摘要，请核对并更新调查摘要。':'有新增证据或验证尚未纳入当前判断，请继续追问。'):null,el('p',{},answer?.answer?.summary||manual?.summary||'尚未形成判断。先定位异常事件，保存证据并记录调查判断。')),el('div',{},el('small',{},'下一步'),el('p',{},manual?'结合已保存摘要补充证据、记录验证，再更新调查摘要。':nextStep(issue())),button(judgment?'检查假设与验证':'补充现场日志',()=>{state.tool=judgment?'verify':'collect';render();},'textbutton')));
}
function resultPanel(){return el('div',{},heading('问题与处理结果',button('编辑工单',()=>editIssue(issue()))),el('article',{class:'panel'},el('h3',{},'问题现象'),el('p',{},issue().description||'未填写现象'),note(`${text(issue().owner)} · ${text(issue().priority)} · ${label(issue().status)}`)),heading('最近保存的结果'),all('updates').filter(u=>u.issueId===issue().id).slice().reverse().map(u=>el('article',{class:'panel'},pill(u.status),el('p',{},u.summary),note(`${text(u.owner)} · ${formatTimestamp(u.createdAt)}`),button('读取当前可用快照',async()=>{await refresh();const fresh=all('updates').find(x=>x.id===u.id);modal('更新快照',fresh?pre(fresh.snapshot):empty('当前记录不可访问。'));}))),button('继续整理工单结果',()=>{state.tool='handoff';render();},'primary'),heading('问题变更历史'),all('issueHistory').filter(h=>h.issueId===issue().id).slice().reverse().map(issueHistoryCard));}
function toolPanel(){if(state.tool==='parse'){const a=all('assets').find(a=>a.id===state.parseAssetId)||asset();return a?parsePanel(a):empty('暂无文件。可先导入或配置补采。');}if(state.tool==='collect')return collectionUI.tool();if(state.tool==='source')return sourcePanel();if(!issue())return el('div',{},heading('关联调查'),note('关联当前日志会保留阅读范围；打开其他工单会切换到该工单的现场。'),asset()?el('div',{class:'stack'},all('issues').map(i=>button('关联当前日志到：'+i.title,()=>linkCurrentReading(i.id)))):note('先选择或导入日志，再关联工单。'),el('details',{},el('summary',{},'打开已有工单（切换阅读范围）'),all('issues').map(i=>button('打开工单：'+i.title,()=>openIssue(i.id)))),button(asset()?'新建问题并关联当前日志':'新建问题',()=>editIssue(undefined,Boolean(asset())),'primary'));return ({ai:aiPanel,source:sourcePanel,evidence:evidencePanel,verify:verificationPanel,handoff:handoffPanel,result:resultPanel}[state.tool]||aiPanel)();}
function workbench(){const detail=state.page==='issues'&&state.issueDetail&&issue();return el('div',{},el('div',{class:'desk-page-heading'},el('div',{},el('span',{class:'eyebrow'},detail?'INVESTIGATION':'LOG EXPLORER'),el('h1',{},detail?issue().title:'日志阅读')),el('div',{class:'toolbar'},detail?button('问题与记录',()=>{state.tool='result';render();}):button('上传日志文件',upload,'primary'),detail?button('全部问题',()=>navigatePage('issues')):null,el('details',{class:'desk-menu'},el('summary',{},'更多操作'),el('div',{},button('上传日志文件',upload),button('载入 Web 样例',()=>demoMaterials('load')),button('下载 Web 样例',()=>demoMaterials('download')),button('粘贴日志 / 源码片段',()=>{if(!issue())throw new Error('请先关联问题');manualEvidence();}),button('导出对话与调查',()=>exportData('investigation')),detail?button('编辑工单',()=>editIssue(issue())):null)))),deskScope(),detail?deskSummary():null,state.library?deskLibrary():null,el('div',{class:'desk-selection'},el('div',{},button(`切换日志${state.newSDKAssets?' · 新 SDK '+state.newSDKAssets:''}`,()=>{state.library=!state.library;if(state.library)state.newSDKAssets=0;render();}),el('strong',{},asset()?.name||'尚未选择日志'),run()?el('small',{},label(run().status)):null),el('div',{},el('button',{type:'button',class:state.tool==='parse'?'active':'','aria-current':state.tool==='parse'?'page':undefined,onClick:()=>{state.tool='parse';render();}},'解析与历史'),button('补充采集',()=>{state.tool='collect';render();}),run()?button(state.pageAttemptId?'导出当前尝试':asset()?.originalEncrypted?'导出解密事件（当前筛选）':'导出事件（当前筛选）',()=>exportData('events')):null,state.pageAttemptId?button('导出全部筛选结果',()=>exportData('events',{allAttempts:true})):null)),el('div',{class:'desk-workspace'},reader(),el('section',{class:'desk-assistant','data-tool':state.tool,'aria-label':'调查工具'},el('div',{class:'desk-tool-tabs',role:'tablist','aria-label':'调查工具'},[['source','源码'],['ai','AI 排查'],['evidence','证据'],['collect','补充采集'],['verify','验证'],['handoff','回写']].map(([id,title])=>el('button',{type:'button',role:'tab','aria-selected':String(state.tool===id),onClick:()=>{state.tool=id;render();}},title))),el('div',{class:'desk-tool-body','data-scroll':'tools'},toolPanel()))));}
function assetCard(a){const linked=issue()&&(a.issueId===issue().id||issue().assetIds?.includes(a.id));const runs=all('parseRuns').filter(r=>r.assetId===a.id);return el('article',{class:'asset '+(asset()?.id===a.id?'chosen':'')},el('strong',{},a.name),note(a.origin==='sdk'?'SDK上报':a.identitySource==='operator_declared'?'人工导入':text(a.origin)),a.identitySource==='sdk_reported'?note('设备、版本与构建由 SDK 上报，未经设备或 CI 认证。应用与环境由服务端上传凭据配置限定。'):null,a.origin==='sdk'?note(`已接收原文件 · 自动解析：${label(runs.at(-1)?.status||'queued')}`):null,note(`${text(a.platform)} · 设备 ${text(a.device)} · 构建 ${text(a.build)} · ${a.size} B`),el('details',{},el('summary',{},'原始文件身份'),pre({来源:a.origin==='sdk'?'SDK上报':a.identitySource==='operator_declared'?'人工导入':a.origin,资产标识:a.id,校验值:a.rawHash,接收回执:a.sdkReceiptId,上传客户端:a.sdkClientId,日志日期:a.fileDate,应用:a.app,环境:a.environment,身份来源:a.provenance})),expired(a)?note('原文件已到期：下载、重新解析与新证据不可用。'):null,el('div',{class:'actions'},button('解析 / 历史',()=>parseAsset(a)),expired(a)?null:button(a.originalEncrypted?'下载加密原文件':'原文件',()=>download(`/assets/${a.id}/raw`,a.name)),issue()?button(linked?'已关联':'关联问题',()=>linkAsset(a),'',Boolean(linked)):null),runs.map(r=>button(`${label(r.status)} · ${r.format} · ${r.mode==='strict'?'严格':'跳过坏记录'} · ${r.eventCount||0} 条`,()=>selectRun(r.id),state.runId===r.id?'run active':'run')));}
async function linkAsset(a,problem=issue(),onLinked=null){
 if(!problem)throw new Error('请先选择问题');if(a.issueId===problem.id||problem.assetIds?.includes(a.id)){if(onLinked)onLinked();return;}
 const project=state.project,token=state.token,originIssue=state.issueId,originRun=state.runId;
 const labels={app:'应用',platform:'平台',environment:'环境',device:'设备',version:'版本',build:'构建'};
 const differences=Object.keys(labels).filter(key=>String(a[key]||'').trim()&&String(problem.context?.[key]||'').trim()&&String(a[key]).trim()!==String(problem.context[key]).trim());
 const save=async(confirmed=false,reason='')=>{if(project!==state.project||token!==state.token||originIssue!==state.issueId||originRun!==state.runId)throw new Error('调查上下文已变化，请重新核对关联');await api(`/issues/${problem.id}/log-links`,{method:'POST',revision:problem.revision,body:{assetId:a.id,...(confirmed?{confirmed:true,reason}:{})}});if(project!==state.project||token!==state.token)return;if(confirmed)$('dialog').close();await refresh();if(onLinked&&originIssue===state.issueId&&originRun===state.runId)onLinked();};
 if(!differences.length){await save();return;}
 modal('核对日志与问题现场差异',el('div',{},note('日志身份与问题线索存在差异。关联不会覆盖日志原始身份，请确认用途并说明原因。'),differences.map(key=>el('p',{},`${labels[key]}：工单 ${problem.context[key]} / 日志 ${a[key]}`)),form([field('reason','仍需关联的原因','','textarea')],'已核对差异，确认关联',async v=>{if(!v.reason?.trim())throw new Error('请填写差异关联原因');await save(true,v.reason.trim());})));
}
async function linkCurrentReading(id){
 const a=asset(),problem=all('issues').find(i=>i.id===id);if(!a||!problem)throw new Error('请选择可用日志和工单');
 await linkAsset(a,problem,()=>{state.issueId=problem.id;state.page='issues';state.issueDetail=true;state.tool='evidence';state.library=false;render({preserveInputs:false});notify('当前日志已关联到工单，原阅读范围与选择保留。');});
}

function importLimitDescription(limits={}){const bytes=value=>{const n=Number(value);if(n>=1048576)return `${Number((n/1048576).toFixed(2))} MiB`;if(n>=1024)return `${Number((n/1024).toFixed(2))} KiB`;return `${n} 字节`;};const parts=[];if(limits.files>0)parts.push(`每批最多 ${limits.files} 个文件`);if(limits.fileBytes>0)parts.push(`单文件 ${bytes(limits.fileBytes)}`);if(limits.batchBytes>0)parts.push(`每批 ${bytes(limits.batchBytes)}`);return parts.length?'服务端导入上限：'+parts.join('，')+'。':'服务端未返回明确容量上限，以服务端校验为准。';}
function uploadMetadataFields(){return [el('details',{class:'import-metadata'},el('summary',{},'补充日志身份与时间（可选）'),note('未知请留空。不会从工单自动填入设备、版本或构建。'),field('platform','平台','','text',[{value:'',label:'未知'},'android','ios','web']),...Object.entries({app:'应用',environment:'环境',device:'设备',version:'版本',build:'构建'}).map(([name,title])=>field(name,title,'')),timeField('begin','开始时间'),timeField('end','结束时间'),field('origin','来源说明','manual_upload'))];}
function uploadContextDifferences(metadata,problem){const labels={app:'应用',platform:'平台',environment:'环境',device:'设备',version:'版本',build:'构建'};return Object.keys(labels).filter(key=>String(metadata[key]||'').trim()&&String(problem?.context?.[key]||'').trim()&&String(metadata[key]).trim()!==String(problem.context[key]).trim()).map(key=>({key,label:labels[key],problem:problem.context[key],asset:metadata[key]}));}
function uploadContextApproval(metadata,problem,confirmed){if(!uploadContextDifferences(metadata,problem).length)return {};if(!confirmed)throw new Error('请核对身份差异并勾选确认，当前文件选择已保留');if(!metadata.contextReason?.trim())throw new Error('请填写差异关联原因，当前文件选择已保留');return {confirmed:true,reason:metadata.contextReason.trim(),issueRevision:problem.revision};}
function upload(){
 const clientBatchId=state.pendingImportId||idempotencyKey();state.pendingImportId=clientBatchId;const locationParams=new URLSearchParams(location.hash.slice(1));locationParams.set('batch',clientBatchId);history.replaceState(null,'','#'+locationParams);
 const token=state.token,project=state.project,issueId=state.issueId,problem=issue();
 const request=createAPI({token:()=>token,project:()=>project});
 const input=field('files','日志文件（可多选）','','file');input.querySelector('input').multiple=true;
 const progress=el('progress',{max:1,value:0,'aria-label':'实际上传字节进度'});
 const status=note('先检查文件字节、大小和协议，再传输。上传完成后仍须单独解析。');
 const recovery=el('div');let controller=null;
 const differencesList=el('div');const contextConfirmed=el('input',{type:'checkbox',name:'contextConfirmed'});
 const contextApproval=el('section',{class:'notice',hidden:true},el('strong',{},'核对本批日志与工单的身份差异'),differencesList,note('关联不会覆盖日志原始身份。一次确认适用于本批全部文件；未知字段保持未知。'),field('contextReason','差异关联原因','','textarea'),el('label',{class:'checkbox'},contextConfirmed,'我已核对差异，仍将本批文件关联此工单'));
 const updateContext=v=>{const differences=uploadContextDifferences(v,problem);contextApproval.hidden=!differences.length;differencesList.replaceChildren(...differences.map(d=>el('p',{},`${d.label}：工单 ${d.problem} / 日志 ${d.asset}`)));};
 const cancel=button('取消上传传输',()=>{controller?.abort();});cancel.disabled=true;
 const storage=note('正在读取项目存储用量…');
 request('/storage-usage').then(usage=>{storage.textContent=storageDescription(usage);}).catch(()=>{storage.textContent='项目用量暂不可用，上传和解析时仍会检查容量。';});
 const fields=[button('新建独立上传批次',()=>{state.pendingImportId='';upload();}),note('未知身份请留空。协议文件只在对应解析连接已配置时可选。'),note(importLimitDescription(capabilities().limits)),storage,capabilities().protocols?.web?.configured?note(capabilities().protocols.web.encryptedConfigured?'Web v0 / 加密 v1 解码已配置。':'Web 仅配置 v0 明文封包；加密 v1 尚不可用。'):null,input,field('declaredFormat','原文件协议声明','auto','text',parseFormats()),...uploadMetadataFields(),contextApproval,note('批次号 '+clientBatchId),status,progress,cancel,recovery];
 const f=form(fields,'检查并上传原文件',async(v,formNode)=>{
  normalizeTimes(v,['begin','end']);updateContext(v);const approval=uploadContextApproval(v,problem,contextConfirmed.checked);delete v.contextConfirmed;delete v.contextReason;
  const files=[...formNode.querySelector('[name=files]').files];
  const report=await preflightFiles(files,capabilities().limits,v.declaredFormat);
  status.textContent=`预检 ${report.files.length} 个文件 / ${report.total} B。`+report.files.map(x=>x.warning?`${x.name}: ${x.warning}`:'').filter(Boolean).join('；');
  const existing=list(await request('/imports?clientBatchId='+encodeURIComponent(clientBatchId)),'imports');
  if(existing.length){await acceptImport(existing.at(-1));return;}
  delete v.files;const data=new FormData();data.append('metadata',JSON.stringify({...v,issueId,clientBatchId,...approval}));for(const file of files)data.append('files',file);
  controller=new AbortController();cancel.disabled=false;progress.removeAttribute('value');recovery.replaceChildren();
  try{
   const result=await uploadRequest({body:data,token,project,key:idempotencyKey(),signal:controller.signal,onProgress:bytes=>{
    if(bytes.total){progress.max=bytes.total;progress.value=bytes.loaded;status.textContent=`正在上传传输 ${bytes.loaded} / ${bytes.total} B（含表单信息）；${bytes.loaded===bytes.total?'等待服务端完整性校验与保存。':''}`;}
    else{progress.removeAttribute('value');status.textContent=`已传输 ${bytes.loaded} B，总量暂不可计算。`;}
   }});
   await acceptImport(result);
  }catch(error){
   status.textContent=error.message+'。正在核对服务端批次…';
   try{const batches=list(await request('/imports?clientBatchId='+encodeURIComponent(clientBatchId)),'imports');if(batches.length){await acceptImport(batches.at(-1));return;}status.textContent=error.message+'。尚未查到已保存批次，不能据此认定服务端已取消。';}catch(lookupError){status.textContent=error.message+'；核对失败：'+lookupError.message;}
   recovery.replaceChildren(button('再次核对服务端批次',async()=>{const batches=list(await request('/imports?clientBatchId='+encodeURIComponent(clientBatchId)),'imports');if(batches.length)await acceptImport(batches.at(-1));else notify('尚未查到该批次。可继续核对，或沿用同一批次号重试上传；服务端会阻止重复保存。');}));
   throw error;
  }finally{cancel.disabled=true;controller=null;}
 });
 f.addEventListener('input',()=>updateContext(values(f)));
 input.querySelector('input').addEventListener('change',()=>task(async()=>{try{const report=await preflightFiles([...input.querySelector('input').files],capabilities().limits,values(f).declaredFormat);status.textContent=`已选择 ${report.files.length} 个文件 / ${report.total} B：`+report.files.map(x=>x.name+(x.warning?'（'+x.warning+'）':'')).join('；');}catch(error){status.textContent=error.message;throw error;}}));
 async function acceptImport(result){
  if(state.project!==project||state.token!==token){status.textContent='原项目已保存该批次；请切回原项目查看。';return;}
  if(state.issueId!==issueId){if(state.pendingImportId===clientBatchId)state.pendingImportId='';await refresh();notify('文件已保存于原调查，请返回原调查继续解析；当前阅读未改变。');return;}
  state.pendingImportId='';$('dialog').close();await refresh();notify(`服务端已保存 ${result.assets.length} 个原文件，请选择解析方式。`);if(result.assets[0])parseAsset(result.assets[0]);
 }
 modal('导入日志',f);
}
async function recoverPendingImport(){
 const batches=list(await api('/imports?clientBatchId='+encodeURIComponent(state.pendingImportId)),'imports');
 if(!batches.length){modal('上传批次待核对',el('div',{},note('尚未查到已保存结果。断开传输不保证服务端未提交，请保留该批次号继续核对或重试。'),pre(state.pendingImportId),button('沿用批次号重新上传',upload)));return;}
 state.pendingImportId='';await refresh();modal('服务端上传结果',el('div',{},pre(batches.at(-1)),button('继续导入其他文件',upload)));
}
function selectPendingAsset(a){state.parseAssetId=a.id;state.runId='';state.pageAttemptId='';state.eventId='';state.window=null;state.events=[];state.selected.clear();state.eventDetails=null;state.source=null;state.histogram=null;state.total=0;state.nextCursor='';state.eventsLoading=false;}
function parseAsset(a){if(!all('parseRuns').some(r=>r.assetId===a.id))selectPendingAsset(a);state.parseAssetId=a.id;state.library=false;state.tool='parse';if(state.page==='collection'||state.page==='issues'&&!state.issueDetail)state.page='reader';render({preserveInputs:false});}
function parsePanel(a){const history=all('parseRuns').filter(r=>r.assetId===a.id);return el('div',{},toolHeading('FILES & PARSING','文件与解析历史','当前位置：文件处理。原日志、历史解析批次和调查材料保留。'),button('返回日志阅读',()=>{state.tool='evidence';render();},'textbutton'),el('h3',{},a.name),expired(a)?note('原文件已到期，请重新上传后创建新的资产与解析批次。'):form([field('format','格式',a.declaredFormat||'auto','text',parseFormats()),field('mode','记录错误处理','strict','text',[{value:'strict',label:'严格：遇到坏记录整批失败'},{value:'skip_invalid_records',label:'跳过坏记录：保留有效记录'}])],'新建解析批次',async v=>{const project=state.project,token=state.token,issueId=state.issueId,runId=state.runId,parseAssetId=state.parseAssetId;const r=await api(`/assets/${a.id}/parse-runs`,{method:'POST',body:v});if(project!==state.project||token!==state.token||issueId!==state.issueId||runId!==state.runId||parseAssetId!==state.parseAssetId){if(project===state.project&&token===state.token){await refresh();notify('解析批次已在原调查创建，请返回原调查查看；当前阅读未改变。');}return;}$('dialog').close();await refresh();if(project===state.project&&token===state.token&&issueId===state.issueId&&runId===state.runId&&parseAssetId===state.parseAssetId)await selectRun(r.id);else if(project===state.project&&token===state.token)notify('解析批次已在原调查创建，请返回原调查查看；当前阅读未改变。');}),heading('历史批次'),parseComparisonForm(a,history),history.map(r=>el('article',{class:'card'},pill(r.status),note(`${formatTimestamp(r.createdAt)} · 有效 ${r.eventCount||0} / 错误 ${r.errorCount||0}`),el('details',{},el('summary',{},'解析批次身份'),pre({批次标识:r.id,格式:r.format,模式:r.mode})),pre(r.errors||[]),active(r)?button('取消批次',async()=>{await api(`/parse-runs/${r.id}/cancel`,{method:'POST',body:{}});await refresh();parseAsset(a);}):button('查看批次',async()=>{state.library=false;await selectRun(r.id);}))))}
function parseComparisonForm(a,history){
 if(history.length<2)return note('同一原文件至少两个已结束批次后可比较。');
 const options=history.filter(r=>!active(r)).map(r=>({value:r.id,label:`${r.id} · ${label(r.status)} · ${r.format} / ${r.mode}`}));
 return form([field('leftRun','左侧解析批次',options[0]?.value||'','text',options),field('rightRun','右侧解析批次',options.at(-1)?.value||'','text',options)],'比较解析版本',async v=>{
  if(!v.leftRun||!v.rightRun||v.leftRun===v.rightRun)throw new Error('请选择两个不同的已结束批次');
  const project=state.project,token=state.token,issueId=state.issueId,runId=state.runId;
  const result=await api(`/parse-runs/${encodeURIComponent(v.leftRun)}/comparison?otherRunId=${encodeURIComponent(v.rightRun)}`);
  if(project!==state.project||token!==state.token||issueId!==state.issueId||runId!==state.runId)return;
  modal('同一原文件 · 解析版本比较',el('div',{},note(`${a.name} · ${a.id}`),el('p',{},`新增 ${result.addedCount} / 移出 ${result.removedCount} / 变化 ${result.changedCount} / 相同 ${result.unchangedCount}`),note(result.truncated?'差异列表已截断，汇总数量保留完整范围。':'差异列表未截断。'),heading('解析状态与错误'),pre({left:result.left,right:result.right}),heading('事件身份差异'),pre(result.differences),button('阅读左侧批次',async()=>{$('dialog').close();await selectRun(v.leftRun);}),button('阅读右侧批次',async()=>{$('dialog').close();await selectRun(v.rightRun);})));
 });
}

function pageDiagnosticsPanel(){
 const attempts=state.pageAttempts||groupPageAttempts(state.events,state.runId);
 if(!attempts.length&&!state.pageAttemptId)return null;
 const current=attempts.find(a=>a.pageAttemptId===state.pageAttemptId),status={succeeded:'已就绪并可交互',failed:'失败',abandoned:'已离开',suspected:'疑似白屏，尚未确认',incomplete:'证据未完整'};
 return el('section',{class:'page-diagnostics','aria-label':'RN 页面尝试诊断'},el('div',{class:'page-diagnostics-head'},el('label',{},'页面尝试 ',el('select',{'aria-label':'筛选页面尝试',onChange:e=>task(async()=>{state.pageAttemptId=e.target.value;state.selected.clear();state.eventDetails=null;state.eventId='';state.source=null;await loadEvents();render({preserveInputs:false});})},el('option',{value:'',selected:!state.pageAttemptId},'全部事件'),!current&&state.pageAttemptId?el('option',{value:state.pageAttemptId,selected:true},state.pageAttemptId+' · 当前筛选未加载'):null,attempts.map(a=>el('option',{value:a.pageAttemptId,selected:a.pageAttemptId===state.pageAttemptId},`${a.pageName} · ${a.pageAttemptId} · ${status[a.status]}${a.slow?' · 慢':''}${a.testInjected?' · 受控故障':''} · 匹配 ${a.matchingEventCount??a.eventCount} 条`)))),current?el('strong',{},status[current.status],current.slow?' · 加载慢':'',current.testInjected?' · 受控故障':''):null),note('尝试状态按服务端完整批次汇总，不受级别、关键词或时间筛选影响。匹配数量、日志、时间分布和导出使用当前筛选范围；缺少就绪证据不代表确认白屏。'),current?el('div',{},current.retryOf?note('重试自 '+current.retryOf):null,current.testInjected?note('受控故障场景：'+current.scenarios.join(' / ')):null,current.durationMs!==null?note('事件报告耗时 '+current.durationMs+' ms'):null,current.gaps.length?note(current.gaps.join('；')):null,el('div',{class:'page-diagnostic-stages'},current.events.map(event=>{const d=pageDiagnostic(event);return el('div',{},el('small',{},d.stage+' · '+d.outcome),button(eventSummary(event)?.title||d.eventName,()=>openEvent(event),'textbutton'),d.testInjected?el('small',{},'受控故障'):null);})),note(current.stagesTruncated?`共 ${current.eventCount} 条，阶段导航展示前后各 24 条；下方可继续翻页阅读全部事件。`:'阶段导航来自完整批次，可能包含筛选外事件；点击查看原文后可保存证据。')):state.pageAttemptId?note('当前基础筛选或已加载范围内没有此尝试的事件，可调整筛选或加载更多。'):null);
}
function reader(){return el('section',{class:'desk-reader','data-scroll':'reader','aria-label':'日志阅读区'},run()&&!readable(run())?el('div',{},empty(active(run())?'解析处理中，完成后发布可读事件。':'这份日志尚不可读，原文件与历史记录都已保留。'),button('查看解析与恢复',()=>{state.tool='parse';render();},'primary'),active(run())?button('取消解析',async()=>{await api(`/parse-runs/${run().id}/cancel`,{method:'POST',body:{}});await refresh();}):null):run()?el('div',{},run().errorCount?el('div',{class:'reader-coverage'},`当前批次部分可读 · ${run().errorCount} 条记录未发布`,button('查看处理记录',()=>{state.tool='parse';render();},'textbutton')):null,el('div',{class:'reader-topline'},el('b',{},'事件时间线'),el('span',{},`${state.total} 条事件 · 已选 ${state.selected.size} 条`)),histogram(),filterForm(),pageDiagnosticsPanel(),el('div',{class:'reader-resultline'},el('small',{},state.pageAttemptId?`当前尝试已加载 ${state.window?.loaded??filterPageAttempt(state.events,state.runId,state.pageAttemptId).length} 条 · 此尝试匹配 ${state.total} 条`:`匹配 ${state.total} 条 · 已显示 ${state.window?.loaded??state.events.length} 条`),el('div',{},button('保存全部匹配事件为证据',async()=>{const events=filterPageAttempt(state.events,state.runId,state.pageAttemptId);if(state.total>100)throw new Error('筛选结果超过 100 条，请缩小范围或勾选需要的事件');if(state.pageAttemptId&&state.nextCursor)throw new Error('当前尝试还有未加载范围，请加载更多，或逐条勾选已加载事件');state.selected=new Set(events.map(e=>e.id));await addLogEvidence();},'textbutton'),button('保存所选证据',async()=>{await addLogEvidence();state.tool='evidence';render();},'textbutton'),button('保存所选并打开 AI 排查',async()=>{await addLogEvidence();state.tool='ai';render();document.querySelector('[name=question]')?.focus();},'textbutton'))),el('div',{id:'logs',class:'desk-log-list','data-scroll':'events'},state.eventsLoading?empty('正在读取匹配事件与时间分布…'):state.window?.loaded?virtualEvents({...state.window,row:eventRow,onError:e=>{
 if(e.status===401||e.status===403||e.status===410){
  task(()=>{throw e;});
 }else notify(e.message,true);
}}):filterPageAttempt(state.events,state.runId,state.pageAttemptId).length?filterPageAttempt(state.events,state.runId,state.pageAttemptId).map(eventRow):empty('没有匹配事件。调整页面尝试、关键词、级别、模块或时间范围。'),state.nextCursor?button('加载更多',async()=>{await loadEvents(true);render();}):null),eventDetails()):asset()?el('div',{class:'empty'},el('div',{class:'empty-symbol'},'≋'),el('h3',{},'原文件已保存，等待解析'),el('p',{},asset().name),button('开始解析',()=>{state.tool='parse';render();},'primary')):el('div',{class:'empty'},el('div',{class:'empty-symbol'},'≋'),el('h3',{},'先取得问题现场的日志'),el('p',{},'可以从设备补采，或导入本地文件。已有调查记录不受影响。'),el('div',{class:'toolbar'},button('配置补采',()=>{state.tool='collect';render();},'primary'),button('导入本地日志',upload))));}
function filterForm(){const f=form([field('query','日志关键词',state.filters.query||''),field('level','日志级别',state.filters.level||'','text',[{value:'',label:'全部级别'},'TRACE','DEBUG','INFO','WARN','ERROR','FATAL']),field('module','日志模块',state.filters.module||''),el('details',{class:'time-filter'},el('summary',{},'时间与更多筛选'),field('type','日志类型',state.filters.type||''),field('unknownTime','时间身份',state.filters.unknownTime||'','text',[{value:'',label:'全部事件'},{value:'only',label:'仅时间未知'},{value:'exclude',label:'排除时间未知'}]),timeField('start','开始时间',state.filters.start||''),timeField('end','结束时间',state.filters.end||''))],'筛选',async v=>{state.filters=normalizeTimes(v,['start','end']);state.selected.clear();state.eventId='';state.eventDetails=null;state.source=null;await loadEvents();render();});f.className='desk-filters';f.querySelector('[name=query]').setAttribute('placeholder','搜索事件、requestId、错误信息…');f.querySelector('[name=module]').setAttribute('placeholder','全部模块 / 输入模块名');f.append(button('清除',async()=>{state.filters={};state.pageAttemptId='';state.selected.clear();state.eventId='';state.eventDetails=null;state.source=null;await loadEvents();render({preserveInputs:false});}));return f;}
function histogramBar(count,max){const span=el('span');span.style.height=`${Math.max(5,count/max*100)}%`;return span;}
function histogram(){const h=state.histogram;if(!h)return el('div',{id:'desk-minimap'});const buckets=h.buckets||[],max=Math.max(1,...buckets.map(b=>b.count));return el('div',{id:'desk-minimap','aria-label':`筛选后时间分布，共 ${h.total} 条，时间未知 ${h.unknownTime||0} 条`},el('div',{class:'desk-bars'},buckets.map(b=>el('button',{type:'button',class:b.errors?'has-errors':'',disabled:!b.count,title:`${formatClock(b.time)} · ${b.count} 条事件 / ${b.errors||0} 条错误`,'aria-label':`定位 ${formatClock(b.time)}，${b.count} 条事件`,onClick:()=>{const event=b.firstEventId?{id:b.firstEventId}:state.events.find(e=>Date.parse(e.time)>=Date.parse(b.time));if(event)task(()=>openEvent(event));else notify('该时间段尚未加载，请继续加载事件。');}},histogramBar(b.count,max)))),el('div',{class:'desk-time-labels'},el('span',{},formatClock(h.rangeStart||buckets[0]?.time)),el('span',{},`点击刻度定位 · 红色为错误 · 时间未知 ${h.unknownTime||0} 条`),el('span',{},formatClock(h.rangeEnd||buckets.at(-1)?.time))));}

async function openEvent(e){const project=state.project,token=state.token,runId=state.runId,issueId=state.issueId;state.eventId=e.id;state.source=null;state.eventDetails=null;const [context,related]=await Promise.all([api(`/events/${e.id}/context`),api(`/events/${e.id}/related`)]);if(project!==state.project||token!==state.token||runId!==state.runId||issueId!==state.issueId||state.eventId!==e.id)return;const authenticated=list(context,'events').find(event=>event.id===e.id);if(!authenticated||authenticated.runId&&authenticated.runId!==runId)throw new Error('该事件当前不可读取，请刷新后重试');state.eventDetails={event:authenticated,context,related};render({preserveInputs:false});}
function setEventSelection(id,checked){if(checked&&!state.selected.has(id)&&state.selected.size>=100)throw new Error('每份日志证据最多选择 100 条事件，请先取消部分选择');checked?state.selected.add(id):state.selected.delete(id);}
function eventRow(e){const summary=eventSummary(e);return el('div',{class:'desk-log-row '+(state.eventId===e.id?'selected':'')},el('input',{type:'checkbox',checked:state.selected.has(e.id),'aria-label':'选择事件 行 '+e.line,onChange:event=>{task(()=>{setEventSelection(e.id,event.target.checked);render();});}}),el('button',{type:'button',onClick:()=>task(()=>openEvent(e))},el('span',{class:'event-clock'},formatClock(e.time),el('small',{},'L'+e.line)),el('span',{class:'event-body'},el('span',{class:'event-meta'},el('b',{class:'event-level '+(['ERROR','FATAL'].includes(String(e.level).toUpperCase())?'error':'')},String(e.level||'未知').toUpperCase()),el('span',{},text(e.module))),summary?el('span',{class:'event-summary'},el('strong',{},summary.title),summary.detail?el('small',{},summary.detail):null,el('small',{},'尝试 '+summary.attemptId+' · 点击查看原文')):el('span',{},e.content))));}

function eventDetails(){const d=state.eventDetails;if(!d)return el('div',{class:'desk-log-detail'},empty('选择一条命中事件查看详情。'));return el('div',{class:'desk-log-detail'},el('div',{class:'reader-topline'},el('b',{},'L'+d.event.line+' · 原始事件'),button('关闭详情',()=>{state.eventDetails=null;render();},'textbutton')),pre(d.event.content),el('div',{class:'toolbar'},button('加入调查证据',async()=>{setEventSelection(d.event.id,true);await addLogEvidence();}),button('查看关联源码',()=>{state.tool='source';render();}),button('保存此事件并打开 AI 排查',async()=>{state.selected=new Set([d.event.id]);await addLogEvidence();state.tool='ai';render();},'primary')),el('details',{},el('summary',{},'原始相邻上下文'),...list(d.context,'events').map(e=>el('p',{class:'mono'},`${text(e.time)} ${e.content}`))),el('details',{},el('summary',{},'原始字段、文件位置与版本'),pre(d.event)),el('details',{},el('summary',{},'关联请求候选'),note('候选关联不等于同一因果链；缺失身份保持未知。'),pre(d.related)));}
async function addLogEvidence(){
 const problem=issue(),project=state.project,token=state.token,runId=state.runId,ids=[...state.selected].sort(),name=asset()?.name;
 if(!problem)throw new Error('请先选择问题');if(!ids.length)throw new Error('请勾选事件');if(ids.length>100)throw new Error('每条日志证据最多选择 100 条事件，请缩小范围');
 state.evidenceWrites||=new Map();const key=JSON.stringify([project,token,problem.id,runId,ids]);
 if(state.evidenceWrites.has(key))return state.evidenceWrites.get(key);
 if(currentEvidence().some(e=>e.kind==='log'&&e.availability==='available'&&e.originRef?.runId===runId&&JSON.stringify([...(e.originRef.eventIds||[])].sort())===JSON.stringify(ids))){notify('相同事件已在当前工单证据中。');return;}
 const write=(async()=>{await api(`/issues/${problem.id}/evidence`,{method:'POST',body:{kind:'log',label:`${name} · ${ids.length} 条`,originRef:{runId,eventIds:ids}}});if(project!==state.project||token!==state.token)return;await refresh();notify(problem.id===state.issueId?'事件已加入调查证据。':'事件已保存到原工单；当前调查保持。');})();
 state.evidenceWrites.set(key,write);try{return await write;}finally{state.evidenceWrites.delete(key);}
}
async function download(path,name){const blob=await api(path,{download:true});const url=URL.createObjectURL(blob);const a=el('a',{href:url,download:name});document.body.append(a);a.click();a.remove();setTimeout(()=>URL.revokeObjectURL(url),1000);}
async function exportData(kind,{allAttempts=false}={}){const result=await api('/exports',{method:'POST',body:{kind,runId:state.runId||undefined,issueId:state.issueId||undefined,...state.filters,pageAttemptId:kind==='events'&&!allAttempts?state.pageAttemptId||undefined:undefined}});await download(`/exports/${result.id}/content`,kind==='events'?'filtered-events.json':'investigation.json');}
function parseFormats(){return supportedFormats(capabilities()).map(value=>value==='native'?{value,label:'Native SDK 协议'}:value==='web'?{value,label:'Web SDK 协议'}:({auto:{value,label:'自动识别'},jsonl:{value,label:'JSONL · 每行一条'},json:{value,label:'JSON · 结构化记录'},text:{value,label:'纯文本'}}[value]||value));}
function capabilities(){return state.workspace.capabilities||{};}
function toolHeading(eyebrow,title,description){return el('div',{class:'tool-heading'},el('span',{class:'eyebrow'},eyebrow),el('h2',{},title),description?el('p',{},description):null);}
function aiPanel(){state.aiIncludeSource||={};const turns=all('turns').filter(t=>t.issueId===issue().id),latest=turns.at(-1),running=turns.find(active);const includeSource=Object.hasOwn(state.aiIncludeSource,state.issueId)?state.aiIncludeSource[state.issueId]!==false:latest?.includeSource!==false;const delta=evidenceChanges(latest?.snapshot?.evidence||[],currentEvidence(),all('verifications').filter(v=>v.issueId===issue().id));const usable=object=>!expired(object)&&(!object?.availability||object.availability==='available');const parentAvailable=latest?.status==='completed'&&Array.isArray(latest.snapshot?.evidence)&&usable(latest)&&usable(latest.snapshot)&&(latest.snapshot?.evidence||[]).every(e=>usable(e)&&all('evidence').some(current=>current.id===e.id&&usable(current)));const parent=parentAvailable&&(includeSource||latest.includeSource===false)?latest:null;return el('div',{},toolHeading('AI INVESTIGATION · '+(capabilities().model?.configured?'模型已连接':'模型未配置'),'围绕证据继续排查',`${currentEvidence().length} 项证据 · ${all('hypotheses').filter(h=>h.issueId===issue().id).length} 个历史假设`),capabilities().model?.configured===false?el('p',{class:'connector-note'},'模型未配置：可以整理证据、记录验证并人工回写。'):null,run()&&!currentEvidence().some(e=>e.originRef?.runId===state.runId)?el('div',{class:'notice'},'当前阅读的日志尚未加入分析范围。可在左侧选取事件后提问。'):null,el('details',{class:'scope-details'},el('summary',{},`本轮范围 · 新增 ${delta.added.length} / 移出 ${delta.removed.length} / 变化 ${delta.changed.length} / 失效 ${delta.expired.length} / 不可用 ${delta.unavailable.length} / 新反证 ${delta.contradicted.length}`),currentEvidence().map(e=>el('p',{},`${e.label} · ${e.verified?'已核验':'未核验'} · ${label(e.availability)}`)),pre(delta)),el('label',{class:'checkbox'},el('input',{type:'checkbox',name:'includeSource',checked:includeSource,onChange:event=>{state.aiIncludeSource[state.issueId]=event.target.checked;render({preserveInputs:false});}}),'本轮使用源码证据'),includeSource?null:note('本轮不发送源码证据；排除源码时不会沿用包含源码的历史回答。人工材料仍按未核验材料处理。'),el('div',{class:'desk-ai-actions'},button('查看分析范围',()=>{state.tool='evidence';render();}),button('补采缺失日志',()=>{state.tool='collect';render();})),el('div',{id:'conversation'},turns.length?turns.map(turnCard):empty('先在左侧选取事件，或直接描述需要澄清的问题。')),el('div',{class:'composer panel'},el('h3',{},'继续提问'),latest?.status==='completed'&&!parentAvailable?note('历史轮次依赖的材料已到期或当前不可用；本轮将以当前证据开始，不继承该历史回答。'):null,el('div',{class:'question-chips'},['已有证据能确认什么？','还有哪些反证或未知项？','下一步应该补采什么日志？'].map(q=>button(q,()=>{state.aiDrafts[state.issueId]=q;render({preserveInputs:false});document.querySelector('[name=question]')?.focus();},'chip',Boolean(running)))),form([field('question','问题 / 追问',state.aiDrafts[state.issueId]||'','textarea')],'发送本轮问题',async v=>{if(!v.question.trim())throw new Error('请输入排查问题');await api(`/issues/${issue().id}/turns`,{method:'POST',body:{question:v.question,includeSource,parentTurnId:parent?.id,contextRevision:issue().contextRevision}});await refresh();}),note(includeSource?`将使用 ${currentEvidence().length} 项证据快照 · 不改写历史回答`:`当前范围共 ${currentEvidence().length} 项；本轮排除源码，实际使用材料可在轮次快照核对。`)),el('details',{},el('summary',{},'连接能力'),pre(capabilities())));}

function turnCard(t){const answer=t.answer;return el('article',{class:'turn card'},heading(t.question,pill(t.status)),note(formatTimestamp(t.createdAt)),el('details',{},el('summary',{},'轮次身份'),pre({轮次标识:t.id,父轮次:t.parentTurnId})),t.availability&&t.availability!=='available'?note('本轮依赖材料当前不可用，相关正文已隐藏。'):null,t.error?el('p',{class:'error-text'},typeof t.error==='string'?t.error:JSON.stringify(t.error)):null,answer?el('div',{},el('p',{},answer.summary),...(answer.claims||[]).map(c=>el('section',{class:'claim'},el('strong',{},label(c.type)),el('p',{},c.text),c.hypothesisId?note(`${c.hypothesisId} · v${text(c.hypothesisVersion)}`):null,el('div',{class:'citations'},(c.citations||[]).map(citation=>{const id=typeof citation==='string'?citation:citation.evidenceId||citation.id;return button('依据 '+text(id),async()=>{const current=await api(`/turns/${t.id}`);const e=current.snapshot?.evidence?.find(e=>e.id===id);modal('本轮引用 · '+text(id),e&&e.availability==='available'&&!expired(e)?pre(e):empty('引用内容当前不可用；保留历史证据身份。'));});})))),heading('证据缺口'),...(answer.unknowns||[]).map(x=>el('p',{},typeof x==='string'?x:JSON.stringify(x))),heading('下一步'),...(answer.nextSteps||[]).map(x=>el('p',{},typeof x==='string'?x:JSON.stringify(x)))):null,button('读取本轮当前可用快照',async()=>{const fresh=await api(`/turns/${t.id}`);modal('本轮固定快照',el('div',{},pre(fresh.snapshot),pre(fresh.retrievalManifest||[])));}),el('div',{class:'actions'},active(t)?button('停止生成',async()=>{await api(`/turns/${t.id}/cancel`,{method:'POST',body:{}});await refresh();}):button('按原快照重试',async()=>{await api(`/turns/${t.id}/retries`,{method:'POST',body:{}});await refresh();}),button('继续追问',()=>{state.tool='ai';render();document.querySelector('[name=question]')?.focus();})) );}
function evidencePanel(){const ids=issue().evidenceIds||[];const historical=all('evidence').filter(e=>e.issueId===issue().id);return el('div',{},toolHeading('EVIDENCE','调查证据',`${ids.length} 项本轮证据 · ${historical.length} 项历史材料`),el('div',{class:'desk-ai-actions'},button('查看 AI 排查',()=>{state.tool='ai';render();}),button('导出调查',()=>exportData('investigation'))),note('日志、源码与人工材料保留原始出处。移出当前范围不会重写旧轮次快照。'),button('添加人工材料',manualEvidence,'primary'),el('div',{class:'toolbar'},button('记录调查判断',hypothesisForm),button('验证当前判断',()=>{state.tool='verify';render();}),button('整理回写工单',()=>{state.tool='handoff';render();})),historical.length?historical.map(e=>el('article',{class:'context-item product-card'},el('strong',{},e.label||e.kind),note(`${e.verified?'已核验':'人工 / 未核验'} · ${label(e.availability)}`),el('details',{},el('summary',{},'证据原始出处'),pre(e.originRef)),button('读取当前可用材料',async()=>{await refresh();const fresh=all('evidence').find(x=>x.id===e.id);modal('材料正文',fresh&&fresh.availability==='available'&&!expired(fresh)?pre(fresh.content):empty('材料已到期或当前无权读取；历史身份保留。'));}),button(ids.includes(e.id)?'移出本轮范围':'加入本轮范围',async()=>{await api(`/issues/${issue().id}/context`,{method:'PATCH',revision:issue().contextRevision,body:ids.includes(e.id)?{add:[],remove:[e.id]}:{add:[e.id],remove:[]}});await refresh();}))):empty('选择日志事件加入证据，或粘贴人工材料。'));}
function manualEvidence(){modal('添加人工材料',form([note('人工粘贴的日志或源码始终标为未核验，不据此确认构建匹配。'),field('kind','类型','manual','text',[{value:'manual',label:'人工说明 / 片段'}]),field('label','材料标题'),field('content','材料正文','','textarea')],'保存材料',async v=>{if(!v.content.trim())throw new Error('请输入材料正文');await api(`/issues/${issue().id}/evidence`,{method:'POST',body:v});$('dialog').close();await refresh();}));}
function sourcePanel(){const e=state.eventDetails?.event;const mappings=all('sourceMappings');return el('div',{},toolHeading('SOURCE CONTEXT','与事件一起读代码','日志选择与代码定位保持同步。'),capabilities().source?.configured===false?el('p',{class:'connector-note'},'源码连接未配置。可添加明确标注的未核验人工片段。'):null,note(e?`事件 ${e.id} · 原资产构建 ${text(asset()?.build)}`:'先在阅读区选中事件。不会从问题上下文借用构建身份。'),form([el('details',{class:'source-options'},el('summary',{},'定位与版本选项'),field('mappingId','配置的构建映射','','text',[{value:'',label:'由服务匹配'},...mappings.map(m=>({value:m.id,label:`${m.app} / ${m.platform} / ${m.build} / ${m.commit}`}))]),field('path','文件路径（如事件缺失）',e?.file||''),field('start','开始行',e?.sourceLine||'','number'),field('end','结束行','','number'))],'查找源码',async v=>{if(!e)throw new Error('请先选中日志事件');const project=state.project,token=state.token,runId=state.runId,issueId=state.issueId,eventId=e.id;state.source=null;const resolved=await api('/source-resolutions',{method:'POST',body:{eventId:e.id,mappingId:v.mappingId||undefined,path:v.path||undefined,start:v.start?Number(v.start):undefined,end:v.end?Number(v.end):undefined}});if(project!==state.project||token!==state.token||runId!==state.runId||issueId!==state.issueId||eventId!==state.eventId)return;state.source=resolved;render();},e?'':'请先在阅读区选中日志事件。'),state.source?el('article',{class:'card'},pill(state.source.status),note(`${text(state.source.path)}:${text(state.source.start)}–${text(state.source.end)}`),state.source.id?el('details',{},el('summary',{},'片段原始身份'),pre({片段标识:state.source.id,映射:state.source.mappingId,提交版本:state.source.commit})):null,el('pre',{class:'code'},state.source.content||JSON.stringify(state.source,null,2)),state.source.id&&issue()?button('加入源码证据',async()=>{await api(`/issues/${issue().id}/evidence`,{method:'POST',body:{kind:'source',label:`${state.source.path}:${state.source.start}`,originRef:{fragmentId:state.source.id,mappingId:state.source.mappingId,path:state.source.path,start:state.source.start,end:state.source.end}}});await refresh();}):null):empty('源码需要可信构建映射及仓库权限。未配置时可记录人工片段。'),button('添加未核验片段',manualEvidence,'',!issue()),el('details',{},el('summary',{},'版本比较'),form([field('leftRef','左侧片段 ID / 引用'),field('rightRef','右侧片段 ID / 引用')],'读取差异',async v=>{const diff=await api('/source-diffs?'+new URLSearchParams(v));modal('源码差异',pre(diff));})),state.session.role==='admin'?el('details',{},el('summary',{},'管理员：登记不可变构建映射'),form(['app','platform','build','repoId','commit'].map(k=>field(k,({app:'应用',platform:'平台',build:'构建',repoId:'仓库标识',commit:'提交版本'})[k])),'登记映射',async v=>{await api('/source-mappings',{method:'POST',body:v});await refresh();})):null);}
function verificationPanel(){
 const history=all('verifications').filter(v=>v.issueId===issue().id),hypotheses=all('hypotheses').filter(h=>h.issueId===issue().id),fixes=history.filter(v=>v.purpose==='fix');
 return el('div',{},toolHeading('VALIDATION','验证当前判断','记录观察，区分支持、反驳与无法确定。'),el('section',{class:'product-card'},el('span',{class:'eyebrow'},'修复验证 · 与假设验证分开'),el('h3',{},'修复是否在目标场景生效？'),el('p',{},'记录构建、预期与实际结果；验证由人执行和记录。'),button('记录修复验证',()=>verificationForm('fix'),'primary'),el('div',{class:'product-fix-history'},fixes.length?fixes.slice().reverse().map(verificationRecord):note('尚无修复验证记录；下方为假设验证。'))),el('section',{class:'panel',id:'hypotheses'},heading('假设与验证',pill('人工记录')),hypotheses.length?hypotheses.map(h=>el('section',{class:'hypothesis'},el('small',{},'版本 '+h.version),el('h4',{},h.text),pill(h.status||'uncertain'),history.filter(v=>v.hypothesisId===h.id).map(verificationRecord),el('div',{class:'toolbar compact'},button('记录验证结果',()=>verificationForm('hypothesis',h.id))))):note('当前证据尚不足以提出候选假设。先补足直接事实，再记录验证。'),button('记录候选假设',hypothesisForm)),el('div',{class:'toolbar'},button('结合验证结果继续追问',()=>{state.aiDrafts[state.issueId]='结合新增验证结果，重新检查当前假设和未知项。';state.tool='ai';render();}),button('整理回写草稿',()=>{state.tool='handoff';render();},'primary')));
}
function verificationRecord(v){return el('details',{class:'verification-record'},el('summary',{},`${label(v.result)} · ${text(v.build)} · ${formatTimestamp(v.createdAt)}`),el('p',{},'场景：'+text(v.scenario)),el('p',{},'步骤：'+text(v.method)),el('p',{},'预期：'+text(v.expected)),el('p',{},'实际：'+text(v.observed)),note(`执行人 ${text(v.actor)} · ${v.evidenceIds?.length||0} 项证据`),el('details',{},el('summary',{},'原始验证记录'),pre(v)));}
function hypothesisForm(){modal('记录候选假设',form([field('hypothesisText','人工候选假设','','textarea')],'记录候选假设',async v=>{if(!v.hypothesisText.trim())throw new Error('请输入候选假设');await api(`/issues/${issue().id}/hypotheses`,{method:'POST',body:{text:v.hypothesisText}});$('dialog').close();await refresh();}));}
function verificationForm(purpose='hypothesis',hypothesisId='',initial={}){
 const hypotheses=all('hypotheses').filter(h=>h.issueId===issue().id);
 const allowed=purpose==='fix'?['pass','fail']:['uncertain','supported','refuted'];
 modal(purpose==='fix'?'记录修复验证':'记录假设验证',el('div',{onChange:event=>{if(event.target.name!=='purpose')return;const v=values(event.target.form);v.evidenceIds=[...event.target.form.querySelectorAll('[name=verificationEvidence]:checked')].map(n=>n.value);verificationForm(v.purpose,v.hypothesisId,v);}},form([
   field('purpose','验证目的',purpose,'text',[{value:'hypothesis',label:'假设验证'},{value:'fix',label:'修复验证'}]),
   el('div',{hidden:purpose==='fix'},field('hypothesisId','验证哪条假设',hypothesisId,'text',[{value:'',label:'选择当前假设（修复验证不需要）'},...hypotheses.map(h=>({value:h.id,label:`v${h.version} · ${h.text}`}))])),
   field('method','步骤 / 方法',initial.method||'','textarea'),field('expected','预期结果',initial.expected||'','textarea'),field('observed','实际观察',initial.observed||'','textarea'),field('build','验证构建',initial.build||''),field('scenario','验证场景',initial.scenario||''),
   field('result','结果',allowed.includes(initial.result)?initial.result:purpose==='fix'?'':'uncertain','text',purpose==='fix'?[{value:'',label:'选择实际修复验证结果'},{value:'pass',label:'修复：通过'},{value:'fail',label:'修复：未通过'}]:[{value:'uncertain',label:'假设：无法确定'},{value:'supported',label:'假设：支持'},{value:'refuted',label:'假设：反驳'}]),
   el('fieldset',{},el('legend',{},'引用本轮可用证据'),currentEvidence().filter(e=>e.availability==='available'&&!expired(e)).map(e=>el('label',{class:'checkbox'},el('input',{type:'checkbox',name:'verificationEvidence',value:e.id,checked:(initial.evidenceIds||[]).includes(e.id)}),e.label||e.id)))
  ],'保存验证',async(v,f)=>{
   const evidenceIds=[...f.querySelectorAll('[name=verificationEvidence]:checked')].map(n=>n.value);delete v.verificationEvidence;
   if(v.purpose==='hypothesis'&&!['supported','refuted','uncertain'].includes(v.result)||v.purpose==='fix'&&!['pass','fail'].includes(v.result))throw new Error('结果类型与验证目的不一致');
   const hypothesis=hypotheses.find(h=>h.id===v.hypothesisId);
   if(v.purpose==='hypothesis'&&!hypothesis)throw new Error('请先选择已记录的假设版本');
   await api(`/issues/${issue().id}/verifications`,{method:'POST',body:{...v,hypothesisId:v.purpose==='hypothesis'?hypothesis.id:undefined,hypothesisVersion:v.purpose==='hypothesis'?hypothesis.version:undefined,evidenceIds}});$('dialog').close();await refresh();
  })));
}
const draftAutosavers=new Map();
function draftAutosaver(issueRecord){
 const key=state.project+'/'+issueRecord.id;
 let saver=draftAutosavers.get(key);
 const available=d=>!['expired','restricted','unavailable'].includes(d?.availability)&&!expired(d);
 const current=all('handoffDrafts').filter(d=>d.editable&&d.issueId===issueRecord.id&&available(d)).at(-1);
 if(saver&&saver.state().draft&&!available(saver.state().draft)){state.handoffEdits.delete(issueRecord.id);saver.dispose();draftAutosavers.delete(key);saver=null;}
 if(!saver){
  const token=state.token,project=state.project,id=issueRecord.id;
  const request=createAPI({token:()=>token,project:()=>project});
  saver=createDraftAutosaver({draft:current,create:body=>request(`/issues/${id}/handoff-drafts`,{method:'POST',body}),patch:(draft,body)=>request(`/handoff-drafts/${draft.id}`,{method:'PATCH',revision:draft.revision,body}),onState:saveState=>{
   if(state.project===project&&state.issueId===id){const node=$('draft-save-state');if(node)node.textContent=saveState.saving?'正在保存草稿…':saveState.error?'草稿尚未保存：'+saveState.error.message:saveState.dirty?'草稿有未保存编辑':saveState.draft?'草稿已保存至服务器 · v'+saveState.draft.revision:'尚未编辑草稿';}
  }});draftAutosavers.set(key,saver);
 }else saver.updateDraft(current);
 return saver;
}
function rememberHandoff(value){state.handoffEdits.set(state.issueId,value);if(issue())draftAutosaver(issue()).change(value);}
function handoffPanel(){
 const currentIssue=issue();const project=state.project,token=state.token;const inScope=()=>project===state.project&&token===state.token&&currentIssue.id===state.issueId;const saver=draftAutosaver(currentIssue);
 const turns=all('turns').filter(t=>t.issueId===currentIssue.id&&t.status==='completed');
 const updates=all('updates').filter(u=>u.issueId===currentIssue.id);
 const draft=state.draft?.issueId===currentIssue.id&&!state.draft.editable?state.draft:all('handoffDrafts').filter(d=>!d.editable&&d.issueId===currentIssue.id&&!d.usedAt).at(-1);
 const edits=state.handoffEdits.get(currentIssue.id)||saver.state().values||draft||{owner:currentIssue.owner,status:currentIssue.status};
 const stale=draft&&(draft.issueRevision!==currentIssue.revision||draft.contextRevision!==currentIssue.contextRevision||draft.verificationRevision!==currentIssue.verificationRevision||JSON.stringify(pickDraft(draft))!==JSON.stringify(pickDraft(edits)));
 const unavailable=draft&&(['restricted','expired','unavailable'].includes(draft.availability)||expired(draft)||(draft.snapshot?.evidence||[]).some(e=>e.availability&&e.availability!=='available'||expired(e)));
 const blockedReason=unavailable?'预览引用的材料已过期或当前无权读取，不能确认回写。请补充可用证据后重新预览。':stale?'问题、证据、验证或编辑内容已变化，请重新预览后确认。':'';
 const saveState=saver.state();
 return el('div',{},toolHeading('TICKET UPDATE','将调查结果交给下一位','保存结论、未知项、证据快照和验证记录。'),note('编辑草稿自动保存到服务器。生成预览后，仍需核对引用并明确确认回写。'),
  el('p',{class:'muted',id:'draft-save-state','aria-live':'polite'},saveState.saving?'正在保存草稿…':saveState.error?'草稿尚未保存：'+saveState.error.message:saveState.dirty?'草稿有未保存编辑':saveState.draft?'草稿已保存至服务器 · v'+saveState.draft.revision:'尚未编辑草稿'),
  form([
   field('mode','草稿来源',edits.mode||'manual','text',[{value:'manual',label:'人工整理'},{value:'ai',label:'已完成 AI 轮次'}]),
   field('turnId','完成轮次',edits.turnId||'','text',[{value:'',label:'不使用 AI'},...turns.map(t=>({value:t.id,label:t.question}))]),
   field('summary','调查摘要与下一步',edits.summary||'','textarea'),field('owner','负责人',edits.owner??currentIssue.owner??''),
   field('status','建议状态',edits.status||currentIssue.status,'text',['investigating','awaiting_fix','awaiting_verification','resolved','reopened'])
  ],'生成 / 更新预览',async v=>{
   if(!v.summary.trim())throw new Error('请输入调查摘要');if(v.mode==='ai'&&!v.turnId)throw new Error('请选择已完成 AI 轮次');
   rememberHandoff(v);await saver.flush();
   if(!inScope())return;
   const preview=await api(`/issues/${currentIssue.id}/handoff-previews`,{method:'POST',body:{...v,turnId:v.mode==='ai'?v.turnId:undefined,issueRevision:currentIssue.revision,contextRevision:currentIssue.contextRevision,verificationRevision:currentIssue.verificationRevision}});if(!inScope())return;state.draft=preview;render();
  }),
  el('div',{class:'actions'},button('立即保存草稿',async()=>{const f=document.querySelector('[data-form="生成 / 更新预览"]');if(f)rememberHandoff(values(f));await saver.flush();notify('编辑草稿已保存至服务器。');}),button('从所选完成轮次整理摘要',()=>{
   const selected=document.querySelector('[name=turnId]')?.value;const turn=turns.find(t=>t.id===selected);if(!turn)throw new Error('请先选择已完成的 AI 轮次');
   const summary=[turn.answer?.summary,...(turn.answer?.claims||[]).map(c=>`${label(c.type)}：${c.text}`),...(turn.answer?.unknowns||[]).map(x=>'缺口：'+text(x)),...(turn.answer?.nextSteps||[]).map(x=>'下一步：'+text(x))].filter(Boolean).join('\n');
   const node=document.querySelector('[name=summary]');if(node){node.value=summary;document.querySelector('[name=mode]').value='ai';rememberHandoff(values(node.form));}
  })),
  draft?el('article',{class:'draft'},heading('待确认预览',unavailable?pill('材料当前不可用'):stale?pill('草稿已过期'):pill('待人工核对')),el('p',{},draft.summary),note(`状态 ${label(draft.status)} · 负责人 ${text(draft.owner)} · 版本 ${draft.version}`),button('重新读取预览快照',async()=>{const fresh=await api(`/handoff-drafts/${draft.id}`);modal('当前预览快照',pre(fresh));}),note(blockedReason||'编辑内容、证据、验证或问题版本变化后须重新预览。'),button('已核对，确认回写',async()=>{
   const f=document.querySelector('[data-form="生成 / 更新预览"]');const latest=f?values(f):edits;
   if(blockedReason)throw new Error(blockedReason);
   if(stale||JSON.stringify(pickDraft(draft))!==JSON.stringify(pickDraft(latest)))throw new Error('草稿已变化，请保留编辑内容重新预览');
   await api(`/issues/${currentIssue.id}/handoffs`,{method:'POST',revision:currentIssue.revision,key:state.handoffKeys.get(draft.id)||(()=>{const key=idempotencyKey();state.handoffKeys.set(draft.id,key);return key;})(),body:{draftId:draft.id,version:draft.version,hash:draft.hash,confirmed:true}});
   if(!inScope()){if(project===state.project&&token===state.token){await refresh();notify('原调查的工单已更新，当前调查未改变。');}return;}
   state.draft=null;const blank={mode:'manual',turnId:'',summary:'',owner:draft.owner,status:draft.status};state.handoffEdits.set(currentIssue.id,blank);saver.change(blank);try{await saver.flush();}catch{}await refresh();render({preserveInputs:false});notify('内部工单已更新，历史快照已保存。');
  },'primary',Boolean(blockedReason))):null,
  heading('不可变更新历史'),updates.length?updates.slice().reverse().map(u=>el('article',{class:'card'},pill(u.status),el('p',{},u.summary),note(`${text(u.owner)} · ${text(u.mode)} · ${formatTimestamp(u.createdAt)}`),button('读取当前可用快照',async()=>{await refresh();const current=all('updates').find(x=>x.id===u.id);modal('更新快照',current?pre(current.snapshot):empty('当前记录不可访问。'));}))):empty('还没有工单更新。'),
  heading('问题变更历史'),all('issueHistory').filter(h=>h.issueId===currentIssue.id).slice().reverse().map(issueHistoryCard)
 );
}
function issueHistoryCard(history){
 const before=history.before||{},after=history.after||{};
 const changes=[];
 const fields={title:'标题',description:'问题现象',owner:'负责人',priority:'优先级',status:'状态'};
 const compact=value=>{const result=text(value);return result.length>90?result.slice(0,90)+'…':result;};
 const blank=value=>value===undefined||value===null||value==='';
 for(const [key,name]of Object.entries(fields)){
  if(!(blank(before[key])&&blank(after[key]))&&JSON.stringify(before[key])!==JSON.stringify(after[key]))changes.push(`${name}：${before[key]===undefined?'未填写':compact(key==='status'?label(before[key]):before[key])} → ${compact(key==='status'?label(after[key]):after[key])}`);
 }
 const contextLabels={app:'应用',platform:'平台',environment:'环境',device:'设备',version:'版本',build:'构建',begin:'开始时间',end:'结束时间'};
 for(const [key,name]of Object.entries(contextLabels)){
  if(!(blank(before.context?.[key])&&blank(after.context?.[key]))&&JSON.stringify(before.context?.[key])!==JSON.stringify(after.context?.[key]))changes.push(`${name}：${compact(before.context?.[key])} → ${compact(after.context?.[key])}`);
 }
 for(const [key,name]of [['assetIds','关联日志'],['evidenceIds','证据范围']]){
  if(JSON.stringify(before[key]||[])!==JSON.stringify(after[key]||[]))changes.push(`${name}：${before[key]?.length||0} → ${after[key]?.length||0} 项`);
 }
 const reason=history.reason==='Issue created'?'记录初始问题范围':history.reason;
 return el('article',{class:'card'},heading(label(history.action),after.status?pill(after.status):null),note(`${formatTimestamp(history.createdAt)} · ${text(history.actor)} · 版本 ${text(history.revision)}`),changes.length?el('ul',{},changes.map(change=>el('li',{},change))):note(history.availability&&history.availability!=='available'?'记录正文当前不可用。':'未改变问题字段。'),reason?el('p',{},'原因 / 说明：'+compact(reason)):note('未填写变更原因。'),el('details',{},el('summary',{},'原始记录详情'),pre(history)));
}

window.addEventListener('beforeunload',event=>{if([...draftAutosavers.values()].some(s=>s.state().dirty||s.state().saving)){event.preventDefault();event.returnValue='';}});
async function legacyTasks(){
 const result=await api('/legacy/tasks');const tasks=list(result,'tasks');
 modal('已授权历史任务 · 只读',el('div',{},note('Native / Web 旧标识与工作台资产标识独立保存。仅显示服务端明确授权的项目映射。'),tasks.length?tasks.map(t=>el('article',{class:'card'},el('strong',{},`${text(t.legacyRef?.kind)} / ${text(t.legacyRef?.taskId)}`),note(`${text(t.appId)} · ${text(t.platform)} · ${text(t.deviceId)} · 构建 ${text(t.build)} · ${text(t.logDate)}`),pre(t),t.legacyRef?.kind==='web'?button('查询 Web 日志',()=>legacyWebIndexes(t)):null,button('读取已知详情 ID',()=>legacyDetail(t)))):empty('没有已授权历史任务。')));
}
function legacyWebIndexes(task,keyword='',indexes=[]){
 const id=encodeURIComponent(task.legacyRef.taskId);
 modal('查询 Web 日志',el('div',{},form([field('keyword','日志关键词',keyword)],'筛选',async v=>{
  const rows=await api(`/legacy/tasks/web/${id}/indexes?keyword=${encodeURIComponent(v.keyword)}`);
  legacyWebIndexes(task,v.keyword,list(rows,'indexes'));
 }),note(`匹配 ${indexes.length} 条`),indexes.map(row=>button(`日志 ID ${row.detailId} · 类型 ${row.logType}`,()=>legacyDetail(task,String(row.detailId))))));
}
function legacyDetail(taskRecord,detailId=''){
 const ref=taskRecord.legacyRef;
 modal('历史任务详情 · '+text(ref?.taskId),form([note('输入该历史任务的原始详情 ID；不会转成工作台 eventId。'),field('detailId','原始详情 ID',detailId)],'读取原始详情',async v=>{
  if(!v.detailId.trim())throw new Error('请输入历史详情 ID');
  const detail=await api(`/legacy/tasks/${encodeURIComponent(ref.kind)}/${encodeURIComponent(ref.taskId)}/details/${encodeURIComponent(v.detailId.trim())}`);
  modal('历史详情 · 只读',el('div',{},pre(detail),issue()?button('作为人工材料加入当前调查',async()=>{await api(`/issues/${issue().id}/evidence`,{method:'POST',body:{kind:'manual',label:`历史 ${ref.kind} / ${ref.taskId} / ${v.detailId}`,originRef:{legacyRef:detail.legacyRef},content:JSON.stringify(detail)}});$('dialog').close();await refresh();}):null,note('历史材料作为未核验人工材料保存，并保留独立原始标识。')));
 }));
}

const collectionUI=createCollectionUI({el,button,field,form,heading,note,pill,empty,modal,api,refresh,getState:()=>state,upload,selectRun,openIssue,assetCard});
function collection(){return collectionUI.page();}
async function demoMaterials(action){const fixtures=await api('/demo-fixtures');modal('演示材料',el('div',{},note('样例仅在明确标记的演示项目中载入，不混入真实调查。'),list(fixtures,'fixtures').map(f=>el('article',{class:'panel'},el('h3',{},f.name||f.id),el('p',{},f.description||''),action!=='load'?button('下载样例',()=>download(`/demo-fixtures/${f.id}/download`,f.name||'demo.jsonl')):null,action!=='download'?button('载入演示项目',async()=>{await api(`/demo-fixtures/${f.id}/load`,{method:'POST',body:{}});$('dialog').close();state.page='reader';await refresh();}):null))));}

function captureReadingView(){return {loaded:state.window?.loaded??state.events.length,selected:[...state.selected],scrolls:Object.fromEntries([...document.querySelectorAll('[data-scroll]')].map(n=>[n.dataset.scroll,n.scrollTop])),pageScroll:window.scrollY,library:state.library};}
let navigationEpoch=0;
const navigation=createNavigation({history,location,getState:()=>({...state,readingView:captureReadingView()}),restore:async snapshot=>{
 if(!state.session)return;
 const epoch=++navigationEpoch;
 const changedProject=snapshot.project!==state.project;
 if(changedProject)clearContent();
 Object.assign(state,snapshot);state.restoreWindow=snapshot.readingView.loaded;state.pendingReadingView=snapshot.readingView;state.library=snapshot.readingView.library;state.eventId='';state.eventsRequest=(state.eventsRequest||0)+1;state.eventsReadKey='';state.attemptsReadKey='';state.pageAttempts=[];state.window=null;state.events=[];state.selected.clear();state.eventDetails=null;state.source=null;state.histogram=null;state.nextCursor='';
 if(changedProject)state.session=await api('/session');
 await refresh();
 if(epoch!==navigationEpoch)return;
 if(snapshot.eventId&&state.runId===snapshot.runId)await openEvent({id:snapshot.eventId});
 render({preserveInputs:false,history:'replace'});
}});
history.scrollRestoration='manual';
document.addEventListener('scrollend',()=>navigation.capture(),true);
window.addEventListener('popstate',event=>task(()=>navigation.restore(event.state)));
window.addEventListener('hashchange',()=>task(()=>navigation.restore(history.state)));

render();
// Poll only real queued work. A failed refresh is visible; browser disconnects never
// turn running server operations into fabricated cancellation or completion.
let polling=false;
setInterval(async()=>{if(!state.session||polling||!all('parseRuns').some(active)&&!all('turns').some(active)&&!all('collections').some(collectionActive)&&Date.now()-lastWorkspaceRefresh<20000)return;polling=true;try{await task(()=>refresh({background:true}));}catch(e){notify(`更新进度失败：${e.message}`,true);}finally{polling=false;}},2000);
