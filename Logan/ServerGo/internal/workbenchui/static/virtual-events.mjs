// Only cursor boundaries and measured heights survive eviction. Body pages
// are refetched under the current project and immutable run/filter identity.
export function virtualEvents({pages,read,row,onError,focus}) {
 const host=document.createElement('div');
 const top=document.createElement('div'),bottom=document.createElement('div');
 host.append(top,bottom);
 const extra=new Map(),pending=new Map(),failures=new Map(),nodes=new Map();
 let frame=0,lastWidth=0,stopped=false,anchor=0;
 const estimate=64;
 const size=p=>p.layout.height??p.count*estimate;
 function schedule(){
  if(!frame&&!stopped)frame=requestAnimationFrame(draw);
 }
 function fetchPage(p){
  if(failures.has(p)||pending.has(p)||extra.has(p)||p.rows)return;
  const controller=new AbortController();
  pending.set(p,controller);
  read(p,controller.signal).then(rows=>{
   if(!host.isConnected||controller.signal.aborted)return;
   extra.set(p,rows);
   while(extra.size>3)extra.delete(extra.keys().next().value);
   schedule();
  }).catch(error=>{
   if(!host.isConnected||controller.signal.aborted)return;
   onError(error);
   failures.set(p,true);
   schedule();
  }).finally(()=>{
   pending.delete(p);
   if(controller.signal.aborted)schedule();
  });
 }
 function placeholder(p,h) {
  const n=document.createElement('div');
  n.style.height=h+'px';
  if(!failures.has(p))n.textContent='正在读取…';
  else{
   n.dataset.failed='true';
   const retry=document.createElement('button');
   retry.textContent='重新读取本页';
   retry.onclick=()=>{failures.delete(p);schedule();};
   n.append(retry);
  }
  return n;
 }
 function draw(){
  frame=0;
  if(stopped||!host.isConnected)return;
  const box=host.parentElement;
  box.style.overflowAnchor='none';
  if(lastWidth&&lastWidth!==box.clientWidth){
   for(const p of pages){delete p.layout.height;delete p.layout.heights;}
  }
  lastWidth=box.clientWidth;
  const y=box.scrollTop, end=y+box.clientHeight+400;
  let offset=0,first=null,after=0,index=0;
  const wanted=new Set(),visible=new Map();
  for(const p of pages){
   if(offset+size(p)<y-400||offset>end){offset+=size(p);index+=p.count;continue;}
   wanted.add(p);
   const rows=p.rows||extra.get(p);
   if(!rows)fetchPage(p);
   for(let i=0;i<p.count;i++,index++){
    const h=p.layout.heights?.[i]??estimate;
    if(offset+h>y-400&&offset<end){
     first??=offset;
     if(offset<=y)anchor=index;
     let n=nodes.get(index);
     if(!n||(!n.dataset.eventId&&(rows||Boolean(n.dataset.failed)!==failures.has(p)))){
      if(rows){
       n=row(rows[i]);n.dataset.eventId=rows[i].id;
      }else{
       n=placeholder(p,h);
      }
      n.dataset.row=String(index);
     }
     visible.set(index,{n,p,i});after=offset+h;
    }
    offset+=h;
   }
  }
  for(const p of failures.keys())if(!wanted.has(p))failures.delete(p);
  for(const [p,c] of pending)if(!wanted.has(p))c.abort();
  for(const [k,n] of nodes)if(visible.get(k)?.n!==n){n.remove();nodes.delete(k);}
  top.style.height=(first??offset)+'px';
  bottom.style.height=Math.max(0,offset-after)+'px';
  let prev=top;
  for(const [k,{n}] of visible){
   if(prev.nextSibling!==n)prev.after(n);
   nodes.set(k,n);prev=n;
  }
  let shift=0,changed=false;
  for(const [k,{n,p,i}] of visible){
   if(!n.dataset.eventId)continue;
   const h=n.getBoundingClientRect().height;
   const delta=h-(p.layout.heights?.[i]??estimate);
   if(h>0&&Math.abs(delta)>.1){
    p.layout.height=size(p)+delta;
    (p.layout.heights??=[])[i]=h;
    if(k<anchor)shift+=delta;
    changed=true;
   }
   if(focus?.id===n.dataset.eventId){
    n.querySelector(focus.checkbox?'input':'button')?.focus({preventScroll:true});
    focus=null;
   }
  }
  if(shift)box.scrollTop=y+shift;
  if(changed)schedule();
 }
 bottom.style.height=pages.reduce((total,p)=>total+size(p),0)+'px';
 host.start=active=>{
  focus=active||focus;
  const box=host.parentElement;
  const observer=new ResizeObserver(schedule);
  observer.observe(box);
  box.addEventListener('scroll',schedule,{passive:true});
  draw();
  host.stop=()=>{
   stopped=true;observer.disconnect();box.removeEventListener('scroll',schedule);
   cancelAnimationFrame(frame);
   for(const controller of pending.values())controller.abort();
  };
 };
 return host;
}
