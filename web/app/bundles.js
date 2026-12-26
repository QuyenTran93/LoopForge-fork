// Catalog bundle export: one dialog for roles, LOOPs, rules, skills and MCP
// servers. The server builds the bundle (POST /api/bundles/export); this file
// only asks for the dependency option, downloads the JSON and lists secret
// locations when the server refuses with bundle_secret_detected.
const BUNDLE_FILE_SUFFIX='.loopforge-bundle.json';
// Matches bundleExportMaxItems in internal/httpapi/bundles.go: the server
// rejects larger requests, so bulk exports (e.g. every rule in the list) are
// stopped here with a clear message instead of a generic 400.
const BUNDLE_EXPORT_MAX_ITEMS=200;
// Error toasts carry asset names or a server reason; same duration as the
// long server-reason toasts in assets.js.
const BUNDLE_ERROR_TOAST_MS=8000;
function bundleTypeLabel(type){
  return ({agent:lfT('角色','Role','Vai trò'),workflow:'LOOP',rule:lfT('规则','Rule','Quy tắc'),skill:lfT('技能','Skill','Skill'),mcp:'MCP'})[type]||type;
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
  if(list.length>BUNDLE_EXPORT_MAX_ITEMS){
    toast(lfT(`一次最多导出 ${BUNDLE_EXPORT_MAX_ITEMS} 项资产，当前选择了 ${list.length} 项。请先搜索筛选后再导出。`,`At most ${BUNDLE_EXPORT_MAX_ITEMS} assets can be exported at once; ${list.length} are selected. Filter the list first, then export.`,`Mỗi lần chỉ xuất tối đa ${BUNDLE_EXPORT_MAX_ITEMS} tài sản; đang chọn ${list.length}. Hãy lọc danh sách trước rồi xuất.`),'err',BUNDLE_ERROR_TOAST_MS);
    return null;
  }
  const choice=await afOpenDialog(modal=>{
    $('#confirmTitle').textContent=lfT('导出资产包','Export bundle','Xuất gói tài sản');
    const head=list.slice(0,3);
    const names=lfT(head.map(item=>`${bundleTypeLabel(item.type)}「${item.name||item.id}」`).join('、'),head.map(item=>`${bundleTypeLabel(item.type)} "${item.name||item.id}"`).join(', '),head.map(item=>`${bundleTypeLabel(item.type)} “${item.name||item.id}”`).join(', '))+(list.length>3?lfT(` 等 ${list.length} 项`,` and ${list.length-3} more`,` và ${list.length-3} mục khác`):'');
    $('#confirmMessage').textContent=lfT(`导出 ${names} 为 ${BUNDLE_FILE_SUFFIX} 文件。密钥不会导出，导入时需要重新配置。`,`Export ${names} as a ${BUNDLE_FILE_SUFFIX} file. Secrets are not exported; they must be configured again on import.`,`Xuất ${names} thành tệp ${BUNDLE_FILE_SUFFIX}. Bí mật không được xuất; khi nhập cần cấu hình lại.`);
    $('#confirmMessage').setAttribute('data-i18n-data','');
    const ok=$('#confirmOkBtn');
    ok.textContent=lfT('导出','Export','Xuất');
    ok.className='button primary';
    $('#confirmCancelBtn').textContent=lfT('取消','Cancel','Hủy');
    setConfirmIcon('info','download');
    const fields=document.createElement('fieldset');
    fields.className='bundle-export-options';
    fields.innerHTML=`<label><input type="checkbox" name="bundleIncludeDependencies" checked> <span>${escapeHTML(lfT('包含依赖','Include dependencies','Kèm phụ thuộc'))}</span></label><small>${escapeHTML(lfT('LOOP 的子 LOOP、节点角色，以及角色引用的规则、技能和 MCP','Nested LOOPs, node roles, and the rules, skills and MCP servers they use','LOOP con, vai trò của các bước, cùng quy tắc, skill và MCP mà vai trò dùng'))}</small>`;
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
// One export at a time: a large bundle can take a while, so a persistent
// "exporting" toast shows progress and a second click does not start another.
let bundleExportInFlight=false;
async function exportBundle(items,includeDependencies,opts={}){
  if(bundleExportInFlight){
    toast(lfT('正在导出资产包，请稍候','A bundle export is already running','Đang xuất gói, vui lòng đợi'),'info');
    return null;
  }
  const body={items:items.map(({type,id})=>({type,id})),includeDependencies:includeDependencies!==false};
  const projectId=opts.projectId??state?.projectFilter;
  if(projectId)body.projectId=projectId;
  bundleExportInFlight=true;
  const busy=toast(lfT('正在导出资产包…','Exporting bundle…','Đang xuất gói…'),'info',0);
  try{
    const bundle=await api('/api/bundles/export',{method:'POST',body:JSON.stringify(body)});
    downloadBundleFile(bundle,bundleFileName(items,bundle));
    const count=(bundle.manifest?.assets||[]).length,secrets=(bundle.manifest?.secrets||[]).length;
    if(typeof busy==='function')busy();
    toast(secrets
      ?lfT(`已导出 ${count} 项资产，${secrets} 个密钥需在导入时重新配置`,`Exported ${count} assets; ${secrets} secrets must be configured again on import`,`Đã xuất ${count} tài sản; ${secrets} bí mật cần cấu hình lại khi nhập`)
      :lfT(`已导出 ${count} 项资产`,`Exported ${count} assets`,`Đã xuất ${count} tài sản`),'ok');
    return bundle;
  }catch(err){
    if(typeof busy==='function')busy();
    if(err.code==='bundle_secret_detected')await showBundleSecretFindings(err.body?.findings||[]);
    // Error reasons name assets or fields and can be long; keep them up long
    // enough to read, like other server-reason toasts (assets.js).
    else toast(bundleExportErrorMessage(err),'err',BUNDLE_ERROR_TOAST_MS);
    return null;
  }finally{
    bundleExportInFlight=false;
  }
}
// Server messages are English; known bundle codes get a message in the page
// language, naming the assets the server listed.
function bundleExportErrorMessage(err){
  const refs=(err.body?.items||[]).map(ref=>`${bundleTypeLabel(ref.type)} ${ref.id}`).join(', ');
  switch(err.code){
    case 'bundle_forbidden':return refs
      ?lfT(`没有读取权限：${refs}`,`No read access to: ${refs}`,`Không có quyền đọc: ${refs}`)
      :lfT('没有读取权限','No read access','Không có quyền đọc');
    // Exporting without dependencies only helps when every denied MCP is a
    // dependency; a selected MCP carries its program files either way.
    case 'bundle_mcp_files_forbidden':return (err.body?.selectedItems||[]).length
      ?lfT(`MCP 程序文件需要编辑权限：${refs}。只有能编辑该 MCP 的成员才能导出其程序文件，请让有写权限的项目成员导出`,`MCP program files need edit access: ${refs}. Only a member who can edit this MCP can export its program files; ask a project writer.`,`Tệp chương trình MCP cần quyền sửa: ${refs}. Chỉ thành viên sửa được MCP này mới xuất được tệp chương trình của nó; hãy nhờ thành viên có quyền ghi.`)
      :lfT(`MCP 程序文件需要编辑权限：${refs}。可不含依赖导出，或请项目成员导出`,`MCP program files need edit access: ${refs}. Export without dependencies or ask a project writer.`,`Tệp chương trình MCP cần quyền sửa: ${refs}. Hãy xuất không kèm phụ thuộc hoặc nhờ thành viên có quyền ghi.`);
    case 'bundle_item_not_found':return refs
      ?lfT(`资产不存在：${refs}`,`Asset not found: ${refs}`,`Không tìm thấy tài sản: ${refs}`)
      :lfT('资产不存在','Asset not found','Không tìm thấy tài sản');
    case 'bundle_conflict':return lfT(`不同定义使用了同一资产 ID：${refs}，请分开导出`,`Different definitions share one bundle ID: ${refs}. Export them separately.`,`Các định nghĩa khác nhau dùng chung một ID trong gói: ${refs}. Hãy xuất riêng.`);
    case 'bundle_too_large':return lfT('资产包超过 64 MiB 上限','The bundle exceeds the 64 MiB limit','Gói vượt quá giới hạn 64 MiB');
    // A field or count bound of an import; the server message names it.
    case 'bundle_limit_exceeded':return lfT(`超出导入限制：${err.message||''}`,`Over an import limit: ${err.message||''}`,`Vượt giới hạn nhập: ${err.message||''}`);
    // The bundle would fail an import check; the server message names why.
    case 'bundle_not_importable':return lfT(`资产包无法导入，请先修正资产：${err.message||''}`,`The bundle could not be imported; fix the asset first: ${err.message||''}`,`Gói sẽ không nhập được; hãy sửa tài sản trước: ${err.message||''}`);
    // The server only logs the storage error; never show raw 5xx text
    // (it can carry SQL or table names) and say what to do next.
    case 'bundle_export_failed':return bundleExportServerErrorMessage();
    default:return err.status>=500
      ?bundleExportServerErrorMessage()
      :err.message||lfT('导出失败','Export failed','Xuất thất bại');
  }
}
function bundleExportServerErrorMessage(){
  return lfT('服务器错误，无法导出资产包。请稍后重试或联系管理员。','Could not export the bundle because of a server error. Try again later or contact an administrator.','Không xuất được gói do lỗi máy chủ. Hãy thử lại sau hoặc báo quản trị viên.');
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
  return `<ul class="bundle-secret-findings">${findings.map(f=>`<li><b>${escapeHTML(bundleTypeLabel(f.assetType))}</b> <code>${escapeHTML(f.assetId)}</code> · <code>${escapeHTML(f.field)}</code>${f.line?escapeHTML(lfT(` 第 ${f.line} 行`,` line ${f.line}`,` dòng ${f.line}`)):''}</li>`).join('')}</ul>`;
}
// The server never echoes the secret itself, only where it is.
function showBundleSecretFindings(findings){
  return afOpenDialog(modal=>{
    $('#confirmTitle').textContent=lfT('包含明文密钥，无法导出','Bundle contains literal secrets','Gói chứa bí mật dạng văn bản, không thể xuất');
    $('#confirmMessage').textContent=lfT('以下位置包含疑似密钥。请改为 ${secret:NAME} 引用或删除后再导出。','These places look like literal secrets. Replace them with a ${secret:NAME} reference or remove them, then export again.','Các vị trí sau có vẻ chứa bí mật dạng văn bản. Hãy thay bằng tham chiếu ${secret:NAME} hoặc xóa đi, rồi xuất lại.');
    const ok=$('#confirmOkBtn');
    ok.textContent=lfT('知道了','OK','Đã hiểu');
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
