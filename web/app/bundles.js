// Catalog bundle export: one dialog for roles, LOOPs, rules, skills, MCP
// servers and sandboxes. The server builds the bundle (POST /api/bundles/export); this file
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
  return ({agent:lfT('角色','Role','Vai trò'),workflow:'LOOP',rule:lfT('规则','Rule','Quy tắc'),skill:lfT('技能','Skill','Skill'),mcp:'MCP',sandbox:lfT('沙箱','Sandbox','Sandbox')})[type]||type;
}
// The platform default sandbox exists on every instance and never travels
// in a bundle (repo.DefaultSandboxProfileID).
const BUNDLE_DEFAULT_SANDBOX_ID='generic-docker';
function bundleIsDefaultSandbox(id){return String(id||'').trim().toLowerCase()===BUNDLE_DEFAULT_SANDBOX_ID}
// bundleExportLoopSandbox reports whether an exported LOOP has a fixed
// sandbox that "include sandbox" could bring along.
function bundleExportLoop(id){return (state.data?.workflows||[]).find(w=>w.id===id)||(state.workflow?.id===id?state.workflow:null)}
function bundleExportLoopHasSandbox(wf){
  const id=String(wf?.sandboxProfileId||'').trim();
  return !!(wf&&!wf.autoSelectSandbox&&id&&!bundleIsDefaultSandbox(id));
}
function bundleExportLoopSandbox(item){
  return item?.type==='workflow'&&bundleExportLoopHasSandbox(bundleExportLoop(item.id));
}
// bundleExportNestedLoopSandbox reports whether a LOOP nested (sop nodes,
// at any depth) in a selected LOOP has a fixed sandbox. With "include
// dependencies" the server exports nested LOOPs and, with "include
// sandbox", their sandboxes too (repo.collectBundleSources).
function bundleExportNestedLoopSandbox(list){
  const seen=new Set(),queue=[];
  const visit=wf=>{for(const n of wf?.nodes||[]){const id=String(n?.type==='sop'&&n.sopWorkflowId||'').trim();if(id&&!seen.has(id)){seen.add(id);queue.push(id)}}};
  for(const item of list)if(item?.type==='workflow'){seen.add(item.id);visit(bundleExportLoop(item.id))}
  while(queue.length){
    const wf=bundleExportLoop(queue.shift());
    if(bundleExportLoopHasSandbox(wf))return true;
    visit(wf);
  }
  return false;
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
    const sandboxOwn=list.some(bundleExportLoopSandbox),sandboxNested=bundleExportNestedLoopSandbox(list);
    fields.innerHTML=`<label><input type="checkbox" name="bundleIncludeDependencies" checked> <span>${escapeHTML(lfT('包含依赖','Include dependencies','Kèm phụ thuộc'))}</span></label><small>${escapeHTML(lfT('LOOP 的子 LOOP、节点角色，以及角色引用的规则、技能和 MCP','Nested LOOPs, node roles, and the rules, skills and MCP servers they use','LOOP con, vai trò của các bước, cùng quy tắc, skill và MCP mà vai trò dùng'))}</small>`
      +(sandboxOwn||sandboxNested?`<label><input type="checkbox" name="bundleIncludeSandbox"> <span>${escapeHTML(lfT('包含沙箱','Include sandbox','Kèm sandbox'))}</span></label><small>${escapeHTML(lfT('LOOP 固定使用的沙箱：Dockerfile 与构建文件，或环境变量（值不导出，导入时重新填写）','The fixed sandbox of the LOOP: its Dockerfile and build files, or its environment (values are not exported; enter them again on import)','Sandbox cố định của LOOP: Dockerfile và các tệp kèm theo, hoặc biến môi trường (giá trị không được xuất; nhập lại khi nhập gói)'))}${sandboxNested?' '+escapeHTML(lfT('子 LOOP 的沙箱需同时勾选「包含依赖」。','Sandboxes of nested LOOPs also need Include dependencies.','Sandbox của LOOP con cần chọn thêm Kèm phụ thuộc.')):''}</small>`:'');
    modal.querySelector('.confirm-modal-footer').before(fields);
    const box=fields.querySelector('input[name="bundleIncludeDependencies"]');
    const sandboxBox=fields.querySelector('input[name="bundleIncludeSandbox"]');
    return {focus:box,value:accepted=>{
      fields.remove();
      return accepted?{includeDependencies:!!box.checked,includeSandbox:!!sandboxBox?.checked}:null;
    }};
  });
  if(!choice)return null;
  return exportBundle(list,choice.includeDependencies,{...opts,includeSandbox:choice.includeSandbox});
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
  if(opts.includeSandbox)body.includeSandbox=true;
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
    case 'bundle_sandbox_too_large':return bundleSandboxLimitMessage(err.body?.sandboxLimit)||lfT('沙箱超过资产包大小限制，请缩小后再导出。','A sandbox is over the bundle size limits. Make it smaller, then export again.','Sandbox vượt giới hạn kích thước của gói. Hãy giảm kích thước rồi xuất lại.');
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
// Byte limits read as MiB/KiB; the sandbox limits are whole MiB.
function bundleSizeLabel(bytes){
  if(bytes>=1<<20&&bytes%(1<<20)===0)return `${bytes/(1<<20)} MiB`;
  if(bytes>=1<<10&&bytes%(1<<10)===0)return `${bytes/(1<<10)} KiB`;
  return lfT(`${bytes} 字节`,`${bytes} bytes`,`${bytes} byte`);
}
// A sandbox over a bundle size bound (bundle_sandbox_too_large): name the
// sandbox, the file and the limit, and say what fixes it.
function bundleSandboxLimitMessage(l){
  if(!l||!l.sandboxId)return '';
  const id=l.sandboxId,path=l.path||'',limit=bundleSizeLabel(l.limit||0),total=bundleSizeLabel(BUNDLE_SANDBOX_MAX_BYTES);
  switch(l.kind){
    case 'dockerfile':return lfT(`沙箱 ${id} 的 Dockerfile 超过 ${limit}。请缩小 Dockerfile 后再导出。`,`The Dockerfile of sandbox ${id} is larger than ${limit}. Make the Dockerfile smaller, then export again.`,`Dockerfile của sandbox ${id} lớn hơn ${limit}. Hãy giảm kích thước Dockerfile rồi xuất lại.`);
    case 'file':return lfT(`沙箱 ${id} 的构建文件 ${path} 超过 ${limit}（每个沙箱合计最多 ${total}）。请缩小该文件后再导出。`,`Build file ${path} of sandbox ${id} is larger than ${limit} (at most ${total} per sandbox). Make the file smaller, then export again.`,`Tệp kèm theo ${path} của sandbox ${id} lớn hơn ${limit} (tối đa ${total} cho mỗi sandbox). Hãy giảm kích thước tệp rồi xuất lại.`);
    case 'total':return lfT(`沙箱 ${id} 的 Dockerfile 和构建文件合计超过 ${limit}。请缩小或删除部分构建文件后再导出。`,`The Dockerfile and build files of sandbox ${id} are larger than ${limit} in total. Make files smaller or remove some, then export again.`,`Dockerfile và các tệp kèm theo của sandbox ${id} lớn hơn ${limit} tổng cộng. Hãy giảm kích thước hoặc bớt tệp rồi xuất lại.`);
    case 'fileCount':return lfT(`沙箱 ${id} 的构建文件超过 ${l.limit} 个。请删除部分文件后再导出。`,`Sandbox ${id} has more than ${l.limit} build files. Remove some, then export again.`,`Sandbox ${id} có hơn ${l.limit} tệp kèm theo. Hãy bớt tệp rồi xuất lại.`);
    case 'filePath':return lfT(`沙箱 ${id} 有构建文件路径超过 ${limit}。请缩短路径后再导出。`,`A build file path of sandbox ${id} is longer than ${limit}. Shorten it, then export again.`,`Một đường dẫn tệp kèm theo của sandbox ${id} dài hơn ${limit}. Hãy rút ngắn rồi xuất lại.`);
    case 'envName':return lfT(`沙箱 ${id} 有环境变量名超过 ${limit}。请缩短后再导出。`,`An environment variable name of sandbox ${id} is longer than ${limit}. Shorten it, then export again.`,`Một tên biến môi trường của sandbox ${id} dài hơn ${limit}. Hãy rút ngắn rồi xuất lại.`);
    case 'envValue':return lfT(`沙箱 ${id} 的环境变量 ${path} 超过 ${limit}。请缩短后再导出。`,`Environment variable ${path} of sandbox ${id} is larger than ${limit}. Shorten it, then export again.`,`Biến môi trường ${path} của sandbox ${id} lớn hơn ${limit}. Hãy rút ngắn rồi xuất lại.`);
    default:return lfT(`沙箱 ${id} 的环境变量合计超过 ${limit}。请删减后再导出。`,`The environment of sandbox ${id} is larger than ${limit} in total. Remove some variables, then export again.`,`Biến môi trường của sandbox ${id} lớn hơn ${limit} tổng cộng. Hãy bớt biến rồi xuất lại.`);
  }
}
// Mirrors domain.BundleSandboxMaxBytes (Dockerfile plus build files).
const BUNDLE_SANDBOX_MAX_BYTES=8<<20;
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
// A sandbox Dockerfile or build-context file: these do not resolve
// ${secret:NAME}, so the fix differs from other fields.
function bundleSandboxBuildField(f){
  return f.assetType==='sandbox'&&(f.field==='dockerfile.content'||String(f.field||'').startsWith('dockerfile.files.'));
}
// The finding location in words for sandbox build fields; the raw field path
// for the others.
function bundleSecretFieldHTML(f){
  if(f.assetType==='sandbox'&&f.field==='dockerfile.content')return escapeHTML('Dockerfile');
  if(bundleSandboxBuildField(f)){
    const path=f.field.slice('dockerfile.files.'.length);
    return `${escapeHTML(lfT('构建文件','Build file','Tệp kèm theo'))} <code>${escapeHTML(path)}</code>`;
  }
  return `<code>${escapeHTML(f.field)}</code>`;
}
function bundleSecretFindingsHTML(findings){
  return `<ul class="bundle-secret-findings">${findings.map(f=>`<li><b>${escapeHTML(bundleTypeLabel(f.assetType))}</b> <code>${escapeHTML(f.assetId)}</code> · ${bundleSecretFieldHTML(f)}${f.line?escapeHTML(lfT(` 第 ${f.line} 行`,` line ${f.line}`,` dòng ${f.line}`)):''}</li>`).join('')}</ul>`;
}
function bundleSecretFindingsAdvice(findings){
  const build=findings.some(bundleSandboxBuildField),other=findings.some(f=>!bundleSandboxBuildField(f));
  const general=lfT('以下位置包含疑似密钥。请改为 ${secret:NAME} 引用或删除后再导出。','These places look like literal secrets. Replace them with a ${secret:NAME} reference or remove them, then export again.','Các vị trí sau có vẻ chứa bí mật dạng văn bản. Hãy thay bằng tham chiếu ${secret:NAME} hoặc xóa đi, rồi xuất lại.');
  const sandbox=lfT('Dockerfile 和构建文件不会解析 ${secret:NAME}：请从中删除该值，改为通过沙箱环境变量或项目凭据传入，然后再导出。','Dockerfiles and build files do not resolve ${secret:NAME}: remove the value from the Dockerfile or build file and pass it through the sandbox environment or project credentials instead, then export again.','Dockerfile và tệp kèm theo không thay được ${secret:NAME}: hãy xóa giá trị khỏi Dockerfile hoặc tệp kèm theo và truyền qua biến môi trường của sandbox hoặc thông tin xác thực dự án, rồi xuất lại.');
  if(!build)return general;
  if(!other)return lfT('以下位置包含疑似密钥。','These places look like literal secrets.','Các vị trí sau có vẻ chứa bí mật dạng văn bản.')+' '+sandbox;
  return general+' '+sandbox;
}
// The server never echoes the secret itself, only where it is.
function showBundleSecretFindings(findings){
  return afOpenDialog(modal=>{
    $('#confirmTitle').textContent=lfT('包含明文密钥，无法导出','Bundle contains literal secrets','Gói chứa bí mật dạng văn bản, không thể xuất');
    $('#confirmMessage').textContent=bundleSecretFindingsAdvice(findings);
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

// ---------------------------------------------------------------------------
// Catalog bundle import wizard: file → target → preview and conflict
// decisions → secrets → confirm. The server classifies and remaps everything
// (POST /api/bundles/import/preview, POST /api/bundles/import); this wizard
// only keeps the choices, re-asks for a preview when they change and shows
// the answer. The file text is sent as `bundle` verbatim.
const BUNDLE_IMPORT_MAX_BYTES=64<<20; // domain.BundleMaxBytes
const BUNDLE_IMPORT_PREVIEW_DELAY=300;
const BUNDLE_IMPORT_STEPS=['file','target','preview','secrets','confirm'];
// Codes that mean the file itself cannot be used: the wizard goes back to
// the file step and shows the message under the picker.
const BUNDLE_IMPORT_FILE_ERRORS=new Set(['bundle_format_unsupported','bundle_checksum_mismatch','bundle_asset_checksum_mismatch','bundle_too_large','bundle_limit_exceeded','bundle_invalid_request']);
// bundle_invalid_request also covers the choices sent with the file (target,
// decisions, new IDs, secrets, the request body): those keep the file and are
// shown on the current step instead.
const BUNDLE_IMPORT_REQUEST_REASON=/^(target\.|decision |decisions and secrets |the (action|newId) of decision |secret ref |the value of secret |invalid request body)/;
function bundleImportIsFileError(err){
  if(err?.status===413)return true;
  if(!BUNDLE_IMPORT_FILE_ERRORS.has(err?.code))return false;
  return !(err.code==='bundle_invalid_request'&&BUNDLE_IMPORT_REQUEST_REASON.test(String(err.message||'')));
}
const BUNDLE_AUTO_SANDBOX='__auto__';
// The LOOPs use the sandbox that travels in the bundle (plan D4): nothing is
// sent for the target sandbox.
const BUNDLE_FROM_BUNDLE_SANDBOX='__bundle__';
let bundleImport=null;

function bundleImportKey(item){return `${item.type}/${item.id}`}
function bundleImportStepLabel(step){
  return ({file:lfT('选择文件','Choose file','Chọn tệp'),target:lfT('导入位置','Destination','Nơi nhập'),preview:lfT('预览','Preview','Xem trước'),secrets:lfT('密钥','Secrets','Bí mật'),confirm:lfT('确认','Confirm','Xác nhận')})[step];
}
// Status → Status Badge tone, label and glyph (design.md「资产包：导出 / 导入」).
function bundleImportStatus(status){
  const map={
    create:['success',lfT('新建','New','Tạo mới'),'plus'],
    overwrite:['warn',lfT('覆盖','Overwrite','Ghi đè'),'swap'],
    rename:['info',lfT('改 ID','Rename','Đổi ID'),'edit'],
    skip:['neutral',lfT('跳过','Skip','Bỏ qua'),'skip'],
    conflict:['warn',lfT('ID 已存在','ID exists','ID đã tồn tại'),'warning'],
    reserved:['warn',lfT('ID 被内置占用','Reserved ID','ID dành riêng'),'lock'],
    missing:['error',lfT('缺少依赖','Missing dependency','Thiếu phụ thuộc'),'alert'],
    forbidden:['error',lfT('无权限','No permission','Không có quyền'),'lock'],
    invalid:['error',lfT('无效','Invalid','Không hợp lệ'),'alert'],
  };
  return map[status]||['neutral',status||'—','circle'];
}
// Status lines are body-colour text; the tone is carried by the glyph only
// (amber or green text on white is below 4.5:1).
function bundleImportNoteGlyph(icon){
  return `<svg class="agent-icon harness-icon bundle-import-note-glyph" data-icon="${icon}" width="14" height="14" aria-hidden="true" focusable="false"></svg>`;
}
function bundleImportBadgeHTML(status){
  const [tone,label,glyph]=bundleImportStatus(status);
  return `<span class="hui-badge" data-size="sm" data-tone="${tone}" data-status="${escapeHTML(status||'')}"><span class="hui-badge-glyph"><svg class="agent-icon harness-icon" data-icon="${glyph}" width="12" height="12" aria-hidden="true" focusable="false"></svg></span><span class="hui-badge-label">${escapeHTML(label)}</span></span>`;
}
// Messages for import errors, in the page language; raw server text is only
// shown where the server names a field or asset (never for 5xx).
function bundleImportErrorMessage(err,{preview=false}={}){
  const msg=String(err?.message||'');
  if(err?.status===413&&err.code!=='bundle_limit_exceeded')return lfT('资产包超过 64 MiB 上限，无法导入。','The bundle exceeds the 64 MiB limit and cannot be imported.','Gói vượt quá giới hạn 64 MiB nên không thể nhập.');
  switch(err?.code){
    case 'bundle_format_unsupported':return lfT('这不是 LoopForge 资产包，或格式版本不受支持。请用当前版本的 LoopForge 重新导出。','This is not a LoopForge bundle, or its format version is not supported. Export it again with the current LoopForge version.','Tệp không phải gói LoopForge hoặc phiên bản định dạng không được hỗ trợ. Hãy xuất lại bằng phiên bản LoopForge hiện tại.');
    case 'bundle_checksum_mismatch':
    case 'bundle_asset_checksum_mismatch':return lfT('资产包校验和不匹配：文件在导出后被修改或已损坏。请重新导出原始资产包。','The bundle checksum does not match: the file was changed or damaged after export. Export the original bundle again.','Checksum của gói không khớp: tệp đã bị sửa hoặc hỏng sau khi xuất. Hãy xuất lại gói gốc.');
    case 'bundle_too_large':return lfT('资产包超过 64 MiB 上限，无法导入。','The bundle exceeds the 64 MiB limit and cannot be imported.','Gói vượt quá giới hạn 64 MiB nên không thể nhập.');
    case 'bundle_limit_exceeded':return lfT(`超出导入限制：${msg}`,`Over an import limit: ${msg}`,`Vượt giới hạn nhập: ${msg}`);
    case 'bundle_invalid_request':
      if(!bundleImportIsFileError(err))return lfT(`导入请求被拒绝：${msg}`,`The import request was rejected: ${msg}`,`Yêu cầu nhập bị từ chối: ${msg}`);
      return lfT(`资产包无效：${msg}`,`The bundle is not valid: ${msg}`,`Gói không hợp lệ: ${msg}`);
    case 'bundle_forbidden':return lfT('你没有目标项目的写权限。请选择其他项目。','You cannot write to the destination project. Choose another project.','Bạn không có quyền ghi vào dự án đích. Hãy chọn dự án khác.');
    case 'bundle_import_blocked':return lfT('还有未处理的冲突、缺少的依赖或无权限的资产，请在预览中处理后再导入。','Some assets still have unresolved conflicts, missing dependencies or no permission. Resolve them in the preview, then import.','Vẫn còn mục trùng chưa xử lý, phụ thuộc bị thiếu hoặc không có quyền. Hãy xử lý ở bước xem trước rồi nhập lại.');
    case 'bundle_import_invalid':return lfT(`有资产未通过保存校验，未写入任何资产：${msg}`,`An asset failed validation; nothing was imported: ${msg}`,`Một tài sản không qua kiểm tra khi lưu; chưa có gì được nhập: ${msg}`);
    case 'bundle_import_busy':return lfT('服务器正在处理其他导入，请稍后重试。','The server is busy with other imports. Try again in a moment.','Máy chủ đang bận xử lý lượt nhập khác. Hãy thử lại sau ít phút.');
    case 'bundle_conflict':return lfT(`资产包里有重复的资产：${msg}`,`The bundle has duplicate assets: ${msg}`,`Gói có tài sản bị trùng: ${msg}`);
    case 'bundle_import_failed':return bundleImportServerErrorMessage(preview);
    default:return err?.status>=500||!msg?bundleImportServerErrorMessage(preview):msg;
  }
}
function bundleImportServerErrorMessage(preview=false){
  if(preview)return lfT('服务器错误，无法检查资产包。请重试，或稍后再试。','Could not check the bundle because of a server error. Retry, or try again later.','Không kiểm tra được gói do lỗi máy chủ. Hãy thử lại ngay hoặc thử lại sau.');
  return lfT('服务器错误，无法导入资产包。请稍后重试或联系管理员。','Could not import the bundle because of a server error. Try again later or contact an administrator.','Không nhập được gói do lỗi máy chủ. Hãy thử lại sau hoặc báo quản trị viên.');
}
function bundleImportProjects(){
  return (state.data?.projects||[]).filter(p=>p?.id&&issueProjectWritable(p.id));
}
// bundleImportHasLoopSandbox: the file carries a sandbox that one of its
// LOOPs points at, so the LOOPs need no target sandbox.
function bundleImportLoopSandboxCounts(){
  const assets=bundleImport?.parsed?.assets||{},ids=new Set((Array.isArray(assets.sandboxes)?assets.sandboxes:[]).map(x=>x?.id).filter(Boolean));
  const loops=(Array.isArray(assets.workflows)?assets.workflows:[]).filter(Boolean);
  const bundled=loops.filter(w=>!w.autoSelectSandbox&&ids.has(w.sandboxProfileId)).length;
  return {bundled,other:loops.length-bundled};
}
function bundleImportHasLoopSandbox(){return bundleImportLoopSandboxCounts().bundled>0}
// bundleImportMixedLoopSandbox: some LOOPs bring their sandbox and others do
// not; with "use the sandbox in the bundle" the others need a fallback
// (target.keepBundledSandbox, plan D4).
function bundleImportMixedLoopSandbox(){const c=bundleImportLoopSandboxCounts();return c.bundled>0&&c.other>0}
function bundleImportDefaultSandbox(){return bundleImportHasLoopSandbox()?BUNDLE_FROM_BUNDLE_SANDBOX:BUNDLE_AUTO_SANDBOX}
function bundleImportSandboxes(projectId){
  return (state.data?.sandboxes||[]).filter(s=>s?.id&&(s.projectId===projectId||s.shared||!s.projectId));
}
// Shown on a list toolbar: hidden when the current project is read-only.
function bindBundleImportButton(button,defaultType,visible=true){
  if(!button)return;
  button.hidden=!visible||!issueProjectWritable(state.projectFilter);
  const label=lfT('导入资产包','Import bundle','Nhập gói');
  if(button.dataset.bundleImportLabel!==label){
    button.innerHTML=`<svg class="agent-icon harness-icon" data-icon="input" width="14" height="14" aria-hidden="true" focusable="false"></svg><span>${escapeHTML(label)}</span>`;
    button.dataset.bundleImportLabel=label;
    window.AgentFlowHarnessIcons?.hydrate?.(button);
  }
  button.onclick=()=>openBundleImportWizard({defaultType});
}

function openBundleImportWizard({defaultType}={}){
  const modal=$('#bundleImportModal'),form=$('#bundleImportForm');
  if(!modal||!form)return null;
  clearTimeout(bundleImport?.timer);
  const projects=bundleImportProjects();
  const projectId=projects.some(p=>p.id===state.projectFilter)?state.projectFilter:(projects[0]?.id||'');
  bundleImport={
    defaultType:defaultType||'',step:'file',text:'',parsed:null,fileName:'',fileError:'',
    target:{projectId,shared:false,mcpScope:defaultType==='mcp'&&state.mcpScope==='personal'?'personal':'project',sandbox:BUNDLE_AUTO_SANDBOX,sandboxFallback:BUNDLE_AUTO_SANDBOX},
    decisions:{},decidable:{},secrets:{},plan:null,error:null,loading:false,seq:0,timer:null,committing:false,result:null,
    opener:document.activeElement,
  };
  form.innerHTML=bundleImportShellHTML();
  bindBundleImportShell(form);
  bundleImport.focusStep=true;
  renderBundleImport();
  modal.classList.add('open');
  bundleImportSetBackgroundInert(true);
  return bundleImport;
}
// While the wizard is open the page behind it is inert, so Tab and screen
// readers stay in the dialog. Other modals (afConfirm), the toast stack and
// Harness panels mounted on <body> (Selector, date, tooltip) stay usable.
let bundleImportInerted=[];
function bundleImportSetBackgroundInert(on){
  bundleImportInerted.forEach(el=>{el.inert=false});
  bundleImportInerted=[];
  document.removeEventListener('focusin',bundleImportFocusGuard,true);
  if(!on)return;
  // The modal may sit inside the app shell: walk up from it to <body> and
  // make the siblings at each level inert, never an ancestor of the modal.
  const modal=$('#bundleImportModal');
  for(let node=modal;node&&node.parentElement&&node!==document.body;node=node.parentElement){
    for(const el of [...node.parentElement.children]){
      if(el===node||el.inert||/^(SCRIPT|STYLE|LINK|TEMPLATE)$/.test(el.tagName)||el.id==='toastContainer'||el.classList?.contains('modal')||/\bhui-/.test(String(el.className||'')))continue;
      el.inert=true;
      bundleImportInerted.push(el);
    }
  }
  document.addEventListener('focusin',bundleImportFocusGuard,true);
}
function bundleImportFocusGuard(event){
  const target=event.target;
  if(!bundleImport||!target?.closest||target.closest('#bundleImportModal,.modal.open,.hui-select-panel,.hui-date-panel,.hui-tooltip,#toastContainer'))return;
  bundleImportFocusStep();
}
// Focusable, visible controls inside root, in document order.
function bundleImportFocusables(root){
  return [...(root?.querySelectorAll('a[href],button,input,select,textarea,[tabindex]:not([tabindex="-1"])')||[])].filter(el=>!el.disabled&&!el.closest('[hidden]')&&el.tabIndex!==-1&&!el.classList?.contains('hui-upload-native')&&!el.classList?.contains('hui-select-native')&&el.getClientRects?.().length);
}
// Where keyboard focus goes when a step is shown or the focused control was
// replaced: the file picker, the Import / Close button on the last steps,
// else the first control of the pane, else Next, else the pane itself.
function bundleImportFocusStep(){
  const s=bundleImport,form=$('#bundleImportForm');if(!s||!form)return;
  const pane=form.querySelector(`[data-bundle-step="${s.step}"]`);
  const visible=el=>el&&!el.hidden&&!el.disabled;
  let target=null;
  if(s.step==='file')target=form.querySelector('.hui-upload-pick')||form.querySelector('#bundleImportFile');
  else if(s.step==='confirm'){const commit=form.querySelector('[data-bundle-import-commit]');target=visible(commit)?commit:null}
  else if(s.step==='done')target=form.querySelector('[data-bundle-import-cancel]');
  if(!target&&s.error)target=form.querySelector('[data-bundle-import-retry]');
  if(!target)target=bundleImportFocusables(pane)[0];
  if(!target){const next=form.querySelector('[data-bundle-import-next]');target=visible(next)?next:null}
  if(!target&&pane){pane.setAttribute('tabindex','-1');target=pane}
  target?.focus?.({preventScroll:false});
}
// Runs after a render (and after Harness Selector enhanced new selects):
// puts focus back on the decision the user just changed, or on the step's
// first control when the step changed or the focused control is gone.
function bundleImportRestoreFocus(){
  const s=bundleImport,form=$('#bundleImportForm');if(!s||!form)return;
  const key=s.focusKey;s.focusKey=null;
  const stepChanged=s.focusStep;s.focusStep=false;
  if(key){
    const sel=key.kind==='rename'?'[data-bundle-rename]':'[data-bundle-decision]';
    const el=[...form.querySelectorAll(sel)].find(x=>(key.kind==='rename'?x.dataset.bundleRename:x.dataset.bundleDecision)===key.key);
    if(el){
      el.focus();
      // A new rename suggestion: caret after it, ready to edit the suffix.
      if(key.kind==='rename'&&typeof el.setSelectionRange==='function'){const n=el.value.length;el.setSelectionRange(n,n)}
      return;
    }
  }
  // A re-render replaced the control that had focus: focus its new copy.
  const id=s.focusId;s.focusId='';
  const lost=!document.activeElement||document.activeElement===document.body||!document.activeElement.isConnected;
  if(!stepChanged&&id&&lost){
    const el=document.getElementById(id);
    if(el&&!el.closest('[hidden]')){el.focus();return}
  }
  const active=document.activeElement;
  if(stepChanged||!active||active===document.body||!active.isConnected||(!form.contains(active)&&!active.closest?.('.modal.open,.hui-select-panel,.hui-date-panel')))bundleImportFocusStep();
}
function bundleImportQueueFocus(){setTimeout(bundleImportRestoreFocus,0)}
function bundleImportShellHTML(){
  const steps=BUNDLE_IMPORT_STEPS.map((step,i)=>`<li data-bundle-step-tab="${step}"><i>${i+1}</i><span>${escapeHTML(bundleImportStepLabel(step))}</span></li>`).join('');
  const tx1=lfT('导入资产包','Import bundle','Nhập gói tài sản');
  const tx2=lfT('导入从 LoopForge 导出的 .loopforge-bundle.json 文件：角色、LOOP、规则、技能、MCP 和沙箱。','Import a .loopforge-bundle.json file exported from LoopForge: roles, LOOPs, rules, skills, MCP servers and sandboxes.','Nhập tệp .loopforge-bundle.json đã xuất từ LoopForge: vai trò, LOOP, quy tắc, skill, MCP và sandbox.');
  const tx3=lfT('关闭','Close','Đóng');
  const tx4=lfT('导入步骤','Import steps','Các bước nhập');
  const tx5=lfT('资产包文件','Bundle file','Tệp gói');
  const tx6=lfT('只读取本地文件，选择后不会立即写入。最大 64 MiB。','The file is read locally; nothing is written until you confirm. Up to 64 MiB.','Tệp được đọc tại máy; chưa ghi gì cho tới khi bạn xác nhận. Tối đa 64 MiB.');
  return `<header class="bundle-import-head"><div><h2 id="bundleImportTitle">${escapeHTML(tx1)}</h2><p>${escapeHTML(tx2)}</p></div><button type="button" class="hui-icon-btn" data-bundle-import-close aria-label="${escapeHTML(tx3)}"><svg class="agent-icon harness-icon" data-icon="close" width="16" height="16" aria-hidden="true" focusable="false"></svg></button></header>
<ol class="bundle-import-steps" aria-label="${escapeHTML(tx4)}">${steps}</ol>
<div class="bundle-import-body">
<section class="bundle-import-pane" data-bundle-step="file"><label class="bundle-import-label" for="bundleImportFile">${escapeHTML(tx5)} <span aria-hidden="true">*</span></label><p id="bundleImportFileHint" class="bundle-import-help">${escapeHTML(tx6)}</p><input id="bundleImportFile" type="file" accept=".json,application/json" aria-describedby="bundleImportFileHint bundleImportFileError"><p id="bundleImportFileError" class="bundle-import-field-error" role="alert" hidden></p><div id="bundleImportFileSummary" class="bundle-import-file-summary" data-i18n-data hidden></div></section>
<section class="bundle-import-pane" data-bundle-step="target"></section>
<section class="bundle-import-pane" data-bundle-step="preview"></section>
<section class="bundle-import-pane" data-bundle-step="secrets"></section>
<section class="bundle-import-pane" data-bundle-step="confirm"></section>
<section class="bundle-import-pane" data-bundle-step="done"></section>
</div>
<div class="bundle-import-alert" role="alert" hidden></div>
<footer class="bundle-import-foot"><span class="bundle-import-progress" aria-live="polite"></span><button type="button" class="button" data-bundle-import-cancel>${escapeHTML(lfT('取消','Cancel','Hủy'))}</button><button type="button" class="button" data-bundle-import-prev>${escapeHTML(lfT('上一步','Back','Quay lại'))}</button><button type="button" class="button primary" data-bundle-import-next>${escapeHTML(lfT('下一步','Next','Tiếp tục'))}</button><button type="submit" class="button primary" data-bundle-import-commit hidden>${escapeHTML(lfT('导入','Import','Nhập'))}</button></footer>`;
}
function bindBundleImportShell(form){
  form.onsubmit=event=>{event.preventDefault();bundleImportCommit()};
  form.querySelectorAll('[data-bundle-import-close],[data-bundle-import-cancel]').forEach(b=>b.onclick=()=>closeBundleImportWizard());
  form.querySelector('[data-bundle-import-prev]').onclick=()=>bundleImportGo(-1);
  form.querySelector('[data-bundle-import-next]').onclick=()=>bundleImportGo(1);
  const input=form.querySelector('#bundleImportFile');
  input.onchange=()=>bundleImportReadFile(input.files?.[0]);
  form.onkeydown=event=>bundleImportTrapFocus(event,form);
  form.onchange=event=>bundleImportFieldChange(event.target);
  form.oninput=event=>{if(!event.isComposing&&event.target.matches?.('[data-bundle-rename],[data-bundle-secret]'))bundleImportFieldChange(event.target)};
  // IME (e.g. Vietnamese Telex): no preview while a word is being composed;
  // the finished word is handled on compositionend.
  // Composition events have no on* properties in browsers, so they need
  // listeners; the named handlers are added once however often this runs.
  form.addEventListener('compositionstart',bundleImportCompositionStart);
  form.addEventListener('compositionend',bundleImportCompositionEnd);
}
function bundleImportCompositionStart(){if(bundleImport)bundleImport.composing=true}
function bundleImportCompositionEnd(event){if(!bundleImport)return;bundleImport.composing=false;if(event.target?.matches?.('[data-bundle-rename],[data-bundle-secret]'))bundleImportFieldChange(event.target)}
function bundleImportTrapFocus(event,form){
  if(event.key!=='Tab')return;
  const items=bundleImportFocusables(form);
  if(!items.length)return;
  const first=items[0],last=items[items.length-1],active=document.activeElement;
  if(!form.contains(active)){event.preventDefault();(event.shiftKey?last:first).focus();return}
  if(event.shiftKey&&active===first){event.preventDefault();last.focus()}
  else if(!event.shiftKey&&active===last){event.preventDefault();first.focus()}
}
function bundleImportBusy(){return !!(bundleImport&&(bundleImport.text&&!bundleImport.result))}
// Closing drops everything, typed secrets included; a loaded file asks first.
async function closeBundleImportWizard({force=false}={}){
  if(!bundleImport)return;
  if(bundleImport.committing)return;
  if(!force&&bundleImportBusy()&&!await afConfirm({title:lfT('放弃导入？','Discard import?','Bỏ lượt nhập?'),message:lfT('已选择的文件和填写的密钥不会保存。','The chosen file and typed secrets will not be kept.','Tệp đã chọn và bí mật đã nhập sẽ không được giữ lại.'),confirmText:lfT('放弃','Discard','Bỏ'),danger:true}))return;
  const opener=bundleImport.opener;
  clearTimeout(bundleImport.timer);
  bundleImport=null;
  bundleImportSetBackgroundInert(false);
  const modal=$('#bundleImportModal'),form=$('#bundleImportForm');
  modal?.classList.remove('open');
  if(form)form.innerHTML='';
  if(opener?.isConnected)opener.focus?.({preventScroll:true});
}

async function bundleImportReadFile(file){
  const s=bundleImport;if(!s||!file)return;
  // A preview still running or waiting is for the previous file.
  bundleImportCancelPreview(s);
  s.fileError='';s.text='';s.parsed=null;s.plan=null;s.error=null;s.decisions={};s.decidable={};s.secrets={};
  s.fileName=file.name||'';
  if(file.size>BUNDLE_IMPORT_MAX_BYTES){
    s.fileError=bundleImportErrorMessage({code:'bundle_too_large',status:413});
    s.focusStep=true;
    return renderBundleImport();
  }
  let text='';
  const readSeq=s.seq;
  try{text=typeof file.text==='function'?await file.text():await new Promise((resolve,reject)=>{const r=new FileReader();r.onload=()=>resolve(String(r.result||''));r.onerror=()=>reject(r.error);r.readAsText(file)})}
  catch{if(bundleImport!==s||readSeq!==s.seq)return;s.fileError=lfT('无法读取该文件。','The file could not be read.','Không đọc được tệp.');s.focusStep=true;return renderBundleImport()}
  // A file chosen after this one, or a closed wizard, wins.
  if(bundleImport!==s||readSeq!==s.seq)return;
  text=text.replace(/^\uFEFF/,'');
  let parsed=null;
  try{parsed=JSON.parse(text)}catch{}
  if(!parsed||typeof parsed!=='object'||Array.isArray(parsed)){
    s.fileError=lfT('文件不是有效的 JSON，请选择导出的 .loopforge-bundle.json 文件。','The file is not valid JSON. Choose an exported .loopforge-bundle.json file.','Tệp không phải JSON hợp lệ. Hãy chọn tệp .loopforge-bundle.json đã xuất.');
    s.focusStep=true;
    return renderBundleImport();
  }
  s.text=text;s.parsed=parsed;s.target.sandbox=bundleImportDefaultSandbox();s.target.sandboxFallback=BUNDLE_AUTO_SANDBOX;
  renderBundleImport();
}
function bundleImportTypes(){
  return new Set((bundleImport?.parsed?.manifest?.assets||[]).map(a=>a?.type).filter(Boolean));
}
function bundleImportRequestTarget(){
  const t=bundleImport.target,types=bundleImportTypes(),target={projectId:t.projectId};
  if(t.shared)target.shared=true;
  if(types.has('mcp'))target.mcpScope=t.mcpScope==='personal'?'personal':'project';
  if(types.has('workflow')){
    // Mixed bundle: the bundled LOOPs keep their sandbox, the fallback only
    // applies to the others.
    const fallback=t.sandbox===BUNDLE_FROM_BUNDLE_SANDBOX&&bundleImportMixedLoopSandbox();
    const choice=fallback?(t.sandboxFallback||BUNDLE_AUTO_SANDBOX):t.sandbox;
    if(fallback)target.keepBundledSandbox=true;
    if(choice===BUNDLE_AUTO_SANDBOX)target.autoSelectSandbox=true;
    else if(choice&&choice!==BUNDLE_FROM_BUNDLE_SANDBOX)target.sandboxProfileId=choice;
  }
  return target;
}
function bundleImportRequestDecisions(){
  const out={};
  for(const [key,d] of Object.entries(bundleImport.decisions)){
    if(!d?.action)continue;
    out[key]=d.action==='rename'?{action:'rename',newId:String(d.newId||'').trim()}:{action:d.action};
  }
  return out;
}
// Secrets left empty are not sent; the server then lists them as
// requirements to configure later.
function bundleImportRequestSecrets(){
  const out={};
  for(const [ref,value] of Object.entries(bundleImport.secrets))if(String(value||'')!=='')out[ref]=value;
  return out;
}
// `bundle` is the file text as read, not a re-serialized object.
function bundleImportRequestBody({secrets=false}={}){
  const rest={target:bundleImportRequestTarget()};
  const decisions=bundleImportRequestDecisions();
  if(Object.keys(decisions).length)rest.decisions=decisions;
  if(secrets){const values=bundleImportRequestSecrets();if(Object.keys(values).length)rest.secrets=values}
  const tail=JSON.stringify(rest).slice(1);
  return `{"bundle":${bundleImport.text},${tail}`;
}
// Drops the waiting preview and makes any answer still in flight stale.
function bundleImportCancelPreview(s){
  clearTimeout(s.timer);s.timer=null;
  s.seq++;
  s.loading=false;
}
function scheduleBundleImportPreview(delay=BUNDLE_IMPORT_PREVIEW_DELAY){
  const s=bundleImport;if(!s?.text)return;
  // The choices changed: an answer for the old ones must not land.
  bundleImportCancelPreview(s);
  s.loading=true;
  renderBundleImportProgress();
  s.timer=setTimeout(()=>bundleImportPreview(),delay);
}
async function bundleImportPreview(){
  const s=bundleImport;if(!s?.text)return null;
  clearTimeout(s.timer);
  const seq=++s.seq;
  s.loading=true;
  renderBundleImportProgress();
  try{
    const plan=await api('/api/bundles/import/preview',{method:'POST',body:bundleImportRequestBody(),silent:true});
    if(bundleImport!==s||seq!==s.seq)return null;
    s.loading=false;s.error=null;
    bundleImportApplyPlan(plan);
    renderBundleImport();
    return plan;
  }catch(err){
    if(bundleImport!==s||seq!==s.seq)return null;
    s.loading=false;
    if(bundleImportIsFileError(err)){
      s.fileError=bundleImportErrorMessage(err);s.text='';s.parsed=null;s.plan=null;s.step='file';s.error=null;s.focusStep=true;
    }else s.error=err;
    renderBundleImport();
    return null;
  }
}
function bundleImportApplyPlan(plan){
  const s=bundleImport;
  s.plan={items:plan?.items||[],secrets:plan?.secrets||[],requirements:plan?.requirements||[],warnings:plan?.warnings||[],ok:!!plan?.ok};
  // An item keeps its decision selector once it has been a conflict, even
  // after a decision changes its status (overwrite, rename, skip, forbidden).
  for(const item of s.plan.items){
    const key=bundleImportKey(item);
    if(item.status==='conflict')s.decidable[key]={reserved:!!s.decidable[key]?.reserved};
    if(item.status==='reserved')s.decidable[key]={reserved:true};
  }
}

function bundleImportVisibleSteps(){
  const s=bundleImport;
  // Secrets is skipped only once a preview said the bundle has none.
  return BUNDLE_IMPORT_STEPS.filter(step=>step!=='secrets'||!s.plan||s.plan.secrets.length);
}
function bundleImportCanLeave(step){
  const s=bundleImport;
  if(step==='file')return !!s.text;
  if(step==='target')return !!s.target.projectId&&!bundleImportTargetErrors().length&&!(s.error&&!s.plan);
  if(step==='preview')return !!s.plan?.ok&&!s.loading&&!s.error;
  return true;
}
function bundleImportTargetErrors(){
  const s=bundleImport,errors=[];
  if(!s.target.projectId)errors.push(lfT('请选择项目','Choose a project','Hãy chọn dự án'));
  return errors;
}
async function bundleImportGo(delta){
  const s=bundleImport;if(!s||s.committing)return;
  const steps=bundleImportVisibleSteps(),i=steps.indexOf(s.step);
  if(delta>0&&!bundleImportCanLeave(s.step)){renderBundleImport();return}
  const next=steps[Math.max(0,Math.min(steps.length-1,i+delta))];
  if(!next||next===s.step)return;
  s.step=next;
  s.focusStep=true;
  if(s.step==='target'&&!s.plan&&!s.loading)scheduleBundleImportPreview(0);
  renderBundleImport();
}
// Conflicts depend on the destination: decisions made for another project
// (overwrite, rename) are dropped so the new preview starts clean.
function bundleImportSetProject(projectId){
  const s=bundleImport;
  if(projectId!==s.target.projectId){s.decisions={};s.decidable={};s.focusKey=null;s.plan=null}
  s.target.projectId=projectId;s.target.sandbox=bundleImportDefaultSandbox();s.target.sandboxFallback=BUNDLE_AUTO_SANDBOX;
}
// MCP conflicts depend on the MCP scope too (project vs personal servers):
// switching scope drops the MCP decisions so overwrite/rename chosen for one
// scope is never sent for the other. Other asset types keep their choices.
function bundleImportSetMcpScope(scope){
  const s=bundleImport,next=scope==='personal'?'personal':'project';
  if(next!==(s.target.mcpScope==='personal'?'personal':'project')){
    for(const key of Object.keys(s.decisions))if(key.startsWith('mcp/'))delete s.decisions[key];
    for(const key of Object.keys(s.decidable))if(key.startsWith('mcp/'))delete s.decidable[key];
    if(s.focusKey?.key?.startsWith?.('mcp/'))s.focusKey=null;
  }
  s.target.mcpScope=next;
}
function bundleImportFieldChange(el){
  const s=bundleImport;if(!s||!el)return;
  if(el.id==='bundleImportFile')return;
  if(el.name==='bundleProject'){bundleImportSetProject(el.value);renderBundleImport();return scheduleBundleImportPreview()}
  if(el.name==='bundleShared'){s.target.shared=!!el.checked;return scheduleBundleImportPreview()}
  if(el.name==='bundleMcpScope'){bundleImportSetMcpScope(el.value);return scheduleBundleImportPreview()}
  if(el.name==='bundleSandbox'){
    const wasFallback=s.target.sandbox===BUNDLE_FROM_BUNDLE_SANDBOX;
    s.target.sandbox=el.value;
    // The fallback select is shown only with "use the sandbox in the bundle".
    if(wasFallback!==(el.value===BUNDLE_FROM_BUNDLE_SANDBOX)&&bundleImportMixedLoopSandbox())renderBundleImport();
    return scheduleBundleImportPreview();
  }
  if(el.name==='bundleSandboxFallback'){s.target.sandboxFallback=el.value;return scheduleBundleImportPreview()}
  if(el.dataset?.bundleDecision!=null){
    const key=el.dataset.bundleDecision,action=el.value,item=(s.plan?.items||[]).find(x=>bundleImportKey(x)===key);
    if(!action)delete s.decisions[key];
    else s.decisions[key]={action,newId:action==='rename'?(s.decisions[key]?.newId||`${item?.id||key.split('/').slice(1).join('/')}-copy`):undefined};
    // The Selector panel had focus; put it back on this row (the new-ID
    // input for a rename) instead of letting it fall to <body>.
    s.focusKey={kind:action==='rename'?'rename':'decision',key};
    renderBundleImport();
    return scheduleBundleImportPreview();
  }
  if(el.dataset?.bundleRename!=null){
    const key=el.dataset.bundleRename;
    if(s.decisions[key]?.action==='rename')s.decisions[key].newId=el.value;
    const err=el.parentElement?.querySelector('.bundle-import-field-error');
    const empty=!el.value.trim();
    el.setAttribute('aria-invalid',String(empty));
    if(err){err.hidden=!empty;err.textContent=empty?lfT('请输入新 ID','Enter a new ID','Hãy nhập ID mới'):''}
    // The stale "→ old-id" target no longer applies to an empty ID.
    const row=el.closest?.('tr');row?.querySelector('.bundle-import-target')?.toggleAttribute?.('hidden',empty);
    if(empty){bundleImportCancelPreview(s);s.plan&&(s.plan.ok=false);renderBundleImportProgress();return}
    return scheduleBundleImportPreview();
  }
  if(el.dataset?.bundleSecret!=null){
    s.secrets[el.dataset.bundleSecret]=el.value;
    const note=el.parentElement?.querySelector('.bundle-import-secret-note');
    if(note)note.hidden=el.value!=='';
  }
}

function renderBundleImport(){
  const s=bundleImport,form=$('#bundleImportForm');if(!s||!form)return;
  // Remember which control had focus (a Harness Selector trigger stands for
  // the <select> before it) so it can be focused again after the re-render.
  const active=document.activeElement;
  if(active&&form.contains(active)){
    const owner=active.id?active:(active.previousElementSibling?.tagName==='SELECT'?active.previousElementSibling:null);
    if(owner?.id)s.focusId=owner.id;
  }
  const steps=bundleImportVisibleSteps(),done=s.step==='done';
  form.querySelectorAll('[data-bundle-step]').forEach(pane=>{pane.hidden=pane.dataset.bundleStep!==s.step});
  const index=steps.indexOf(s.step);
  form.querySelectorAll('[data-bundle-step-tab]').forEach(tab=>{
    const step=tab.dataset.bundleStepTab,i=steps.indexOf(step);
    tab.classList.toggle('is-active',step===s.step);
    tab.classList.toggle('is-done',done||(i>=0&&i<index));
    tab.classList.toggle('is-skipped',i<0);
    // Numbers follow the steps actually shown, like the footer's "N of M".
    const num=tab.querySelector('i');if(num)num.textContent=i<0?'–':String(i+1);
    if(step===s.step)tab.setAttribute('aria-current','step');else tab.removeAttribute('aria-current');
  });
  form.querySelector('.bundle-import-steps').hidden=done;
  if(s.step==='file')renderBundleImportFile(form);
  if(s.step==='target')renderBundleImportTarget(form);
  if(s.step==='preview')renderBundleImportPreview(form);
  if(s.step==='secrets')renderBundleImportSecrets(form);
  if(s.step==='confirm')renderBundleImportConfirm(form);
  if(done)renderBundleImportDone(form);
  const prev=form.querySelector('[data-bundle-import-prev]'),next=form.querySelector('[data-bundle-import-next]'),commit=form.querySelector('[data-bundle-import-commit]'),cancel=form.querySelector('[data-bundle-import-cancel]');
  prev.hidden=index<=0||done;
  prev.disabled=s.committing;
  cancel.textContent=done?lfT('关闭','Close','Đóng'):lfT('取消','Cancel','Hủy');
  cancel.disabled=s.committing;
  next.hidden=s.step==='confirm'||done;
  commit.hidden=s.step!=='confirm';
  commit.disabled=s.committing||!s.plan?.ok||s.loading;
  commit.textContent=s.committing?lfT('正在导入…','Importing…','Đang nhập…'):lfT('导入','Import','Nhập');
  commit.setAttribute('aria-busy',String(!!s.committing));
  renderBundleImportProgress();
  window.AgentFlowHarnessIcons?.hydrate?.(form);
  bundleImportQueueFocus();
}
function renderBundleImportProgress(){
  const s=bundleImport,form=$('#bundleImportForm');if(!s||!form)return;
  const steps=bundleImportVisibleSteps(),i=steps.indexOf(s.step);
  const progress=form.querySelector('.bundle-import-progress');
  if(progress)progress.textContent=s.step==='done'?'':s.loading?lfT('正在检查…','Checking…','Đang kiểm tra…'):lfT(`第 ${i+1} 步，共 ${steps.length} 步`,`Step ${i+1} of ${steps.length}`,`Bước ${i+1}/${steps.length}`);
  const next=form.querySelector('[data-bundle-import-next]');
  if(next)next.disabled=!bundleImportCanLeave(s.step)||(s.step==='target'&&s.loading&&!s.plan);
  const commit=form.querySelector('[data-bundle-import-commit]');
  if(commit)commit.disabled=s.committing||!s.plan?.ok||s.loading;
  form.querySelector('[data-bundle-step="preview"]')?.setAttribute('aria-busy',String(!!s.loading));
  const alert=form.querySelector('.bundle-import-alert');
  if(alert){
    const show=!!s.error&&s.step!=='file'&&s.step!=='done';
    alert.hidden=!show;
    if(show){
      alert.innerHTML=`<svg class="agent-icon harness-icon" data-icon="alert" width="14" height="14" aria-hidden="true" focusable="false"></svg><span data-i18n-data>${escapeHTML(bundleImportErrorMessage(s.error,{preview:s.errorFrom!=='commit'}))}</span><button type="button" class="button small" data-bundle-import-retry>${escapeHTML(lfT('重试','Retry','Thử lại'))}</button>`;
      // Retry repeats what failed: the import on Confirm, else the preview.
      alert.querySelector('[data-bundle-import-retry]').onclick=()=>{
        const commit=s.step==='confirm'&&s.errorFrom==='commit';
        s.error=null;s.errorFrom='';s.focusStep=true;renderBundleImportProgress();
        if(commit)bundleImportCommit();else bundleImportPreview();
      };
    }
  }
}
function renderBundleImportFile(form){
  const s=bundleImport;
  const err=form.querySelector('#bundleImportFileError');
  err.hidden=!s.fileError;err.textContent=s.fileError?(s.fileName?`${s.fileName} — `:'')+s.fileError:'';
  const input=form.querySelector('#bundleImportFile');
  input?.setAttribute('aria-invalid',String(!!s.fileError));
  // A refused file is cleared so choosing it again (fixed) fires change.
  if(s.fileError&&input?.value)input.value='';
  const summary=form.querySelector('#bundleImportFileSummary');
  const assets=s.parsed?.manifest?.assets||[];
  summary.hidden=!s.text;
  if(s.text){
    const counts={};assets.forEach(a=>{counts[a.type]=(counts[a.type]||0)+1});
    const parts=Object.entries(counts).map(([type,n])=>`${bundleTypeLabel(type)} ${n}`).join(' · ');
    const tx7=lfT('未列出资产','No assets listed','Không liệt kê tài sản');
    summary.innerHTML=`<svg class="agent-icon harness-icon" data-icon="doc" width="14" height="14" aria-hidden="true" focusable="false"></svg><span>${escapeHTML(parts||tx7)}</span>`;
  }
}
function renderBundleImportTarget(form){
  const s=bundleImport,pane=form.querySelector('[data-bundle-step="target"]'),types=bundleImportTypes();
  const projects=bundleImportProjects();
  // The project list may arrive after the wizard opened: fall back to the
  // current (or first writable) project so the shown choice is the sent one.
  if(!projects.some(p=>p.id===s.target.projectId)){
    const fallback=projects.some(p=>p.id===state.projectFilter)?state.projectFilter:(projects[0]?.id||'');
    if(fallback!==s.target.projectId){bundleImportSetProject(fallback);if(fallback)scheduleBundleImportPreview(0)}
  }
  const projectOptions=projects.map(p=>`<option value="${escapeHTML(p.id)}" data-i18n-skip${p.id===s.target.projectId?' selected':''}>${escapeHTML(p.name||p.id)}</option>`).join('');
  const sandboxes=bundleImportSandboxes(s.target.projectId);
  const fromBundle=bundleImportHasLoopSandbox(),mixed=fromBundle&&bundleImportMixedLoopSandbox()&&s.target.sandbox===BUNDLE_FROM_BUNDLE_SANDBOX;
  const fallback=s.target.sandboxFallback||BUNDLE_AUTO_SANDBOX;
  const fallbackOptions=[`<option value="${BUNDLE_AUTO_SANDBOX}"${fallback===BUNDLE_AUTO_SANDBOX?' selected':''}>${escapeHTML(lfT('由 Agent 选择','Let Agent choose','Để Agent tự chọn'))}</option>`,...sandboxes.map(x=>`<option value="${escapeHTML(x.id)}" data-i18n-skip${x.id===fallback?' selected':''}>${escapeHTML(typeof sopSandboxLabel==='function'?sopSandboxLabel(x):(x.name||x.id))}</option>`)].join('');
  const txFallback=lfT('其他 LOOP 的沙箱','Sandbox for the other LOOPs','Sandbox cho các LOOP khác');
  const txFallbackHint=lfT('资产包中部分 LOOP 不带沙箱；这些 LOOP 使用这里选择的沙箱，带沙箱的 LOOP 仍使用资产包中的沙箱。','Some LOOPs in the bundle carry no sandbox; they use the one chosen here, while the others keep the sandbox in the bundle.','Một số LOOP trong gói không kèm sandbox; các LOOP đó dùng sandbox chọn ở đây, các LOOP còn lại vẫn dùng sandbox trong gói.');
  const sandboxOptions=[...(fromBundle?[`<option value="${BUNDLE_FROM_BUNDLE_SANDBOX}"${s.target.sandbox===BUNDLE_FROM_BUNDLE_SANDBOX?' selected':''}>${escapeHTML(lfT('使用资产包中的沙箱','Use the sandbox in the bundle','Dùng sandbox trong gói'))}</option>`]:[]),`<option value="${BUNDLE_AUTO_SANDBOX}"${s.target.sandbox===BUNDLE_AUTO_SANDBOX?' selected':''}>${escapeHTML(lfT('由 Agent 选择','Let Agent choose','Để Agent tự chọn'))}</option>`,...sandboxes.map(x=>`<option value="${escapeHTML(x.id)}" data-i18n-skip${x.id===s.target.sandbox?' selected':''}>${escapeHTML(typeof sopSandboxLabel==='function'?sopSandboxLabel(x):(x.name||x.id))}</option>`)].join('');
  const tx8=lfT('目标项目','Destination project','Dự án đích');
  const tx9=lfT('只列出你有写权限的项目。','Only projects you can write to are listed.','Chỉ liệt kê dự án bạn có quyền ghi.');
  const tx10=lfT('你没有可写入的项目。','You have no project you can write to.','Bạn không có dự án nào có quyền ghi.');
  const tx11=lfT('共享','Share','Chia sẻ');
  const tx12=lfT('导入的角色、LOOP、规则、技能和沙箱（含其环境变量）对其他项目可见。','Imported roles, LOOPs, rules, skills and sandboxes (with their environment values) are visible to other projects.','Vai trò, LOOP, quy tắc, skill và sandbox (kèm giá trị biến môi trường) được nhập sẽ hiển thị cho các dự án khác.');
  const tx13=lfT('MCP 范围','MCP scope','Phạm vi MCP');
  const tx14=lfT('本项目','This project','Dự án này');
  const tx15=lfT('个人（仅自己可见）','Personal (only you)','Cá nhân (chỉ mình bạn)');
  const tx16=lfT('LOOP 运行沙箱','LOOP sandbox','Sandbox chạy LOOP');
  const tx17=fromBundle
    ?lfT('资产包带有 LOOP 的沙箱，会一起导入到目标项目。选择其他沙箱时，导入的 LOOP 改用所选沙箱。','The bundle carries the LOOP sandbox; it is imported into the destination project too. Choose another sandbox to make the imported LOOPs use it instead.','Gói có kèm sandbox của LOOP; sandbox đó cũng được nhập vào dự án đích. Chọn sandbox khác nếu muốn LOOP được nhập dùng sandbox đó.')
    :lfT('资产包不含 LOOP 的沙箱，导入的 LOOP 使用这里选择的沙箱。','The bundle carries no sandbox for its LOOPs; imported LOOPs use the one chosen here.','Gói không kèm sandbox cho LOOP; LOOP được nhập dùng sandbox chọn ở đây.');
  pane.innerHTML=`<div class="bundle-import-field"><label class="bundle-import-label" for="bundleImportProject">${escapeHTML(tx8)} <span aria-hidden="true">*</span></label>${projects.length?`<select id="bundleImportProject" name="bundleProject" class="select" aria-describedby="bundleImportProjectHint">${projectOptions}</select><p id="bundleImportProjectHint" class="bundle-import-help">${escapeHTML(tx9)}</p>`:`<p class="bundle-import-field-error">${escapeHTML(tx10)}</p>`}</div>
<div class="bundle-import-field bundle-import-switch"><input id="bundleImportShared" name="bundleShared" type="checkbox" class="hui-switch" role="switch"${s.target.shared?' checked':''} aria-describedby="bundleImportSharedHint"><div><label for="bundleImportShared" class="bundle-import-label">${escapeHTML(tx11)}</label><p id="bundleImportSharedHint" class="bundle-import-help">${escapeHTML(tx12)}</p></div></div>
${types.has('mcp')?`<div class="bundle-import-field"><label class="bundle-import-label" for="bundleImportMcpScope">${escapeHTML(tx13)}</label><select id="bundleImportMcpScope" name="bundleMcpScope" class="select"><option value="project"${s.target.mcpScope!=='personal'?' selected':''}>${escapeHTML(tx14)}</option><option value="personal"${s.target.mcpScope==='personal'?' selected':''}>${escapeHTML(tx15)}</option></select></div>`:''}
${types.has('workflow')?`<div class="bundle-import-field"><label class="bundle-import-label" for="bundleImportSandbox">${escapeHTML(tx16)}</label><select id="bundleImportSandbox" name="bundleSandbox" class="select" aria-describedby="bundleImportSandboxHint">${sandboxOptions}</select><p id="bundleImportSandboxHint" class="bundle-import-help">${escapeHTML(tx17)}</p></div>${mixed?`<div class="bundle-import-field"><label class="bundle-import-label" for="bundleImportSandboxFallback">${escapeHTML(txFallback)}</label><select id="bundleImportSandboxFallback" name="bundleSandboxFallback" class="select" aria-describedby="bundleImportSandboxFallbackHint">${fallbackOptions}</select><p id="bundleImportSandboxFallbackHint" class="bundle-import-help">${escapeHTML(txFallbackHint)}</p></div>`:''}`:''}`;
}
function renderBundleImportPreview(form){
  const s=bundleImport,pane=form.querySelector('[data-bundle-step="preview"]');
  if(!s.plan){
    const tx18=lfT('正在检查…','Checking…','Đang kiểm tra…');
    pane.innerHTML=s.error?'':`<div class="bundle-import-skeleton" aria-hidden="true">${'<span></span>'.repeat(4)}</div><p class="sr-only">${escapeHTML(tx18)}</p>`;
    return;
  }
  const items=s.plan.items;
  const counts={};items.forEach(i=>{counts[i.status]=(counts[i.status]||0)+1});
  const undecided=(counts.conflict||0)+(counts.reserved||0),blocked=(counts.missing||0)+(counts.forbidden||0)+(counts.invalid||0);
  const tx19=lfT('可以导入。','Ready to import.','Có thể nhập.');
  const tx20=lfT(`${undecided} 项 ID 冲突需选择处理方式`,`${undecided} ID conflicts need a decision`,`${undecided} mục trùng ID cần chọn cách xử lý`);
  const tx21=lfT(`${blocked} 项无法导入（见原因）`,`${blocked} assets cannot be imported (see reasons)`,`${blocked} mục không nhập được (xem lý do)`);
  const tx22=lfT('暂时无法导入。','Cannot import yet.','Chưa thể nhập.');
  const summary=s.plan.ok
    ?`<p class="bundle-import-note is-ok">${bundleImportNoteGlyph('check')}<span>${escapeHTML(tx19)}</span></p>`
    :`<p class="bundle-import-note is-blocked" role="status">${bundleImportNoteGlyph('warning')}<span>${escapeHTML([undecided?tx20:'',blocked?tx21:''].filter(Boolean).join('；')||tx22)}</span></p>`;
  const rows=items.map(item=>{
    const key=bundleImportKey(item),dec=s.decidable[key],decision=s.decisions[key]||{};
    let control='';
    if(dec){
      const opts=[['',lfT('选择处理方式','Choose an action','Chọn cách xử lý')],['skip',lfT('跳过','Skip','Bỏ qua')],['rename',lfT('改 ID 导入','Import with new ID','Nhập với ID mới')],...(dec.reserved?[]:[['overwrite',lfT('覆盖现有','Overwrite existing','Ghi đè bản hiện có')]])];
      const label=lfT(`${item.id} 的处理方式`,`Action for ${item.id}`,`Cách xử lý ${item.id}`);
      control=`<select class="select" data-bundle-decision="${escapeHTML(key)}" aria-label="${escapeHTML(label)}" data-i18n-data-attrs="aria-label">${opts.map(([v,l])=>`<option value="${v}"${(decision.action||'')===v?' selected':''}>${escapeHTML(l)}</option>`).join('')}</select>`;
      if(decision.action==='rename'){
        const id=`bundleRename-${key.replace(/[^\w-]/g,'_')}`,empty=!String(decision.newId||'').trim();
        const tx23=lfT('新 ID','New ID','ID mới');
        const tx24=lfT('请输入新 ID','Enter a new ID','Hãy nhập ID mới');
        control+=`<div class="bundle-import-rename"><label class="sr-only" for="${id}">${escapeHTML(tx23)}</label><input id="${id}" class="input hui-input" data-bundle-rename="${escapeHTML(key)}" value="${escapeHTML(decision.newId||'')}" autocomplete="off" spellcheck="false" aria-describedby="${id}-err" aria-invalid="${empty}"><p id="${id}-err" class="bundle-import-field-error"${empty?'':' hidden'}>${empty?escapeHTML(tx24):''}</p></div>`;
      }
    }
    const reasons=(item.reasons||[]).length?`<ul class="bundle-import-reasons" data-i18n-data>${item.reasons.map(r=>`<li>${escapeHTML(r)}</li>`).join('')}</ul>`:'';
    const target=item.targetId&&item.targetId!==item.id?`<small class="bundle-import-target" data-i18n-data>→ ${escapeHTML(item.targetId)}</small>`:'';
    const sig=dec?`${dec.reserved?'r':'d'}:${decision.action||''}`:'';
    return `<tr data-bundle-item="${escapeHTML(key)}" data-bundle-control="${escapeHTML(sig)}" data-status="${escapeHTML(item.status)}"><td>${escapeHTML(bundleTypeLabel(item.type))}</td><td class="bundle-import-id" data-i18n-data><code>${escapeHTML(item.id)}</code>${target}</td><td class="bundle-import-name" data-i18n-data><span>${escapeHTML(item.name||'—')}</span></td><td>${bundleImportBadgeHTML(item.status)}${reasons}</td><td class="bundle-import-action">${control}</td></tr>`;
  }).join('');
  const warnings=(s.plan.warnings||[]).length?`<div class="bundle-import-warnings"><b>${escapeHTML(lfT('提示','Warnings','Cảnh báo'))}</b><ul data-i18n-data>${s.plan.warnings.map(w=>`<li>${escapeHTML(w)}</li>`).join('')}</ul></div>`:'';
  const tx25=lfT('类型','Type','Loại');
  const tx26=lfT('名称','Name','Tên');
  const tx27=lfT('状态','Status','Trạng thái');
  const tx28=lfT('处理','Action','Xử lý');
  const tx29=lfT('资产包里没有资产。','The bundle has no assets.','Gói không có tài sản.');
  const html=`${summary}<div class="bundle-import-table-wrap"><table class="bundle-import-table"><thead><tr><th scope="col">${escapeHTML(tx25)}</th><th scope="col">ID</th><th scope="col">${escapeHTML(tx26)}</th><th scope="col">${escapeHTML(tx27)}</th><th scope="col">${escapeHTML(tx28)}</th></tr></thead><tbody>${rows||`<tr><td colspan="5" class="bundle-import-empty">${escapeHTML(tx29)}</td></tr>`}</tbody></table></div>${warnings}`;
  if(!bundleImportPatchPreview(pane,html))pane.innerHTML=html;
}
// A preview answer while the user edits a decision must not rebuild the
// control they are using (the rename input would lose its caret and IME
// composition). Rows whose decision control is unchanged keep their action
// cell and only get the new type/ID/name/status cells; other rows, the
// status line and warnings are replaced. Returns false when the table is not
// there yet (first render), so the caller writes the whole pane.
function bundleImportPatchPreview(pane,html){
  const oldBody=pane.querySelector('.bundle-import-table tbody');
  if(!oldBody)return false;
  const tmp=document.createElement('div');
  tmp.innerHTML=html;
  const newBody=tmp.querySelector('.bundle-import-table tbody');
  if(!newBody)return false;
  const oldRows=new Map([...oldBody.children].filter(tr=>tr.dataset?.bundleItem!=null).map(tr=>[tr.dataset.bundleItem,tr]));
  const keep=[];
  [...newBody.children].forEach(tr=>{
    const old=oldRows.get(tr.dataset?.bundleItem);
    if(old&&old.dataset.bundleControl===tr.dataset.bundleControl){
      const oldCells=[...old.children],newCells=[...tr.children];
      newCells.forEach((td,c)=>{if(!td.classList.contains('bundle-import-action')&&oldCells[c]){oldCells[c].after(td);oldCells[c].remove()}});
      old.setAttribute('data-status',tr.getAttribute('data-status')||'');
      keep.push(old);oldRows.delete(old.dataset.bundleItem);
    }else keep.push(tr);
  });
  // Insert in order without moving a kept row that is already in place
  // (moving the focused row would blur it).
  oldRows.forEach(tr=>tr.remove());
  [...oldBody.children].forEach(tr=>{if(!keep.includes(tr))tr.remove()});
  keep.forEach((tr,i)=>{const at=oldBody.children[i];if(at!==tr){if(at)oldBody.insertBefore(tr,at);else oldBody.appendChild(tr)}});
  // Status line and warnings around the table.
  const wrap=pane.querySelector('.bundle-import-table-wrap');
  [...pane.children].forEach(el=>{if(el!==wrap)el.remove()});
  const newWrap=tmp.querySelector('.bundle-import-table-wrap');
  const parts=[...tmp.children],at=parts.indexOf(newWrap);
  parts.forEach((el,i)=>{if(i<at)pane.insertBefore(el,wrap);else if(i>at)pane.appendChild(el)});
  return true;
}
function renderBundleImportSecrets(form){
  const s=bundleImport,pane=form.querySelector('[data-bundle-step="secrets"]'),secrets=s.plan?.secrets||[];
  const later=lfT('留空：导入后需重新配置','Left empty: configure it again later','Để trống: cần cấu hình lại sau');
  const tx30=lfT('导出时不会带上密钥。在这里填写，或留空并在导入后配置。密钥只随本次导入发送，不会保存在浏览器里。','Secrets are never exported. Enter them here, or leave them empty and configure them after the import. They are only sent with this import and not kept in the browser.','Bí mật không bao giờ được xuất. Hãy nhập ở đây, hoặc để trống và cấu hình sau khi nhập. Chúng chỉ được gửi cùng lượt nhập này và không lưu trong trình duyệt.');
  pane.innerHTML=`<p class="bundle-import-help">${escapeHTML(tx30)}</p><ul class="bundle-import-secrets">${secrets.map((secret,i)=>{
    const id=`bundleSecret-${i}`,value=s.secrets[secret.ref]||'';
    return `<li><label class="bundle-import-label" for="${id}"><span>${escapeHTML(bundleTypeLabel(secret.assetType))}</span> <code data-i18n-data>${escapeHTML(secret.assetId)}</code> · <code data-i18n-data>${escapeHTML(secret.field)}</code> · <code data-i18n-data>${escapeHTML(secret.name)}</code></label>${secret.hint?`<p id="${id}-hint" class="bundle-import-help" data-i18n-data>${escapeHTML(secret.hint)}</p>`:''}<input id="${id}" class="input hui-input" type="password" data-bundle-secret="${escapeHTML(secret.ref)}" value="${escapeHTML(value)}" autocomplete="new-password" spellcheck="false" aria-describedby="${secret.hint?`${id}-hint `:''}${id}-note"><p id="${id}-note" class="bundle-import-help bundle-import-secret-note"${value?' hidden':''}>${escapeHTML(later)}</p></li>`;
  }).join('')}</ul>`;
}
function bundleImportCountsHTML(counts){
  return counts.filter(([,n])=>n).map(([status,n])=>`<li>${bundleImportBadgeHTML(status)}<b>${n}</b></li>`).join('');
}
function renderBundleImportConfirm(form){
  const s=bundleImport,pane=form.querySelector('[data-bundle-step="confirm"]'),items=s.plan?.items||[];
  const count=status=>items.filter(i=>i.status===status).length;
  const project=(state.data?.projects||[]).find(p=>p.id===s.target.projectId);
  const secrets=s.plan?.secrets||[],empty=secrets.filter(x=>!s.secrets[x.ref]).length;
  const tx31=lfT('文件','File','Tệp');
  const tx32=lfT('目标项目','Destination project','Dự án đích');
  const tx33=lfT('共享','Share','Chia sẻ');
  const tx34=lfT('是','Yes','Có');
  const tx35=lfT('否','No','Không');
  const tx36=lfT('密钥','Secrets','Bí mật');
  const tx37=lfT(`${secrets.length-empty} 个已填写，${empty} 个导入后需重新配置`,`${secrets.length-empty} entered, ${empty} to configure later`,`${secrets.length-empty} đã nhập, ${empty} cần cấu hình lại sau`);
  const tx38=lfT('全部已填写','All entered','Đã nhập tất cả');
  const tx39=lfT('覆盖会替换现有资产，旧内容保存在版本历史中。','Overwriting replaces existing assets; the old content is kept in the revision history.','Ghi đè sẽ thay thế tài sản hiện có; nội dung cũ được giữ trong lịch sử phiên bản.');
  // A sandbox overwrite keeps no revision (docs/catalog-bundles.md).
  const sandboxOverwrites=items.filter(i=>i.status==='overwrite'&&i.type==='sandbox').length;
  const txSandboxOverwrite=lfT('覆盖沙箱不会保留版本：现有的 Dockerfile、构建文件和环境变量会被替换且无法恢复，未重新填写的环境变量会丢失。','Overwriting a sandbox keeps no revision: its Dockerfile, build files and environment are replaced and cannot be restored, and environment values not entered again are lost.','Ghi đè sandbox không giữ phiên bản nào: Dockerfile, tệp kèm theo và biến môi trường hiện có bị thay thế và không khôi phục được; giá trị môi trường không nhập lại sẽ bị mất.');
  pane.innerHTML=`<dl class="bundle-import-summary"><dt>${escapeHTML(tx31)}</dt><dd data-i18n-data>${escapeHTML(s.fileName)}</dd><dt>${escapeHTML(tx32)}</dt><dd data-i18n-data>${escapeHTML(project?.name||s.target.projectId)}</dd><dt>${escapeHTML(tx33)}</dt><dd>${escapeHTML(s.target.shared?tx34:tx35)}</dd>${bundleImportConfirmTargetHTML()}${secrets.length?`<dt>${escapeHTML(tx36)}</dt><dd>${escapeHTML(empty?tx37:tx38)}</dd>`:''}</dl><ul class="bundle-import-counts">${bundleImportCountsHTML([['create',count('create')],['overwrite',count('overwrite')],['rename',count('rename')],['skip',count('skip')]])}</ul>${count('overwrite')>sandboxOverwrites?`<p class="bundle-import-note is-blocked">${bundleImportNoteGlyph('warning')}<span>${escapeHTML(tx39)}</span></p>`:''}${sandboxOverwrites?`<p class="bundle-import-note is-blocked" data-bundle-sandbox-overwrite>${bundleImportNoteGlyph('warning')}<span>${escapeHTML(txSandboxOverwrite)}</span></p>`:''}`;
}
// MCP scope and LOOP sandbox, only when the bundle has those types.
function bundleImportConfirmTargetHTML(){
  const s=bundleImport,types=bundleImportTypes();let html='';
  const tx42=lfT('MCP 范围','MCP scope','Phạm vi MCP');
  const tx43=lfT('个人（仅自己可见）','Personal (only you)','Cá nhân (chỉ mình bạn)');
  const tx44=lfT('本项目','This project','Dự án này');
  const tx45=lfT('由 Agent 选择','Let Agent choose','Để Agent tự chọn');
  const tx46=lfT('LOOP 运行沙箱','LOOP sandbox','Sandbox chạy LOOP');
  if(types.has('mcp'))html+=`<dt>${escapeHTML(tx42)}</dt><dd>${escapeHTML(s.target.mcpScope==='personal'?tx43:tx44)}</dd>`;
  if(types.has('workflow')){
    const sb=s.target.sandbox===BUNDLE_AUTO_SANDBOX?null:(state.data?.sandboxes||[]).find(x=>x.id===s.target.sandbox);
    const label=sb?(typeof sopSandboxLabel==='function'?sopSandboxLabel(sb):(sb.name||sb.id)):s.target.sandbox===BUNDLE_AUTO_SANDBOX?tx45
      :s.target.sandbox===BUNDLE_FROM_BUNDLE_SANDBOX?lfT('使用资产包中的沙箱','Use the sandbox in the bundle','Dùng sandbox trong gói'):s.target.sandbox;
    html+=`<dt>${escapeHTML(tx46)}</dt><dd${sb?' data-i18n-data':''}>${escapeHTML(label)}</dd>`;
    if(s.target.sandbox===BUNDLE_FROM_BUNDLE_SANDBOX&&bundleImportMixedLoopSandbox()){
      const fb=s.target.sandboxFallback||BUNDLE_AUTO_SANDBOX,fsb=fb===BUNDLE_AUTO_SANDBOX?null:(state.data?.sandboxes||[]).find(x=>x.id===fb);
      const flabel=fsb?(typeof sopSandboxLabel==='function'?sopSandboxLabel(fsb):(fsb.name||fsb.id)):fb===BUNDLE_AUTO_SANDBOX?tx45:fb;
      html+=`<dt>${escapeHTML(lfT('其他 LOOP 的沙箱','Sandbox for the other LOOPs','Sandbox cho các LOOP khác'))}</dt><dd${fsb?' data-i18n-data':''}>${escapeHTML(flabel)}</dd>`;
    }
  }
  return html;
}
function bundleImportRequirementLink(req){
  if(req.kind==='mcpCredential'||(req.assetType==='mcp'&&req.kind==='secret'))return {view:'mcp',label:lfT('打开 MCP','Open MCP','Mở MCP')};
  if(req.assetType==='sandbox')return {view:'sandboxes',label:lfT('打开沙箱','Open sandbox','Mở sandbox')};
  if(req.kind==='projectCredential'||req.kind==='credentialEnv')return {view:'projectCredentials',label:lfT('打开凭据管理','Open credentials','Mở quản lý thông tin xác thực')};
  return null;
}
function bundleImportRequirementKind(kind){
  return ({sandbox:lfT('沙箱','Sandbox','Sandbox'),executor:lfT('执行器','Executor','Executor'),projectCredential:lfT('项目凭据','Project credential','Thông tin xác thực dự án'),credentialEnv:lfT('凭据环境变量','Credential variable','Biến thông tin xác thực'),mcpCredential:lfT('MCP 凭据','MCP credential','Thông tin xác thực MCP'),approvers:lfT('审批人','Approvers','Người duyệt'),knowledge:lfT('知识库','Knowledge base','Kho tri thức'),notifications:lfT('通知','Notifications','Thông báo'),secret:lfT('密钥','Secret','Bí mật')})[kind]||kind;
}
function renderBundleImportDone(form){
  const s=bundleImport,pane=form.querySelector('[data-bundle-step="done"]'),r=s.result||{};
  const reqs=r.requirements||[];
  const tx40=lfT('已导入','Imported','Đã nhập');
  const tx41=lfT('以下事项需要在目标项目中配置后，导入的资产才能正常运行：','Configure these in the destination project before the imported assets can run:','Hãy cấu hình các mục sau trong dự án đích để tài sản đã nhập chạy được:');
  pane.innerHTML=`<div class="bundle-import-done-head"><span class="hui-badge" data-tone="success"><span class="hui-badge-glyph"><svg class="agent-icon harness-icon" data-icon="check" width="12" height="12" aria-hidden="true" focusable="false"></svg></span><span class="hui-badge-label">${escapeHTML(tx40)}</span></span><b>${escapeHTML(bundleImportResultSummary(r))}</b></div><p class="bundle-import-help">${escapeHTML(tx41)}</p><ul class="bundle-import-requirements">${reqs.map(req=>{const link=bundleImportRequirementLink(req);return `<li><span class="hui-badge" data-size="sm" data-tone="warn"><span class="hui-badge-label">${escapeHTML(bundleImportRequirementKind(req.kind))}</span></span><span class="bundle-import-req-text" data-i18n-data><b>${escapeHTML(bundleTypeLabel(req.assetType))} <code>${escapeHTML(req.assetId)}</code></b>${req.detail?` · ${escapeHTML(req.detail)}`:''}</span>${link?bundleImportRequirementLinkHTML(link,req,r):''}</li>`}).join('')}</ul>`;
  const projectId=s.target.projectId;
  pane.querySelectorAll('[data-bundle-import-link]').forEach(a=>a.onclick=event=>{
    if(event.metaKey||event.ctrlKey||event.shiftKey||typeof switchView!=='function')return;
    event.preventDefault();
    closeBundleImportWizard({force:true});
    // A sandbox opens in the destination project, which may not be the
    // current one, at the ID it was written under (renamed or not).
    if(a.dataset.bundleImportLink==='sandboxes'&&typeof openProjectSandbox==='function'){
      openProjectSandbox(projectId,a.dataset.bundleImportId||'');
      return;
    }
    switchView(a.dataset.bundleImportLink);
  });
}
// The ID an imported asset was written under (a rename changes it).
function bundleImportResultTargetID(r,type,id){
  const item=[...(r.created||[]),...(r.overwritten||[])].find(x=>x.type===type&&x.id===id);
  return item?.targetId||id;
}
function bundleImportRequirementLinkHTML(link,req,r){
  if(link.view==='sandboxes'){
    const id=bundleImportResultTargetID(r,'sandbox',req.assetId);
    return `<a class="button small" href="#/sandboxes/${encodeURIComponent(id)}" data-bundle-import-link="sandboxes" data-bundle-import-id="${escapeHTML(id)}">${escapeHTML(link.label)}</a>`;
  }
  return `<a class="button small" href="#/${link.view}" data-bundle-import-link="${link.view}">${escapeHTML(link.label)}</a>`;
}
function bundleImportResultSummary(r){
  const c=(r.created||[]).length,o=(r.overwritten||[]).length,k=(r.skipped||[]).length;
  return lfT(`导入完成：新建 ${c} 项，覆盖 ${o} 项，跳过 ${k} 项`,`Import done: ${c} created, ${o} overwritten, ${k} skipped`,`Đã nhập: tạo ${c}, ghi đè ${o}, bỏ qua ${k}`);
}
async function bundleImportCommit(){
  const s=bundleImport;if(!s||s.committing||s.step!=='confirm'||!s.plan?.ok||s.loading)return null;
  clearTimeout(s.timer);
  s.committing=true;s.error=null;
  renderBundleImport();
  try{
    const result=await api('/api/bundles/import',{method:'POST',body:bundleImportRequestBody({secrets:true})});
    if(bundleImport!==s)return result;
    s.committing=false;s.result=result;s.secrets={};
    toast(bundleImportResultSummary(result),'ok',BUNDLE_ERROR_TOAST_MS);
    refreshAfterBundleImport(result);
    if((result.requirements||[]).length){s.step='done';s.focusStep=true;renderBundleImport()}
    else closeBundleImportWizard({force:true});
    return result;
  }catch(err){
    if(bundleImport!==s)return null;
    s.committing=false;
    if(err.code==='bundle_import_blocked'&&err.body?.plan){
      bundleImportApplyPlan(err.body.plan);
      s.step='preview';s.focusStep=true;
      toast(bundleImportErrorMessage(err),'err',BUNDLE_ERROR_TOAST_MS);
    }else if(bundleImportIsFileError(err)){
      s.fileError=bundleImportErrorMessage(err);s.text='';s.parsed=null;s.plan=null;s.step='file';s.focusStep=true;
    }else{s.error=err;s.errorFrom='commit'}
    renderBundleImport();
    return null;
  }
}
// Lists are loaded for every project and filtered on the page, so refreshing
// the written types is enough whichever project was the destination.
async function refreshAfterBundleImport(result){
  const types=new Set([...(result.created||[]),...(result.overwritten||[])].map(x=>x.type));
  const loads=[
    ['agent','/api/agents','agents',()=>typeof renderAgents==='function'&&renderAgents()],
    ['workflow','/api/workflows','workflows',()=>typeof renderSOPCatalog==='function'&&renderSOPCatalog()],
    ['rule','/api/rules','rules',()=>typeof renderAssets==='function'&&renderAssets()],
    ['skill','/api/skills','skills',()=>typeof renderAssets==='function'&&renderAssets()],
    ['mcp','/api/mcp-servers','mcpServers',()=>typeof renderMCPManagement==='function'&&renderMCPManagement()],
    ['sandbox','/api/sandboxes','sandboxes',()=>typeof renderAssets==='function'&&renderAssets()],
  ].filter(([type])=>types.has(type));
  await Promise.all(loads.map(async([,url,key,render])=>{
    try{state.data[key]=await api(url,{silent:true});render()}catch{}
  }));
}
