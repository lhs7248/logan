// Synthetic data only. Run against an isolated local workbench.
const {chromium}=require('playwright-core');
const assert=require('node:assert/strict');
const fs=require('node:fs');
const {idempotencyKey}=require('../internal/workbenchui/static/api.mjs');
const origin=process.env.WORKBENCH_TEST_URL;
const base=process.env.WORKBENCH_READER_BASELINE;
const token=process.env.WORKBENCH_ACCEPTANCE_TOKEN;
const project=process.env.WORKBENCH_TEST_PROJECT;
const dir=process.env.WORKBENCH_TEST_OUTPUT;
assert(/^http:\/\/127\.0\.0\.1:\d+$/.test(origin)&&token&&project&&dir);
async function api(path,body){
 const res=await fetch(origin+'/logan-web/api/workbench/v1'+path,{
  method:body?'POST':'GET',redirect:'error',
  headers:{Authorization:'Bearer '+token,'X-Project-ID':project,'Idempotency-Key':idempotencyKey(),...(body instanceof FormData?{}:{'Content-Type':'application/json'})},
  body:body instanceof FormData?body:JSON.stringify(body)
 });
 assert(res.ok,path+' '+res.status);
 return (await res.json()).data;
}
async function main(){
 const issue=await api('/issues',{title:'阅读性能验证',context:{platform:'web'}});
 const form=new FormData();
 form.append('metadata',JSON.stringify({issueId:issue.id,platform:'web',declaredFormat:'text'}));
 form.append('files',new Blob([Array.from({length:10000},(_,i)=>'line '+(i+1)+' '+('示例内容 '.repeat(i%19+1))).join('\n')]),'reader.txt');
 const batch=await api('/imports',form);
 const run=await api('/assets/'+batch.assets[0].id+'/parse-runs',{format:'text'});
 for(let i=0;i<200;i++){
  const r=await api('/parse-runs/'+run.id);
  if(r.status==='succeeded')break;
  assert(['queued','running'].includes(r.status)&&i<199);
  await new Promise(resolve=>setTimeout(resolve,100));
 }
 const url=origin+'/#project='+project+'&page=reader&issue='+issue.id+'&run='+run.id;
 const browser=await chromium.launch({executablePath:process.env.CHROME_BIN,headless:true});
 const page=await browser.newPage({viewport:{width:1440,height:960}});
 async function compareStates(label,baseline){
  const view=await browser.newPage({viewport:{width:1440,height:960}});
  view.setDefaultTimeout(8000);
  let histogramCalls=0;
  view.on('request',r=>{if(r.url().includes('/histogram?'))histogramCalls++});
  await view.clock.setFixedTime(new Date());
  if(baseline)await view.route('**/app.js',route=>route.fulfill({path:baseline,contentType:'application/javascript'}));
  await view.goto(url);
  await view.locator('[name=token]').fill(token);
  await view.getByText('连接工作台',{exact:true}).click();
  await view.getByLabel('选择事件 行 1',{exact:true}).waitFor();
  async function capture(kind){
   await view.mouse.move(0,0);
   await view.screenshot({path:dir+'/'+label+'-'+kind+'.png',mask:[view.locator('#global-status')]});
  }
  await capture('normal');
  await view.getByLabel('选择事件 行 1',{exact:true}).check();
  for(let p=2;p<=6;p++){
   await view.locator('#logs').getByText('加载更多',{exact:true}).click();
   await view.getByText('匹配 10000 条 · 已显示 '+p*200+' 条',{exact:true}).waitFor();
  }
  const session=await view.context().newCDPSession(view);
  await session.send('HeapProfiler.collectGarbage');
  const sample={histogramCalls,heap:(await session.send('Runtime.getHeapUsage')).usedSize,rows:await view.locator('.desk-log-row').count()};
  console.log(label,sample);
  fs.writeFileSync(dir+'/'+label+'-six.json',JSON.stringify(sample));
  if(!baseline)assert.equal(histogramCalls,1);
  const query=view.locator('[name=query]');
  await query.fill('no-such-log-2af');
  await query.press('Enter');
  await view.getByText('没有匹配事件。',{exact:false}).waitFor();
  await capture('empty');
  await view.route('**/events?*',route=>route.fulfill({status:503,json:{error:{code:'STORE_UNAVAILABLE',message:'读取暂不可用'}}}),{times:1});
  await query.fill('line');
  await query.press('Enter');
  await view.locator('#notice').getByText(/读取暂不可用/).waitFor();
  await capture('error');
  await query.press('Enter');
  await view.getByLabel('选择事件 行 1',{exact:true}).waitFor();
  await view.close();
 }
 const errors=[];
 page.on('pageerror',e=>errors.push(e.message));
 let stats=0,reads=0;
 page.on('request',r=>{if(r.url().includes('/histogram?'))stats++;if(r.url().includes('/events?'))reads++});
 page.setDefaultTimeout(6000);
 const cdp=await page.context().newCDPSession(page);
 const samples=[];
 async function sample(p){
  await cdp.send('HeapProfiler.collectGarbage');
  const heap=(await cdp.send('Runtime.getHeapUsage')).usedSize;
  const rows=await page.locator('.desk-log-row').count();
  assert(rows>0&&rows<80);
  samples.push({p,heap,rows});
 }
 try{
  if(base){
   await compareStates('baseline',base);
   await compareStates('candidate');
  }
  await page.goto(url);
  await page.locator('[name=token]').fill(token);
  await page.getByText('连接工作台',{exact:true}).click();
  const logs=page.locator('#logs');
  const box=n=>page.getByLabel('选择事件 行 '+n,{exact:true});
  await box(1).check();
  await box(1).waitFor();
  assert(await box(1).isChecked());
  await sample(1);
  await page.screenshot({path:dir+'/reader-first.png'});
  for(let p=2;p<=50;p++){
   await logs.getByText('加载更多',{exact:true}).click();
   await page.getByText('匹配 10000 条 · 已显示 '+p*200+' 条',{exact:true}).waitFor();
   if(p===6||p===25||p===50)await sample(p);
  }
  assert.equal(stats,1);
  const statsBeforeReturn=stats;
  await logs.evaluate(el=>el.scrollTop=el.scrollHeight);
  await box(10000).check();
  await page.waitForFunction(()=>document.activeElement?.getAttribute('aria-label')==='选择事件 行 10000');
  await page.screenshot({path:dir+'/reader-last.png'});
  const before=reads;
  const position=await logs.evaluate(el=>el.scrollTop);
  await page.locator('#nav').getByText('问题调查').click();
  await page.goBack();
  await box(10000).waitFor();
  assert(await box(10000).isChecked());
  const returned=await logs.evaluate(el=>el.scrollTop);
  assert(Math.abs(returned-position)<5,'scroll offset did not recover');
  assert(reads-before<=3);
  await page.route('**/events?*',route=>route.fulfill({status:503,json:{error:{code:'STORE_UNAVAILABLE',message:'重新加载失败'}}}),{times:1});
  await logs.evaluate(el=>el.scrollTop=0);
  await page.getByText('重新读取本页',{exact:true}).first().click();
  await box(1).waitFor();
  assert(await box(1).isChecked());
  await page.getByText('保存所选证据',{exact:true}).first().click();
  await page.getByText('事件已加入调查证据。',{exact:true}).waitFor();
  const ws=await api('/workspace');
  const evidence=ws.evidence.find(e=>e.originRef?.runId===run.id);
  assert.deepEqual(evidence.originRef.eventIds.sort(),[run.id+'-1',run.id+'-10000'].sort());
  assert.deepEqual(errors,[]);
  const result={samples,statsBeforeReturn,reads,stats,position,returned,retry:true,selection:true,focus:true,evidence:true};
  fs.writeFileSync(dir+'/reader.json',JSON.stringify(result));
  console.log(result);
 }catch(err){
  console.error('browser errors',errors,'notice',await page.locator('#notice').textContent(),'requests',stats,reads);
  await page.screenshot({path:dir+'/reader-error.png'});
  throw err;
 }finally{await browser.close()}
}
main().catch(err=>{console.error(err);process.exitCode=1});
