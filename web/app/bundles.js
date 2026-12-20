// Catalog bundle export: one dialog for roles, LOOPs, rules, skills and MCP
// servers. The server builds the bundle (POST /api/bundles/export); this file
// only asks for the dependency option, downloads the JSON and lists secret
// locations when the server refuses with bundle_secret_detected.
const BUNDLE_FILE_SUFFIX='.loopforge-bundle.json';
function bundleTypeLabel(type){
  return ({agent:lfT('角色','Role'),workflow:'LOOP',rule:lfT('规则','Rule'),skill:lfT('技能','Skill'),mcp:'MCP'})[type]||type;
}
function bundleFileName(items,bundle){
  const root=(bundle?.manifest?.assets||[]).find(a=>a.root);
  const raw=String(items?.[0]?.name||root?.name||items?.[0]?.id||'loopforge').trim();
  const safe=raw.replace(/[^\p{L}\p{N}._-]+/gu,'-').replace(/^[-.]+|[-.]+$/g,'')||'loopforge';
  return safe+BUNDLE_FILE_SUFFIX;
}
// openBundleExportDialog(items) asks whether to include dependencies, then
// exports. items: [{type, id, name?}]. Resolves with the bundle or null.
async function openBundleExportDialog(items,opts={}){
  const list=(items||[]).filter(item=>item&&item.type&&item.id);
  if(!list.length)return null;
  const choice=await afOpenDialog(modal=>{
    $('#confirmTitle').textContent=lfT('导出资产包','Export bundle');
    const names=list.slice(0,3).map(item=>`${bundleTypeLabel(item.type)}「${item.name||item.id}」`).join('、')+(list.length>3?lfT(` 等 ${list.length} 项`,` and ${list.length-3} more`):'');
    $('#confirmMessage').textContent=lfT(`导出 ${names} 为 ${BUNDLE_FILE_SUFFIX} 文件。密钥不会导出，导入时需要重新配置。`,`Export ${names} as a ${BUNDLE_FILE_SUFFIX} file. Secrets are not exported; they must be configured again on import.`);
    $('#confirmMessage').setAttribute('data-i18n-data','');
    const ok=$('#confirmOkBtn');
    ok.textContent=lfT('导出','Export');
    ok.className='button primary';
    $('#confirmCancelBtn').textContent=lfT('取消','Cancel');
    setConfirmIcon('info','download');
    const fields=document.createElement('fieldset');
    fields.className='bundle-export-options';
    fields.innerHTML=`<label><input type="checkbox" name="bundleIncludeDependencies" checked> <span>${escapeHTML(lfT('包含依赖','Include dependencies'))}</span></label><small>${escapeHTML(lfT('LOOP 的子 LOOP、节点角色，以及角色引用的规则、技能和 MCP','Nested LOOPs, node roles, and the rules, skills and MCP servers they use'))}</small>`;
    modal.querySelector('.confirm-modal-footer').before(fields);
    const box=fields.querySelector('input');
    return {focus:box,value:accepted=>{
      fields.remove();
      return accepted?{includeDependencies:!!box.checked}:null;
    }};
  });
  if(!choice)return null;
  return exportBundle(list,choice.includeDependencies,opts);
}
async function exportBundle(items,includeDependencies,opts={}){
  const body={items:items.map(({type,id})=>({type,id})),includeDependencies:includeDependencies!==false};
  const projectId=opts.projectId??state?.projectFilter;
  if(projectId)body.projectId=projectId;
  try{
    const bundle=await api('/api/bundles/export',{method:'POST',body:JSON.stringify(body)});
    downloadBundleFile(bundle,bundleFileName(items,bundle));
    const count=(bundle.manifest?.assets||[]).length,secrets=(bundle.manifest?.secrets||[]).length;
    toast(secrets
      ?lfT(`已导出 ${count} 项资产，${secrets} 个密钥需在导入时重新配置`,`Exported ${count} assets; ${secrets} secrets must be configured again on import`)
      :lfT(`已导出 ${count} 项资产`,`Exported ${count} assets`),'ok');
    return bundle;
  }catch(err){
    if(err.code==='bundle_secret_detected')await showBundleSecretFindings(err.body?.findings||[]);
    else toast(err.message,'err');
    return null;
  }
}
function downloadBundleFile(bundle,name){
  const blob=new Blob([JSON.stringify(bundle,null,2)],{type:'application/json'});
  const a=document.createElement('a');
  a.href=URL.createObjectURL(blob);
  a.download=name;
  document.body.appendChild(a);
  a.click();
  a.remove();
  setTimeout(()=>URL.revokeObjectURL(a.href),0);
}
function bundleSecretFindingsHTML(findings){
  return `<ul class="bundle-secret-findings">${findings.map(f=>`<li><b>${escapeHTML(bundleTypeLabel(f.assetType))}</b> <code>${escapeHTML(f.assetId)}</code> · <code>${escapeHTML(f.field)}</code>${f.line?escapeHTML(lfT(` 第 ${f.line} 行`,` line ${f.line}`)):''}</li>`).join('')}</ul>`;
}
// The server never echoes the secret itself, only where it is.
function showBundleSecretFindings(findings){
  return afOpenDialog(modal=>{
    $('#confirmTitle').textContent=lfT('包含明文密钥，无法导出','Bundle contains literal secrets');
    $('#confirmMessage').textContent=lfT('以下位置包含疑似密钥。请改为 ${secret:NAME} 引用或删除后再导出。','These places look like literal secrets. Replace them with a ${secret:NAME} reference or remove them, then export again.');
    const ok=$('#confirmOkBtn');
    ok.textContent=lfT('知道了','OK');
    ok.className='button primary';
    $('#confirmCancelBtn').hidden=true;
    setConfirmIcon('danger','alert');
    const host=document.createElement('div');
    host.className='bundle-secret-list';
    host.setAttribute('data-i18n-data','');
    host.innerHTML=bundleSecretFindingsHTML(findings);
    modal.querySelector('.confirm-modal-footer').before(host);
    return {focus:ok,value:()=>{host.remove();return true}};
  });
}
function exportWorkflowBundle(id){
  const wf=(state.data?.workflows||[]).find(w=>w.id===id)||(state.workflow?.id===id?state.workflow:null);
  return openBundleExportDialog([{type:'workflow',id,name:wf?.name||id}]);
}
