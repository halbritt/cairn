/* Local design fixture. There are no remote reads or writes. */
const main = document.querySelector('main');
const picker = document.querySelector('#scenario');
const announce = document.querySelector('#announce');
const stages = ['Recorded', 'Received', 'Executed', 'Checked'];
const option = (i) => archive.options[i];
Object.entries(scenarioNames).forEach(([value, name]) => picker.add(new Option(name, value)));
const href = (s) => '#' + new URLSearchParams(s);
const nav = (s, label, cls='') => `<a class="${cls}" href="${href(s)}">${label}</a>`;
const tag = (label, tone='') => `<span class="tag ${tone}">${label}</span>`;
const facts = (pairs) => `<dl class="facts">${pairs.map(([k,v])=>`<div><dt>${k}</dt><dd>${v}</dd></div>`).join('')}</dl>`;
const action = (s,label) => nav(s,label,'button');
const second = (s,label) => nav(s,label,'button secondary');
const paths = new Map();
const earlier = new Map();
const bookmark = (s) => [s.scene,s.view,s.id,s.view==='source'?s.ref:''].join('/');
const run = new Map();
const deferred = new Set();
const investigations = new Set();
const scopeKey = (s) => s.scene + '/' + s.id;
const viewportLimit = () => matchMedia('(max-width:760px)').matches ? 2 : 3;
function attemptNumber(s) { return (earlier.get(s.scene)?.length || 0)+1; }
function evidenceTimes(s,attempt=attemptNumber(s)) {
  const offsets = [14,15,18,24];
  return offsets.map(minute=>{
    const total=600+minute+(attempt-1)*12;
    return [Math.floor(total/60),total%60].map(n=>String(n).padStart(2,'0')).join(':');
  });
}
function recordIDs(s,attempt=attemptNumber(s)) {
  const suffix=attempt>1?'-r'+attempt:'';
  return ['reply-48','receipt-49','execution-31','check-52'].map(key=>key+suffix);
}
function timestamp(s) {
  const i={recorded:0,received:1,executed:2,passed:3,failed:3}[s.stage];
  return i===undefined?'10:12':evidenceTimes(s)[i];
}
function locationState() {
  const params = Object.fromEntries(new URLSearchParams(location.hash.slice(1) || location.search.slice(1)));
  const scene = Object.hasOwn(scenarioNames,params.scene) ? params.scene : 'healthy';
  const id = [archive.key,...otherIssues.map(x=>x[0])].includes(params.id) ? params.id : '';
  const view = ['source','preview','list','case','status','objectives'].includes(params.view) ? params.view : 'desk';
  const stage = ['recorded','received','executed','passed','failed'].includes(params.stage) ? params.stage : '';
  const traceID=/^(reply-48|receipt-49|execution-31|check-52)(-r[1-9][0-9]*)?$/;
  const ref = traceID.test(params.ref) ? params.ref : (observations.find(x=>x.id===params.ref)?.id || observations[0].id);
  const stored = run.get(scene);
  return {scene, view, id:id || 'archive', choice: view==='preview' ? (params.choice==='1'?'1':'0') : (stored?.choice || (params.choice==='1'?'1':'0')), stage:stored?.stage || stage, ref};
}
function route(s, changes) { return {...s,...changes}; }
const issueStatus = (s) => ({recorded:'Awaiting receipt',received:'Awaiting execution',executed:'Awaiting verification',passed:'Verified',failed:'Decision reopened'}[s.stage] || 'Needs your decision');
const active = (s) => !s.stage || s.stage==='failed';
function linkCase(s,id,label) { return nav(route(s,{view:'case',id}),label); }
function backDesk(s) { return nav(route(s,{view:s.scene==='busy'?'list':'desk'}),'← '+(s.scene==='busy'?'All decisions':'Overview'),'back'); }
function issueRow(s,id,title,by,time,sub='') {
  return `<li><a class="issue-row" href="${href(route(s,{id,view:'case'}))}"><span><strong>${title}</strong><small>${sub||by}</small></span><span class="cut">${time}</span><span class="arrow" aria-hidden="true"></span></a></li>`;
}
function observed(s) {
  return s.scene==='stale' ? tag('Disconnected · last read 10:12','warn') : tag('Store read '+timestamp(s),'plain');
}
function commitments(s) {
  const archiveLabel = s.stage==='passed' ? (s.choice==='0'?'Coverage checked · release disposition with Mira':'Snapshot B published · A repair with Mira') :
    s.scene==='healthy' ? 'Mira owns the release · Nia checks the manifest' : issueStatus(s);
  return `<section class="block"><div class="block-head"><h2>Upcoming commitments</h2><span>Today · UTC</span></div>
    <div class="commit"><time>11:30</time><div><strong>Archive release</strong><p>${archiveLabel}</p></div></div>
    <div class="commit"><time>12:00</time><div><strong>Reporting export</strong><p>Sol owns the handoff to reporting.</p></div></div></section>`;
}
function desk(s) {
  const healthy=s.scene==='healthy', busy=s.scene==='busy', stale=s.scene==='stale';
  const n=healthy ? 0 : (busy?6:0)+(active(s)?1:0);
  const rows = [];
  const later = [];
  if (!healthy && active(s)) rows.push(issueRow(s,'archive',archive.question,'Mira','11:30','Mira · Segment 17 has conflicting evidence'));
  if (busy) otherIssues.forEach(([key,obj,q,by,time])=>{
    const isDeferred=deferred.has(scopeKey({...s,id:key}));
    const detail=isDeferred?'Deferred until 10:45 · '+by:obj+' · '+by;
    (isDeferred ? later : rows).push(issueRow(s,key,q,by,time,detail));
  });
  const list=s.view==='list';
  const title = stale?'Current demand is unknown':n===0?'No decisions need you':n===1?'One decision needs you':n+' decisions need you';
  const subtitle = stale?'Connection lost after the 10:12 read. The last known decision is available for inspection.':
    healthy?'All eight observed objectives have an owner. Mira and Nia are checking the archive before its release cut.':
    n===0?'Mira owns the next step. The archive case keeps your instruction and the evidence received since.':
    busy?'These are separate choices. The archive release has the earliest known cut.':
    'Mira needs a release decision. The latest restore report and the last independent check disagree.';
  const returning=s.scene==='returning' ? `<section class="block"><div class="block-head"><h2>Since your 09:30 visit</h2><span>3 material changes</span></div><ol class="digest"><li>Nia found segment 17 missing at 09:42.</li><li>Mira reported a restore at 10:06. No later checksum was attached.</li><li>At 10:10 Mira asked you to decide before the release cut.</li></ol></section>`:'';
  let preview=rows.slice(0,list ? rows.length : viewportLimit()).join('');
  return `<div class="pagehead"><span>${list?'Needs you / All decisions':'Plant / Operator overview'}</span>${observed(s)}</div>
    <section class="hero ${stale||n?'attention':'quiet'}"><div class="eyebrow">${stale?'Observation unavailable':'Human decisions'}</div>
    <h1>${title}</h1><p>${subtitle}</p><div class="subline">${stale?'Last complete census':'Observed scope'} · 48 sessions across 8 objectives</div></section>
    <div class="columns"><div>
    ${rows.length?`<section class="block"><div class="block-head"><h2>${list?'All human decisions':'Decision queue'}</h2><span>${list?rows.length:Math.min(rows.length,viewportLimit())} of ${n}</span></div><ul class="rows">${preview}</ul>
    ${!list&&(rows.length>viewportLimit()||later.length)?nav(route(s,{view:'list'}),'See all '+n+' decisions →','footlink'):''}</section>`:''}
    ${later.length && list ? `<section class="block"><div class="block-head"><h2>Deferred · still unresolved</h2><span>${later.length}</span></div><ul class="rows">${later.join('')}</ul></section>`:''}
    ${returning}
    ${!healthy && s.stage?`<section class="block"><div class="block-head"><h2>Follow-through</h2></div><ul class="rows">${issueRow(s,'archive',archive.question,'Mira','11:30',issueStatus(s))}</ul></section>`:''}
    ${healthy?`<section class="block"><div class="block-head"><h2>Work with an owner</h2><span>Next check</span></div><div class="objective"><p class="eyebrow">Archive operations</p><h3>${archive.objective}</h3><p>Mira retried a slow index scan at 09:58. Nia owns the next independent coverage check.</p><div class="subline">Manifest check scheduled · 10:30</div></div><a class="footlink" href="${href(route(s,{view:'objectives'}))}">Inspect all 8 objectives →</a></section>`:''}
    </div><aside>${commitments(s)}</aside></div>`;
}
function objectiveList(s) {
  const objectives = [[archive.objective,'Mira','Manifest check at 10:30'], ...otherIssues.map(r=>[r[1],r[3],'Work owned']),['Archive ingestion','Lena','Source inventory in progress']];
  return `${nav(route(s,{view:'desk'}),'← Overview','back')}<section class="block reading"><div class="eyebrow">Observed scope · 10:12 UTC</div><h1>Eight owned objectives</h1><p>Owners and next observations from the last successful read.</p>${facts(objectives.map(([name,owner,next])=>[name,owner+' · '+next]))}</section>`;
}
function source(s) {
  const attempt=Number(s.ref.match(/-r([0-9]+)$/)?.[1] || 1);
  const historyEntry=(earlier.get(s.scene)||[])[attempt-1];
  const state=historyEntry||s;
  const alt=state.choice==='1', failed=state.stage==='failed';
  const item=alt?'Snapshot B':'Candidate A';
  const receipts=[
    ['reply-48','10:14','Instruction','You · operator','Release direction recorded',option(Number(state.choice))[0]+'. Causally linked to ask-27 v1.'],
    ['receipt-49','10:15','Recipient receipt','Mira · archive station','Mira received the instruction','Receipt for reply-48. Scope and choice were retained. Execution has its own receipt.'],
    ['execution-31','10:18','Execution receipt','Archive release executor',alt?'Published snapshot B':'Applied release hold to A','The authorized executor recorded the scoped operation referencing reply-48 and the selected artifact.'],
    ['check-52','10:24','Independent check','Nia · verification station',failed?'Postcondition failed':'Postcondition verified', alt ? (failed?'Published B matched the approved snapshot, but the gap disclosure was missing.':'Published artifact identity matched verified snapshot B. Nia checked that the public release included the accepted gap disclosure.') : (failed?'Nia compared the 32-entry manifest with candidate A after the hold. Segment 17 is still absent.':'Nia compared all 32 manifest entries with the immutable candidate A after the hold. All checksums matched, including segment 17.')]
  ].map(([, ,kind,by,title,text],i)=>({id:recordIDs(s,attempt)[i],time:evidenceTimes(s,attempt)[i],kind,by,title,text:text.replaceAll('reply-48',recordIDs(s,attempt)[0]),scope:item,version:1}));
  const allowed=['recorded','received','executed','passed','failed'].indexOf(state.stage)+1;
  const available=attempt<=attemptNumber(s)?receipts.slice(0,allowed):[];
  const o=observations.concat(available).find(x=>x.id===s.ref);
  if(!o)return `${nav(route(s,{view:'case'}),'← Back to archive decision','back')}<h1>Source unavailable</h1><p>This fixture has no such receipt in this episode.</p>`;
  return `${nav(route(s,{view:'case'}),'← Back to archive decision','back')}<section class="block reading">
    <div class="eyebrow">Source record · version ${o.version}</div><h1>${o.title}</h1><p>${o.text}</p>
    ${facts([['Source',o.by],['Kind',o.kind],['Observed',o.time+' UTC'],['Scope',o.scope],['Reference',o.id+' v'+o.version]])}</section>`;
}
function evidence(s) {
  return `<section class="block" id="evidence"><div class="block-head"><h2>Evidence</h2><span>Candidate A · segment 17</span></div>
    <div class="comparison">${observations.slice(0,2).map(o=>`<article class="source"><div class="source-heading"><span>${o.kind}</span><time>${o.time}</time></div><h3>${nav(route(s,{view:'source',ref:o.id}),o.title)}</h3><p>${o.by} · ${o.id} v1</p></article>`).join('')}</div>
    <details><summary>23 linked observations from 3 stations</summary><p>These records explicitly reference the same candidate, segment and release question.</p><ol class="members">${members.map(m=>`<li><strong>${m.source}</strong> · ${m.text} <small>${m.id}</small></li>`).join('')}</ol></details></section>`;
}
function ordinaryCase(s){
  const entry=otherIssues.find(o=>o[0]===s.id);
  if(!entry) return '';
  const [,obj,q,by,time,reason]=entry;
  return `${backDesk(s)}<section class="hero attention"><div class="eyebrow">${obj}</div><h1>${q}</h1><p>${reason}</p></section><section class="block reading"><h2>Decision scope</h2>${facts([['Work owner',by],['Decision owner','You'],['Decision cutoff',time==='Unknown'?time:time+' UTC']])}<p>This decision stays with you while ${by} investigates. Deferring changes your reminder on this desk.</p>
    <div class="controls"><button id="defer">${deferred.has(scopeKey(s))?'Restore reminder':'Defer until 10:45 UTC'}</button>
    <button id="investigate" ${investigations.has(scopeKey(s))?'disabled':''}>${investigations.has(scopeKey(s))?'Investigation request recorded':'Ask '+by+' to investigate'}</button></div></section>`;
}
function trace(s) {
  const rank=['recorded','received','executed','passed'].indexOf(s.stage);
  const failed=s.stage==='failed';
  const descriptions=['Operator response durably stored · reply-48','Mira acknowledged instruction reply-48 · receipt-49',
    s.choice==='1'?'Authorized executor published snapshot B · release-31':'Authorized executor applied the hold to A · hold-31',
    s.choice==='1'?'Nia verified published snapshot B and its gap disclosure · check-52':'Nia verified candidate A includes segment 17 · check-52'];
  const labels=evidenceTimes(s);
  return `<section class="block"><div class="block-head"><h2>Instruction outcome</h2>${tag(issueStatus(s),failed?'warn':'plain')}</div>
    <p><strong>${option(Number(s.choice))[0]}</strong></p><ol class="trace">${stages.map((label,i)=>{
      const known=failed||rank>=i;
      return `<li class="${known?'known':''}"><strong>${i===3&&failed?'Check failed':label}</strong><span>${known?labels[i]:'Pending'}</span><p>${known?(failed&&i===3?(s.choice==='1'?'Published disclosure missing · check-52':'Segment 17 still absent from A · check-52'):descriptions[i]).replace(/ · (reply-48|receipt-49|hold-31|release-31|check-52)$/, ' · '+recordIDs(s)[i]):'Awaiting evidence'}</p>${known?nav(route(s,{view:'source',ref:recordIDs(s)[i]}),'Inspect '+['instruction','receipt','execution','check'][i],'trace-link'):''}</li>`;
    }).join('')}</ol></section>`;
}
function caseView(s){
  if(s.id!=='archive')return ordinaryCase(s);
  const stale=s.scene==='stale';
  const note=s.stage==='failed'?(s.choice==='1'?'Nia found the published gap disclosure missing from snapshot B. Mira needs a new disposition.':'Nia’s latest check still found segment 17 missing from A. Mira needs a new release disposition.'):
    s.stage==='passed'?(s.choice==='1'?'Nia verified snapshot B and the published gap disclosure. Mira still owns the repair of A.':'Nia verified segment 17 on A after the hold. Mira owns the next release step.') :
    s.stage?'Your instruction is recorded. Mira owns execution and Nia owns verification.':
    'Nia found segment 17 missing at 09:42. Mira reported restoring it at 10:06. No independent check confirms the restore. Shipping A could leave operations unsearchable. Mira needs your release authority before the cut.';
  const title=({recorded:'Release instruction recorded',received:'Mira received your instruction',executed:'Awaiting Nia’s independent check',passed:s.choice==='1'?'Snapshot B and its disclosure verified':'Candidate A coverage verified',failed:s.choice==='1'?'The published disclosure is missing':'Candidate A still lacks segment 17'})[s.stage] || archive.question;
  const summary=`${backDesk(s)}<section class="hero ${active(s)?'attention':s.stage==='passed'?'quiet':'following'}"><div class="eyebrow">${stale?'Last known decision':issueStatus(s)} · archive release</div><h1>${title}</h1><p>${note}</p>
  <div class="subline">${stale?'Disconnected · last read 10:12 UTC · ':''}Release cut 11:30 UTC · Work owner Mira · Decision owner You</div></section>`;
  let options='';
  if(active(s)) options=`<section class="block"><div class="block-head"><h2>Choose an instruction</h2></div><p>${archive.ask} Mira recommends a hold because no post-restore checksum exists. If you wait, the release cut can pass without an approved disposition.</p>${archive.options.map(([title,body],i)=>`<div class="choice"><span class="eyebrow">${i?'Alternative':'Recommended by Mira'}</span><h3>${title}</h3><p>${body}</p>${stale?'<button disabled>Reconnect to review</button>':second(route(s,{view:'preview',choice:String(i)}),'Review instruction'+(i===0?' to hold':' to publish'))}</div>`).join('')}</section>`;
  const next=({recorded:['received','Show recipient receipt'],received:['executed','Show execution receipt'],executed:['passed','Show passing check']})[s.stage];
  const previousEpisode=(earlier.get(s.scene)||[]).map((entry,i)=>
    `<details class="block"><summary>Earlier instruction and failed check</summary><p>${option(Number(entry.choice))[0]}. Nia’s ${evidenceTimes(s,i+1)[3]} check failed for that disposition. ${nav(route(s,{view:'source',ref:recordIDs(s,i+1)[3]}),'Inspect the earlier check')}</p></details>`).join('');
  const advance=next?`<div class="sim"><span>Simulate next evidence</span>${second(route(s,{stage:next[0]}),next[1])}${s.stage==='executed'?second(route(s,{stage:'failed'}),'Show failed check'):''}</div>`:'';
  return summary+`<div class="columns"><div>${s.stage?trace(s)+advance+previousEpisode:''}${evidence(s)}${options}</div><aside><section class="block"><div class="block-head"><h2>Affected objective</h2></div><h3>${archive.objective}</h3><p>${archive.consequence}</p>${facts([['Work owner','Mira · archive lead'],['Independent verifier','Nia'],['Last store read',timestamp(s)+' UTC'],['Source request',nav(route(s,{view:'source',ref:'ask-27'}),'Mira’s release request')]])}</section>${commitments(s)}</aside></div>`;
}
function preview(s) {
  const i=Number(s.choice);
  return `${nav(route(s,{view:'case'}),'← Back to decision','back')}<section class="block reading"><div class="eyebrow">Review instruction · simulated</div><h1>${option(i)[0]}</h1><p>${option(i)[1]}</p>
    ${facts([['From / to','You → Mira, archive lead'],['In reply to','Release request ask-27 v1'],['Scope',i?'Snapshot B · 08:00 verified copy with stated gap':'Candidate A · segment 17'],['Required evidence',i?'Receipt for published B and a check of its public gap disclosure':'Receipt for the hold and a new independent manifest for A'],['After sending','Mira receives your direction. Nia verifies the resulting state.']])}
    <p>Sending records your instruction. The release system and verifier provide the outcome separately.</p><button id="confirm" class="primary">Send instruction to Mira</button></section>`;
}
function render(){
  const s=locationState(); picker.value=s.scene;
  const previous=run.get(s.scene);
  if(previous && s.view==='preview' && previous.stage!=='failed') s.view='case';
  if(s.scene==='stale' && s.view==='preview')s.view='case';
  const inNeeds=['case','preview','source','list','status'].includes(s.view);
  for(const [id,view,current] of [['plantNav','desk',!inNeeds],['needsNav','list',inNeeds]]){
    const link=document.getElementById(id);link.href=href(route(s,{view,id:'archive'}));
    if(current)link.setAttribute('aria-current','page');else link.removeAttribute('aria-current');
  }
  const safeScene=s.scene==='healthy' && !['objectives','list'].includes(s.view) ? {...s,view:'desk'} : s;
  main.innerHTML=safeScene.view==='objectives'?objectiveList(s):safeScene.view==='source'?source(s):safeScene.view==='preview'?preview(s):safeScene.view==='case'||safeScene.view==='status'?caseView(s):desk(s);
  document.title=(main.querySelector('h1')?.textContent||'Overview')+' · Cairn';
  const restore=paths.get(bookmark(s));
  if(restore){
    const target=[...main.querySelectorAll('a')].find(a=>a.hash===restore.dest);
    target?.focus({preventScroll:true});window.scrollTo(0,restore.y);
  }else{ main.focus({preventScroll:true});window.scrollTo(0,0); }
  document.querySelector('#defer')?.addEventListener('click',()=>{
    const key=scopeKey(s);
    if(deferred.has(key))deferred.delete(key);else deferred.add(key);
    render();document.querySelector('#defer')?.focus();
  });
  document.querySelector('#investigate')?.addEventListener('click',()=>{
    investigations.add(scopeKey(s));render();announce.textContent='Scoped investigation request recorded. You retain the decision.';
  });
  document.querySelector('#confirm')?.addEventListener('click', e=>{
    e.currentTarget.disabled=true;
    if(s.scene==='stale')return;
    if(s.stage==='failed') earlier.set(s.scene,[...(earlier.get(s.scene)||[]),run.get(s.scene)||{choice:s.choice,stage:'failed'}]);
    run.set(s.scene,{stage:'recorded',choice:s.choice});
    location.replace(href(route(s,{view:'case',stage:'recorded'})));
    announce.textContent='Simulated instruction recorded. Awaiting recipient receipt.';
  });
}
main.addEventListener('click', e=>{
  const a=e.target.closest('a');
  if(a) {
    paths.set(bookmark(locationState()),{dest:a.hash,y:window.scrollY});
    const dest=new URLSearchParams(a.hash.slice(1));
    const scene=locationState();
    if(a.closest('.sim') && dest.has('stage')) run.set(scene.scene,{stage:dest.get('stage'),choice:scene.choice});
  }
});
picker.addEventListener('change',()=>{paths.clear();run.delete(picker.value);earlier.delete(picker.value);deferred.clear();investigations.clear();location.hash=href({scene:picker.value});});
addEventListener('keydown',e=>{
  const s=locationState();
  if(e.key==='Escape' && ['source','preview'].includes(s.view)){
    location.hash=href(route(s,{view:'case'}));
  }
});
addEventListener('hashchange',render);
render();
