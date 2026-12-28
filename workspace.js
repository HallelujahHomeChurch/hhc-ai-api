// Same-origin extension of the authenticated WebUI shell. No chat transcript,
// browser storage, provider key or business bearer is exposed by this module.
(() => {
  "use strict";
  const { session: tab, admin, files, nas, worker } = document.currentScript.dataset;
  if (!tab || window.top !== window.self) return;
  const session = new AbortController();
  let expired = false,
    busy = false;
  const names = new Map(),
    chosen = new Set();
  const host = document.createElement("div");
  document.body.append(host);
  const root = host.attachShadow({ mode: "closed" });
  root.innerHTML = `<style>

*{box-sizing:border-box}dialog{margin:0;background:#f7f8f7;color:#1e3335;font:16px/1.6 system-ui,sans-serif}
header,main{max-width:840px;margin:auto;padding:1rem}header,.row,.tools{display:flex;align-items:center;gap:.6rem}
header{justify-content:space-between;border-bottom:1px solid #dde4df}a{color:#17665d}h1{font-size:1.6rem;margin-bottom:.25rem}p{margin:.25rem 0 1rem}small,.hint{color:#516667;font-size:.9rem}
button,select,textarea{font:inherit;border:1px solid #c5d3d0;background:white;color:inherit;padding:.48rem .75rem;border-radius:12px;min-height:44px}
textarea{display:block;width:100%;resize:vertical;border:none;padding:.5rem}button{cursor:pointer}button:hover{background:#edf5f2}button:disabled{opacity:.5;cursor:default}
button.primary{background:#146457;color:white;font-weight:600}fieldset{min-width:0;margin:0;padding:0;border:0}
.row{padding:.55rem 0;border-bottom:1px solid #dde4df;font-size:.92rem}.row label{flex:1;overflow-wrap:anywhere}.row input{width:18px;height:18px;vertical-align:middle}
.tools{flex-wrap:wrap}.tools select{max-width:100%}.tools .primary{margin-left:auto}
.compose{border:1px solid #cad7d2;background:white;border-radius:18px;padding:.65rem;margin-top:1.2rem}
#files:empty{display:none}#drop{border:1px dashed #99b7ae;border-radius:16px;padding:.8rem;text-align:center}
#drop.over{background:#d7ebe2}#drop small{display:block;margin-top:.45rem}
@media(max-width:500px){.row button,.tools>*{font-size:.9rem;padding:.42rem}.row{gap:.3rem}h1{font-size:1.35rem}}

:host{color-scheme:light}
dialog{border:0;border-radius:18px;margin:auto;padding:0;width:min(660px,96vw);max-height:90dvh;overflow:auto}
dialog::backdrop{background:rgba(16,30,35,.53)}
header{padding:.65rem 1rem}h1{margin:0;font-size:1.2rem}
#preview{white-space:pre-wrap;overflow-wrap:anywhere}
#launcher,#actions{position:fixed;z-index:10000;right:12px;top:35%;color:#204e4a;background:white;border:1px solid #becdc8;border-radius:16px;box-shadow:0 2px 9px #0001;font:14px system-ui}
#actions{padding:6px;right:70px;display:grid;gap:6px;width:min(220px,80vw);max-height:60dvh;overflow:auto}
#actions[hidden]{display:none}
#launcher{writing-mode:vertical-rl;letter-spacing:2px;padding:12px 6px}
#policyPanel{max-height:90dvh;overflow:auto}
#policyPanel label{display:block;font-weight:600;margin-top:.7rem}
#policyPanel textarea,#policyPanel select{font:inherit;font-weight:400;display:block;width:100%;color:inherit;border:1px solid #becfc9;border-radius:10px;margin:.35rem 0;padding:.6rem}
#policyPanel summary{cursor:pointer;padding:.7rem 0}
#policyPanel pre{font:inherit;white-space:pre-wrap;overflow-wrap:anywhere;background:#edf5f2;padding:.6rem}
#policyPanel .tools{margin-top:.5rem}
#policyMsg{margin-top:.5rem;overflow-wrap:anywhere}
#exit{color:#843d30}
@media(max-width:520px){#launcher{right:0}#actions{right:46px}}
#libraryPanel label{display:block;margin-top:.65rem;font-weight:600}
#libraryPanel input,#libraryPanel textarea,#libraryPanel select{font:inherit;width:100%;padding:.55rem;border:1px solid #becfc9;border-radius:.6rem;background:white;color:inherit}
#libraryPanel .tools{display:flex;flex-wrap:wrap;margin:1rem 0}
#libraryPanel [hidden]{display:none}
#retireSkill,#memoryClear,#mcpDisable{color:#97372a}
#mcpPanel select,#mcpAdminPanel select{display:block;width:100%;margin:.25rem 0 .7rem}
#mcpPanel,#mcpAdminPanel{overflow-wrap:anywhere}
#mcpAdminState{background:#edf5f2;border-radius:10px;padding:.6rem}
#mcpAdminStatus:not(:empty),#mcpLink{margin:.65rem 0}
#linkOAuth{display:inline-block;padding:.6rem}
#mcpPanel [hidden],#mcpAdminPanel [hidden]{display:none}
#personalMCPPanel{overflow-wrap:anywhere}
#personalMCPPanel [hidden]{display:none}
#personalMCPPanel label{display:block;margin-top:.65rem;font-weight:600}
#personalMCPPanel input,#personalMCPPanel select,#personalMCPPanel textarea{font:inherit;width:100%;padding:.55rem;border:1px solid #becfc9;border-radius:.6rem;background:white;color:inherit}
#personalMCPPanel pre{font:inherit;white-space:pre-wrap;overflow-wrap:anywhere;unicode-bidi:plaintext;background:white;padding:.6rem}
#personalMCPOAuthInfo,#personalMCPServiceState{white-space:pre-wrap;unicode-bidi:plaintext}
#personalMCPPanel summary{cursor:pointer;margin:.7rem 0}
#personalMCPPanel .tools{margin-top:.65rem}
#personalMCPRemove{color:#97372a}
#memoryPanel textarea{margin:.35rem 0;border:1px solid #becfc9;border-radius:10px}
#memoryPanel .tools,#memoryMsg:not(:empty){margin-top:.8rem}
#memoryLearned{overflow-wrap:anywhere}
#ezraQuestion{border:1px solid #becfc9;margin:.35rem 0 .7rem}
#ezraStatus:not(:empty){white-space:pre-wrap;overflow-wrap:anywhere;unicode-bidi:plaintext;margin:.8rem 0;padding:.7rem;border-left:3px solid #146457;background:white}
#usageBody,#splitPanel{overflow-wrap:anywhere}
#splitSource{display:block;width:100%;font:inherit;border:1px solid #becfc9;border-radius:10px;margin:.35rem 0 .8rem;padding:.6rem}
#splitMsg{margin:.7rem 0}
#usagePanel table{width:100%;border-collapse:collapse;font-size:.88rem;font-variant-numeric:tabular-nums}
#usagePanel caption{text-align:left;font-size:1.03rem;font-weight:650;margin:1.2rem 0 .35rem}
#usagePanel :is(th,td){text-align:right;padding:.45rem .2rem;border-bottom:1px solid #d8e3df;overflow-wrap:anywhere}
#usagePanel th:first-child{text-align:left;max-width:12rem}
#usagePanel .warning{color:#943814}
.usageBars{display:grid;gap:.65rem;grid-template-columns:repeat(auto-fit,minmax(160px,1fr));margin:.8rem 0}
.usageBars section{background:#e8f2ef;border-radius:.65rem;padding:.75rem;font-size:.86rem;overflow-wrap:anywhere}
.usageBars progress{width:100%;accent-color:#146457}
@media(max-width:480px){#usagePanel table{font-size:.78rem;table-layout:fixed}#usagePanel th:nth-child(2){width:13%}#usagePanel th:first-child{width:32%}}
</style>
<button id="launcher" aria-expanded="false" aria-controls="actions">同工工具</button>
<nav id="actions" hidden aria-label="同工工具">
<small>聊天使用教會共用 OpenAI API，供應商額度用完時改用 Azure 同款模型。</small>
<button id="ezra">Ezra 幫手 · /ezra</button>
<button id="mcp" hidden>唯讀工具 · /mcp</button>
<button id="connections" hidden>我的連結</button>
<button id="personalMCP" hidden>我的 MCP</button>
<button id="mcpAdmin" hidden>MCP 管理</button>
<button id="library">共用 Skills</button>
<button id="skills">我的 Skills</button>
<button id="memory">我的記憶</button>
<button id="documents">私人文件</button>
<button id="nasChat" hidden>NAS 搜尋與問答 · /nas</button>
<button id="nas" hidden>NAS 文件</button>
<button id="split" hidden>主日影音分檔</button>
<button id="usage" hidden>AI 用量</button>
<button id="policy" hidden>AI 全域設定</button>
<button id="agent">後台操作</button><button id="exit">登出 AI</button></nav>
<dialog aria-label="私人文件"><header><strong>HHC</strong><button id="close">關閉</button></header>
<main>
<h1>私人文件</h1>
<p class="hint">上傳檔案或直接輸入製作指示。產出會另存新版，原檔保持不變。</p>
<fieldset id="controls">
<div id="drop"><button type="button" id="pick">＋ 上傳檔案</button><input id="input" type="file" hidden multiple accept=".txt,.md,.csv,.docx,.xlsx,.pptx,.pdf,.jpg,.jpeg,.png">
<small>可拖放 Word、Excel、PowerPoint、文字版 PDF、TXT、Markdown、CSV、JPG 或 PNG</small>
<small>每檔 8 MiB，最多保留 16 份，24 小時後無法讀取。每次可選 4 份，含 1 張圖片。</small></div>
<div id="files"></div>
<div class="compose">
<textarea rows="3" id="question" maxlength="3000" aria-label="處理指示" placeholder="例如，比較這兩份文件，整理差異並做成簡報"></textarea>
<div class="tools">
<select id="format" aria-label="輸出格式"><option value="">預覽結果</option><option value="docx">Word 文件</option><option value="xlsx">Excel 表格</option><option value="chart">Excel 長條圖</option><option value="pptx">PowerPoint 簡報</option><option value="txt">純文字</option></select>

<button class="primary" id="send">開始處理</button></div></div>
</fieldset>
<div role="status" id="status"></div>
<article id="preview" aria-live="polite"></article>
<p class="hint">只會將本次指示和所選內容送交 AI。請勿提供未授權資料。文件不會發布到網站。</p>
</main></dialog>
<dialog id="memoryPanel" aria-labelledby="memoryTitle">
<header><h1 id="memoryTitle">我的記憶</h1><button id="memoryClose">關閉</button></header>
<main><fieldset id="memoryForm" disabled>
<div class="row"><label><input id="memoryEnabled" type="checkbox" autocomplete="off"> 在一般對話使用並學習我的偏好</label></div>
<p class="hint">預設關閉。開啟後，偏好會送給模型。連續兩次明確要求同一種語言、篇幅或格式，才會記住這項偏好。臨時對話不讀取也不更新記憶。</p>
<p id="memoryLearned"></p>
<label for="memoryText">其他偏好 · MEMORY.md</label>
<textarea id="memoryText" rows="4" autocomplete="off" spellcheck="false" aria-describedby="memorySize memoryHint" placeholder="例如，先列出結論，再說明原因。"></textarea>
<small id="memorySize"></small>
<p class="hint" id="memoryHint">請勿填入個資、密碼或其他秘密。取消勾選並儲存會停用記憶，保留原有偏好。</p>
</fieldset>
<div class="tools"><button id="memoryClear">全部清除</button><button id="memoryReload">重新載入</button><button id="memorySave" class="primary">儲存</button></div>
<div id="memoryMsg" role="status"></div></main></dialog>
<dialog id="splitPanel" aria-labelledby="splitTitle">
<header><h1 id="splitTitle">主日影音分檔</h1><button id="splitClose">關閉</button></header>
<main><p>由 Laptop-audio 依現場核准的分段匯出 MP3，檔案留在該電腦，不會發布。</p>
<label>現場提供的素材識別碼<input id="splitSource" autocomplete="off" spellcheck="false" autocapitalize="none"></label>
<div class="tools"><button id="splitPreview">預覽</button><button id="splitConfirm" class="primary" hidden>確認執行分檔</button></div>
<div role="status" id="splitMsg"></div>
<div class="tools"><strong>我的工作 · 近 30 天及未確認結果</strong><button id="splitList">重新整理</button></div>
<div id="splitJobs" aria-live="polite"></div></main></dialog>
<dialog id="usagePanel" aria-labelledby="usageTitle"><header><h1 id="usageTitle">AI 本月用量</h1><button id="usageReload">重新整理</button><button id="usageClose">關閉</button></header><main id="usageBody" aria-live="polite"></main></dialog>
<dialog id="policyPanel" aria-labelledby="policyTitle">
<header><h1 id="policyTitle">AI 全域設定</h1><button id="policyClose">關閉</button></header>
<main><p class="hint">共用人格決定聊天與 NAS 摘要的稱呼和語氣。全域規則優先，NAS 問答另套用 NAS 規則。設定內容可能出現在回答中，請勿填入密碼或個資。</p>
<fieldset id="policyForm">
<label>設定文件<select id="policyScope"><option value="global">全域 AGENTS.md</option><option value="soul">共用人格 SOUL.md</option><option value="nas">NAS AGENTS.md</option></select></label>
<label>文件內容<textarea id="policyText" rows="10" maxlength="12000" spellcheck="false"></textarea></label>
<small id="policySize"></small>
<details id="policyPreview"><summary>測試草稿</summary>
<label>測試問題<textarea id="policyQuestion" rows="2" maxlength="1000" placeholder="例如，請根據以下資料撰寫活動公告"></textarea></label>
<small>NAS 測試會帶入現行全域規則。草稿及測試問題送給 Luna，使用教會 OpenAI 額度，必要時轉 Azure。</small>
<button id="policyTest">測試一次</button><pre id="policyResult" hidden></pre>
</details>
<details><summary>版本紀錄與回復</summary>
<label>最近 20 版與內建版本<select id="policyHistory"></select></label>
<button id="policyRestore">載入為草稿</button>
<small>載入只會替換草稿，確認發布後才生效。</small></details>
<div class="tools"><button id="policyReload">重新載入</button><button id="policyPublish" class="primary">確認發布</button></div>
</fieldset><div id="policyMsg" role="status"></div></main></dialog>
<dialog id="ezraPanel" aria-labelledby="ezraTitle">
<header><h1 id="ezraTitle">Ezra 幫手</h1><button id="ezraClose">關閉</button></header>
<main><p class="hint">送出 /ezra 或按「請 Ezra 建議」會把這次需求交給共用模型挑選工具或共用 Skill，使用教會額度。請勿填入個資或密碼。</p>
<p class="hint" id="ezraPersonalNotice" hidden>啟用的個人 MCP 工具名稱、說明及所選工具的參數規格，也會送給共用模型。工具憑證與執行結果不會自動交給模型，外連調用須本人確認。</p>
<label for="ezraQuestion">想完成什麼？請用一行描述，最多 240 字。</label>
<textarea id="ezraQuestion" rows="3" autocomplete="off" spellcheck="false" placeholder="例如，幫我在 NAS 找上週的週報"></textarea>
<div class="tools"><button id="ezraAsk" class="primary" disabled>請 Ezra 建議</button></div>
<div id="ezraStatus" role="status"></div>
<button id="ezraNext" class="primary" hidden></button></main></dialog>
<dialog id="mcpPanel" aria-labelledby="mcpTitle">
<header><h1 id="mcpTitle">唯讀工具</h1><button id="closeMcp">關閉</button></header>
<main><p id="mcpIntro">預覽會使用一次共用模型額度，只送出這次問題、共用技能與選項。查詢結果不加入聊天。</p>
<fieldset id="mcpFields"><label id="mcpMenuLabel" for="mcpMenu">選擇工具</label><select id="mcpMenu"></select>
<div hidden id="mcpLink"><p id="linkNote"></p><button id="linkAction">連結</button>
<a id="linkOAuth" target="_blank" rel="noopener noreferrer" hidden>前往授權</a>
<button id="linkCheck">更新連結狀態</button></div>
<div id="mcpSearch"><label id="mcpPrompt" for="mcpQuestion">想查什麼？</label><textarea id="mcpQuestion" rows="3" maxlength="160"></textarea>
<button id="mcpPreview" disabled>預覽查詢</button></div>
<pre id="mcpStatus" role="status" style="white-space:pre-wrap;overflow-wrap:anywhere"></pre>
<button id="mcpConfirm" class="primary" hidden>確認查詢</button></fieldset></main></dialog>
<dialog id="personalMCPPanel" aria-labelledby="personalMCPTitle">
<header><h1 id="personalMCPTitle">我的 MCP</h1><button id="personalMCPClose">關閉</button></header>
<main><p class="hint">連結本人信任的遠端 HTTPS MCP。探索後 Ezra 可依工作需求建議工具。每次實際調用前需核對目的地及參數，憑證由平台加密保存。</p>
<button id="personalMCPReload">重新載入</button>
<fieldset id="personalMCPFields" disabled>
<details id="personalMCPAddForm"><summary>新增 MCP</summary>
<label for="personalMCPName">名稱</label><input id="personalMCPName" maxlength="64" autocomplete="off" placeholder="例如，Canva">
<label for="personalMCPURL">遠端 MCP 網址</label><input id="personalMCPURL" type="url" maxlength="512" placeholder="https://example.com/mcp" autocomplete="off" spellcheck="false" autocapitalize="none">
<label for="personalMCPAuth">認證方式</label><select id="personalMCPAuth"><option value="oauth">OAuth</option><option value="bearer">Bearer Token</option><option value="api-key">API Key（X-API-Key）</option><option value="none">無認證</option></select>
<div id="personalMCPSecretForm" hidden><label for="personalMCPSecret">個人憑證</label><input id="personalMCPSecret" type="password" maxlength="4096" autocomplete="new-password" spellcheck="false"></div>
<div id="personalMCPOAuthForm"><p class="hint">先探索 OAuth 設定，取得此服務的回呼網址。支援自動註冊時可保留 Client ID 空白。若服務方要求自行註冊，請依探索結果設定回呼，再填寫用戶端資料。</p>
<button id="personalMCPOAuthDiscover">探索 OAuth 設定</button>
<div id="personalMCPOAuthSetup" hidden><pre id="personalMCPOAuthSetupInfo"></pre><label for="personalMCPRedirectURI">OAuth 回呼網址</label><input id="personalMCPRedirectURI" readonly spellcheck="false"></div>
<label for="personalMCPClientID">Client ID（選填）</label><input id="personalMCPClientID" maxlength="512" autocomplete="off" spellcheck="false">
<label for="personalMCPClientSecret">Client Secret（選填）</label><input id="personalMCPClientSecret" type="password" maxlength="4096" autocomplete="new-password" spellcheck="false">
<label for="personalMCPScope">OAuth scopes（選填，以空格分隔）</label><input id="personalMCPScope" maxlength="512" autocomplete="off" spellcheck="false"></div>
<div class="tools"><button id="personalMCPAdd" class="primary">新增並儲存</button></div>
</details>
<label for="personalMCPServer">我的服務</label><select id="personalMCPServer"></select>
<div id="personalMCPService" hidden><p id="personalMCPServiceState"></p>
<div class="tools"><button id="personalMCPConnect" hidden>準備 OAuth 授權</button><button id="personalMCPDiscover">探索工具</button><button id="personalMCPRemove">移除服務</button></div>
<div id="personalMCPOAuthLink" hidden><p id="personalMCPOAuthInfo"></p><a id="personalMCPAuthorize" target="_blank" rel="noopener noreferrer">前往授權（新分頁）</a><p class="hint">完成授權後回到此頁重新載入。</p></div>
<label for="personalMCPFilter">探索工具關鍵字（選填）</label><input id="personalMCPFilter" maxlength="128" autocomplete="off" placeholder="例如，search、export"><p class="hint">每次探索最多保留 32 個相容工具。工具較多時，可輸入關鍵字重新探索並替換這個服務的清單。</p>
<div id="personalMCPTools" hidden>
<label for="personalMCPTool">工具</label><select id="personalMCPTool"></select>
<p id="personalMCPToolInfo"></p>
<details><summary>參數規格（JSON Schema）</summary><pre id="personalMCPSchema"></pre></details>
<label for="personalMCPArgs">工具參數（JSON）</label><textarea id="personalMCPArgs" rows="5" maxlength="8192" autocomplete="off" spellcheck="false" autocapitalize="none"></textarea>
<p class="hint">確認調用後會將此處參數送至遠端服務。請勿填入教會系統密鑰、私密資料或其他不宜交付給該服務的內容。</p>
<div class="tools"><button id="personalMCPPreview">核對調用內容</button><button id="personalMCPConfirm" class="primary" hidden>確認執行</button></div>
</div></div></fieldset>
<pre id="personalMCPStatus" role="status"></pre></main></dialog>
<dialog id="mcpAdminPanel" aria-labelledby="mcpAdminTitle">
<header><h1 id="mcpAdminTitle">MCP 管理</h1><button id="mcpAdminClose">關閉</button></header>
<main><p class="hint">僅列出已核准的伺服器、認證設定檔與唯讀工具。新增網址或金鑰需透過受保護的部署設定。</p>
<fieldset id="mcpAdminForm" disabled hidden>
<label>伺服器 URL<select id="mcpEndpoint"></select></label>
<label>認證設定檔<select id="mcpAuth"></select></label>
<label>唯讀工具<select id="mcpTool"></select></label>
<p id="mcpAdminState"></p>
<label>開放對象<select id="mcpRole"></select></label>
<p class="hint">啟用或修改前請先測試。遠端測試只查工具清單，個人 OAuth 只檢查設定檔，不執行工具。</p>
<div class="tools"><button id="mcpTest">測試探索</button><button id="mcpDisable">停用</button><button id="mcpEnable" class="primary">啟用</button></div>
</fieldset>
<p role="status" id="mcpAdminStatus"></p>
<button id="mcpAdminReload">重新載入</button></main></dialog>
<dialog id="libraryPanel" aria-labelledby="libraryTitle">
<header><h1 id="libraryTitle">共用 Skills</h1><button id="closeLibrary">關閉</button></header>
<main><p>在聊天框輸入 $，選擇「共用」開頭的技能。複製後可到「我的 Skills」自行修改。</p>
<fieldset id="libraryForm">
<label for="sharedList">技能清單</label><select id="sharedList"></select>
<div id="skillDetails">
<label for="sharedName">名稱</label><input id="sharedName" maxlength="64" placeholder="例如，整理聚會紀錄">
<label for="sharedDesc">用途</label><input id="sharedDesc" maxlength="160" placeholder="簡述何時使用">
<label for="sharedBody">指令</label><textarea id="sharedBody" rows="6" maxlength="32000"></textarea>
<small id="sharedNote">已獲准登入的同工都能讀取內容。請勿填入密碼、個資或內部密鑰。</small>
<div class="tools"><button class="primary" id="publishSkill">發布</button><button id="copySkill">複製為私人版本</button><button id="retireSkill">下架</button></div>
</div></fieldset>
<div role="status" id="libraryMsg"></div></main></dialog>`;
  const el = (id) => root.getElementById(id),
    dialog = root.querySelector("dialog");
  function expire() {
    if (expired) return;
    expired = true;
    session.abort();
    chosen.clear();
    names.clear();
    const link = document.createElement("a");
    link.href = "/";
    link.textContent = "登入已結束，點此重新登入";
    document.body.replaceChildren(link);
    document.body.style.visibility = "visible";
  }
  async function post(path, value = {}, kind = "") {
    if (
      expired ||
      !/^\/hhc\/(?:files\/[a-z]+|agent\/[a-z-]+|skills\/publish|usage|split|dispatch|mcp(?:\/admin)?|personal-mcp|memory|policy|check|logout)$/.test(path)
    )
      throw Error("不支援的操作");
    const result = await fetch(path, {
      method: "POST",
      headers: {
        "X-Document-Session": tab,
        "X-Document-Type": kind,
        "Content-Type": kind ? "application/octet-stream" : "application/json",
      },
      body: kind ? value : JSON.stringify(value),
      redirect: "error",
      signal: session.signal,
    });
    if (result.status === 403 || expired) {
      expire();
      throw Error("登入已結束");
    }
    if (!result.ok)
      throw Object.assign(
        Error(
          result.status === 429
            ? "處理中，請稍後再試。"
            : "無法完成，請檢查權限與內容，或稍後再試。",
        ),
        { status: result.status },
      );
    const data = await (path.endsWith("/download")
      ? result.blob()
      : result.json());
    if (expired) throw Error("登入已結束");
    return data;
  }
  const call = (op, ...args) => post("/hhc/files/" + op, ...args);
  async function run(task, msg) {
    if (busy || expired) return;
    busy = true;
    el("controls").disabled = true;
    el("status").textContent = msg;
    try {
      el("status").textContent = (await task()) || "";
    } catch (e) {
      el("status").textContent = e.message;
    } finally {
      busy = false;
      if (!expired) el("controls").disabled = false;
    }
  }
  const ext = (id) => id.split(".")[1];
  function label(id) {
    return names.get(id) || "文件 " + id.slice(0, 6) + "." + ext(id);
  }
  function button(title, action) {
    const b = document.createElement("button");
    b.textContent = title;
    b.onclick = () => run(action, "處理中…");
    return b;
  }
  async function download(id) {
    const url = URL.createObjectURL(await call("download", { ids: [id] }));
    const a = document.createElement("a");
    a.href = url;
    a.download = label(id);
    a.click();
    setTimeout(() => URL.revokeObjectURL(url), 30000);
  }
  async function refresh() {
    const items = await call("list");
    el("files").replaceChildren();
    for (const id of chosen)
      if (!items.some((f) => f.id === id)) chosen.delete(id);
    for (const f of items.sort((a, b) => b.created.localeCompare(a.created))) {
      const id = f.id,
        row = document.createElement("div"),
        l = document.createElement("label"),
        box = document.createElement("input");
      row.className = "row";
      box.type = "checkbox";
      box.checked = chosen.has(id);
      box.onchange = () => {
        if (box.checked) chosen.add(id);
        else chosen.delete(id);
      };
      l.append(box, document.createTextNode(" " + label(id)));
      row.append(
        l,
        button("下載", () => download(id)),
        button("刪除", async () => {
          if (!confirm("刪除「" + label(id) + "」？這項操作無法復原。")) return;
          await call("delete", { ids: [id] });
          chosen.delete(id);
          names.delete(id);
          await refresh();
          return "檔案已刪除。";
        }),
      );
      el("files").append(row);
    }
  }
  function upload(files) {
    run(async () => {
      for (const file of files) {
        const kind = file.name.split(".").pop().toLowerCase();
        if (
          !/^(txt|md|csv|docx|pptx|xlsx|pdf|jpg|jpeg|png)$/.test(kind) ||
          !file.size ||
          file.size > 8388608
        )
          throw Error("請選擇支援的格式，每檔上限 8 MiB。");
        const f = await call("upload", file, kind);
        names.set(f.id, file.name);
        if (chosen.size < 4) chosen.add(f.id);
        await refresh();
      }
      return "上傳完成。請確認要送出的檔案。";
    }, "檢查檔案中…");
  }
  el("pick").onclick = () => el("input").click();
  el("input").onchange = (e) => {
    upload([...e.target.files]);
    e.target.value = "";
  };
  const drop = el("drop");
  drop.ondragover = (e) => {
    e.preventDefault();
    drop.classList.add("over");
  };
  drop.ondragleave = () => drop.classList.remove("over");
  drop.ondrop = (e) => {
    e.preventDefault();
    drop.classList.remove("over");
    upload([...e.dataTransfer.files]);
  };

  el("send").onclick = () =>
    run(async () => {
      const question = el("question").value.trim(),
        ids = [...chosen],
        format = el("format").value;
      if (!question) return "請輸入處理指示。";
      if (
        ids.length > 4 ||
        ids.filter((x) => /^(jpeg|jpg|png)$/.test(ext(x))).length > 1
      )
        return "最多 4 份文件，含 1 張圖片。";
      const preview = el("preview");
      preview.replaceChildren();
      const a = await call("ask", { question, ids, format });
      preview.textContent = a.text;
      if (a.file) {
        const id = a.file.id;
        names.set(id, "新版-" + id.slice(0, 6) + "." + ext(id));
        preview.prepend(
          button("下載 " + label(id), () => download(id)),
          document.createElement("br"),
        );
        await refresh();
      }
      preview.scrollIntoView({ block: "nearest" });
      if (format && !a.file)
        return "已產生預覽，未能儲存新版。請檢查格式與剩餘空間。";
    }, "正在處理文件…");
  const toggle = (show) => {
    el("actions").hidden = !show;
    el("launcher").setAttribute("aria-expanded", String(show));
  };
  // Consume only recognized commands before the native composer sends a chat.
  function chatCommand(panel, pattern, open, limit = Infinity, hint = "") {
    const command = event => {
      const editor = document.getElementById("chat-input");
      if (!editor || expired || panel.open || event.isComposing) return;
      if (event.type === "keydown") {
        if (event.key !== "Enter" || event.shiftKey || !editor.contains(event.target)) return;
      } else if (!event.target.closest?.("#send-message-button")) return;
      const match = pattern.exec((editor.value ?? editor.innerText).trim());
      if (!match) return;
      event.preventDefault();
      event.stopImmediatePropagation();
      const query = match[1].trim();
      if (query.length > limit) return window.alert(hint);
      if ("value" in editor) editor.value = "";
      else editor.replaceChildren();
      editor.dispatchEvent(new Event("input",{bubbles:true}));
      open(query);
    };
    window.addEventListener("keydown",command,true);
    window.addEventListener("click",command,true);
  }
  let suggestNAS, suggestMCP, suggestAdmin, suggestPersonalMCP;
  const plainObject = value => !!value && typeof value === "object" && !Array.isArray(value);
  {
    const panel = el("ezraPanel"), input = el("ezraQuestion"), status = el("ezraStatus");
    const ask = el("ezraAsk"), next = el("ezraNext");
    let generation = 0;
    function reset() {
      generation++;
      next.onclick = null;
      next.hidden = true;
      next.textContent = "";
      status.textContent = files === "true" ? "" : "Ezra 幫手目前停用。請從同工工具自行選擇。";
      input.disabled = files !== "true";
      ask.disabled = input.disabled || !input.value.trim();
    }
    function show(data) {
      if (!data || !["id","label","skill","query"].every(k => typeof data[k] === "string")) throw Error();
      if (data.kind === "none") {
        status.textContent = "無法判斷適合的工具或共用 Skill。請說明要處理的資料與動作，或從同工工具自行選擇。";
        return;
      }
      const skill = data.skill ? "共用 Skill · " + data.skill.replace(/^共用 · /,"") + "\n" : "";
      if (data.kind === "skill" && typeof data.answer === "string" && data.answer.trim()) {
        status.textContent = skill + data.answer;
        return;
      }
      let open, name;
      if (data.kind === "nas" && suggestNAS && data.query.length <= 128) {
        name = "NAS 搜尋";
        open = () => suggestNAS(data.query);
      } else if (data.kind === "mcp" && suggestMCP && data.id && data.query.length <= 160) {
        name = "唯讀工具";
        open = () => suggestMCP(data.id, data.query);
      } else if (data.kind === "personal_mcp" && suggestPersonalMCP && data.id && typeof data.tool === "string" && data.tool && plainObject(data.arguments)) {
        name = "我的 MCP";
        open = () => suggestPersonalMCP(data.id, data.tool, data.arguments);
      } else if (data.kind === "admin" && suggestAdmin && data.id) {
        name = "後台操作";
        open = () => suggestAdmin(data.id);
      } else {
        status.textContent = "建議的工具已停用、無法使用或超出目前權限。請重新描述工作或從同工工具選擇。";
        return;
      }
      status.textContent = "建議使用 " + name + " · " + data.label + "\n" + skill +
        (data.kind !== "admin" && data.query ? "關鍵字 · " + data.query + "\n" : "") +
        "尚未執行。請在工具中核對內容，決定是否繼續。";
      next.textContent = "前往" + name;
      next.hidden = false;
      next.onclick = () => {
        if (expired || !panel.open) return;
        panel.close();
        open();
      };
    }
    async function dispatch() {
      if (expired || !panel.open || ask.disabled) return;
      const question = input.value.trim();
      reset();
      if (/[\p{Cc}\u2028\u2029]/u.test(question) || [...question].length > 240) {
        status.textContent = "請將需求縮短為一行，最多 240 字。";
        return;
      }
      const id = generation;
      ask.disabled = true;
      status.textContent = "Ezra 正在挑選工具與共用 Skill…";
      try {
        const data = await post("/hhc/dispatch",{question});
        if (generation === id && panel.open) show(data);
      } catch (err) {
        if (generation !== id || !panel.open) return;
        status.textContent = err.status === 409 ? "工具已停用或設定已變更。請從同工工具確認。" :
          err.status === 400 || err.status === 422 ? "無法判斷需求，請用簡短的一行文字重新描述。" :
          "目前無法取得建議。請稍後再試或從同工工具自行選擇。";
      } finally {
        if (generation === id) ask.disabled = false;
      }
    }
    const clear = () => { input.value = ""; reset(); };
    function open(value) {
      if (expired || panel.open) return;
      toggle(false);
      input.value = value;
      reset();
      panel.showModal();
      input.focus();
      if (value) dispatch();
    }
    el("ezra").onclick = () => open("");
    el("ezraClose").onclick = () => panel.close();
    panel.onclose = () => { if (!panel.open) clear(); };
    ask.onclick = dispatch;
    input.oninput = reset;
    session.signal.addEventListener("abort",clear);
    window.addEventListener("pagehide",clear);
    chatCommand(panel, /^\/ezra(?=\s|$)\s*([\s\S]*)$/i, open);
  }
  if (files === "true") {
    const panel = el("memoryPanel"), form = el("memoryForm"), msg = el("memoryMsg");
    const enabled = el("memoryEnabled"), text = el("memoryText"), learned = el("memoryLearned");
    const save = el("memorySave"), clear = el("memoryClear"), reload = el("memoryReload");
    let current, generation = 0, stale = false;
    const dirty = () => current && (current.enabled !== enabled.checked || current.text !== text.value);
    const discard = () => !dirty() || window.confirm("要捨棄未儲存的記憶設定嗎？");
    function update() {
      const bytes = new TextEncoder().encode(text.value).length;
      el("memorySize").textContent = bytes + " / 2000 UTF-8 位元組" + (bytes > 2000 ? "，請縮短內容。" : "");
      form.disabled = reload.disabled || !current;
      clear.disabled = form.disabled || stale;
      save.disabled = clear.disabled || !dirty() || bytes > 2000;
    }
    function reset() {
      generation++;
      current = undefined;
      stale = enabled.checked = reload.disabled = false;
      text.value = learned.textContent = msg.textContent = "";
      update();
    }
    async function request(body) {
      if (expired || reload.disabled || !panel.open) return;
      const id = ++generation;
      reload.disabled = true;
      update();
      msg.textContent = "處理中…";
      try {
        const data = await post("/hhc/memory", body);
        if (id !== generation || !panel.open) return;
        if (!data || typeof data.enabled !== "boolean" ||
            !["version","text","language","length","format"].every(key => typeof data[key] === "string"))
          throw Error();
        current = data;
        stale = false;
        enabled.checked = data.enabled;
        text.value = data.text;
        learned.textContent = "常用語言 " + (data.language || "尚未學到") + " · 篇幅 " +
          (data.length || "尚未學到") + " · 格式 " + (data.format || "尚未學到");
        msg.textContent = body.action === "clear" ? "已清除全部記憶並停用。" :
          body.action === "save" ? data.enabled ? "已儲存並啟用記憶。" : "已儲存，記憶已停用。" : "";
      } catch (e) {
        if (id !== generation || !panel.open) return;
        stale = true;
        msg.textContent = e.status === 409 ? "記憶已更新。請先複製草稿，再重新載入比對。" :
          "無法確認結果，請重新載入。";
      } finally {
        if (id === generation) {
          reload.disabled = false;
          update();
        }
      }
    }
    el("memory").onclick = () => {
      reset();
      panel.showModal();
      request({action:"load"});
    };
    text.oninput = enabled.onchange = () => {
      if (!stale) msg.textContent = "";
      update();
    };
    save.onclick = () => request({action:"save",version:current.version,enabled:enabled.checked,text:text.value});
    clear.onclick = () => {
      if (window.confirm("要清除手填內容與已學到的偏好，並停用記憶嗎？此操作無法復原，不會刪除原對話。"))
        request({action:"clear",version:current.version});
    };
    reload.onclick = () => { if (discard()) request({action:"load"}); };
    el("memoryClose").onclick = () => { if (discard()) panel.close(); };
    panel.oncancel = e => { if (!discard()) e.preventDefault(); };
    panel.onclose = () => { if (!panel.open) reset(); };
    session.signal.addEventListener("abort", reset);
    window.addEventListener("pagehide", reset);
  } else {
    el("memory").remove();
    el("memoryPanel").remove();
  }
  const personalMCPEnabled = /*PERSONAL_MCP_ENABLED*/false;
  if (personalMCPEnabled) {
    const panel = el("personalMCPPanel"), fields = el("personalMCPFields"), status = el("personalMCPStatus");
    const close = el("personalMCPClose"), reload = el("personalMCPReload"), add = el("personalMCPAdd");
    const server = el("personalMCPServer"), tool = el("personalMCPTool"), args = el("personalMCPArgs");
    const auth = el("personalMCPAuth"), connect = el("personalMCPConnect"), discover = el("personalMCPDiscover");
    const preview = el("personalMCPPreview"), confirm = el("personalMCPConfirm"), oauth = el("personalMCPAuthorize");
    const modes = new Set(["none","bearer","api-key","oauth"]);
    let revision, servers = [], generation = 0, pending = false, proposal, oauthSetup;
    const selected = () => servers.find(item => item.id === server.value);
    const selectedTool = () => selected()?.tools.find(item => item.name === tool.value);
    const changes = "BroadcastChannel" in window ? new BroadcastChannel("hhc-personal-mcp-changed") : null;
    function clearPreview() {
      proposal = undefined;
      confirm.hidden = true;
    }
    function clearOAuth() {
      oauth.removeAttribute("href");
      oauth.onclick = null;
      el("personalMCPOAuthInfo").textContent = "";
      el("personalMCPOAuthLink").hidden = true;
    }
    function clearSecrets() {
      el("personalMCPSecret").value = el("personalMCPClientSecret").value = "";
    }
    function clearOAuthSetup() {
      oauthSetup = undefined;
      el("personalMCPOAuthSetupInfo").textContent = el("personalMCPRedirectURI").value = "";
      el("personalMCPOAuthSetup").hidden = true;
    }
    function update() {
      fields.disabled = pending || revision === undefined;
      reload.disabled = pending;
    }
    function reset() {
      generation++;
      pending = false;
      revision = undefined;
      servers = [];
      clearPreview();
      clearOAuth();
      clearOAuthSetup();
      clearSecrets();
      for (const id of ["personalMCPName","personalMCPURL","personalMCPClientID","personalMCPScope"]) el(id).value = "";
      el("personalMCPAddForm").open = false;
      auth.value = "oauth";
      authChanged();
      server.replaceChildren();
      tool.replaceChildren();
      args.value = status.textContent = el("personalMCPToolInfo").textContent = el("personalMCPSchema").textContent = el("personalMCPServiceState").textContent = "";
      el("personalMCPService").hidden = el("personalMCPTools").hidden = true;
      close.disabled = false;
      update();
    }
    function authChanged() {
      clearSecrets();
      clearOAuthSetup();
      el("personalMCPOAuthForm").hidden = auth.value !== "oauth";
      el("personalMCPSecretForm").hidden = !["bearer","api-key"].includes(auth.value);
    }
    function httpsURL(value) {
      const url = new URL(value);
      if (url.protocol !== "https:" || url.username || url.password || url.hash) throw Error();
      return url;
    }
    function serverURL() {
      const url = httpsURL(el("personalMCPURL").value.trim());
      if (url.href.includes("?") || url.port || url.href.length > 512) throw Error();
      return url;
    }
    function oauthInfo(data) {
      const issuer = httpsURL(data.issuer), tokenURL = httpsURL(data.tokenUrl), redirect = httpsURL(data.redirectUri);
      if (redirect.origin !== location.origin || !/^\/hhc\/personal-mcp\/callback\/[a-f0-9]{64}$/.test(redirect.pathname) || redirect.search ||
          typeof data.scope !== "string") throw Error();
      return {issuer,tokenURL,redirect,scope:data.scope};
    }
    function showTool(argumentsValue) {
      clearPreview();
      const item = selectedTool();
      const risk = item?.readOnly ? "遠端標記為唯讀，仍須本人核對內容。" : "遠端可能新增、修改、刪除資料或觸發其他操作。";
      el("personalMCPToolInfo").textContent = item ? [item.description,risk].filter(Boolean).join("\n") : "";
      el("personalMCPSchema").textContent = item ? JSON.stringify(item.schema,null,2) : "";
      args.value = item ? JSON.stringify(argumentsValue ?? {},null,2) : "";
      preview.disabled = !item;
    }
    function showServer(preferredTool, argumentsValue) {
      clearOAuth();
      const item = selected();
      el("personalMCPService").hidden = !item;
      el("personalMCPServiceState").textContent = item ? item.url + "\n" + (item.connected ? "已連結" : "尚未連結") : "";
      connect.hidden = !item || item.auth !== "oauth" || item.connected;
      discover.disabled = !item?.connected;
      tool.replaceChildren();
      if (item?.connected) for (const t of item.tools) tool.add(new Option(t.name,t.name));
      if (preferredTool !== undefined) tool.value = preferredTool;
      el("personalMCPTools").hidden = !tool.length;
      showTool(argumentsValue);
    }
    function catalog(data, preferredServer, preferredTool, argumentsValue) {
      if (!data || typeof data.revision !== "string" || !Array.isArray(data.servers) ||
          new Set(data.servers.map(item => item.id)).size !== data.servers.length ||
          data.servers.some(item => !item || !["id","name","url"].every(k => typeof item[k] === "string" && item[k]) ||
            !modes.has(item.auth) || typeof item.connected !== "boolean" || !Array.isArray(item.tools) ||
            new Set(item.tools.map(t => t.name)).size !== item.tools.length || item.tools.some(t =>
              !t || typeof t.name !== "string" || !t.name || typeof t.description !== "string" ||
              !plainObject(t.schema) || typeof t.readOnly !== "boolean"))) throw Error();
      for (const item of data.servers) httpsURL(item.url);
      revision = data.revision;
      servers = data.servers;
      server.replaceChildren();
      for (const item of servers) server.add(new Option(item.name,item.id));
      if (preferredServer) server.value = preferredServer;
      showServer(preferredTool,argumentsValue);
      if (!servers.length) {
        el("personalMCPAddForm").open = true;
        status.textContent = "尚未新增個人 MCP。";
      } else if (preferredServer && (!selected() || preferredTool && !selectedTool())) {
        status.textContent = "指定服務或工具未連結、尚未探索或已移除，請重新選擇。";
      } else if (selected()?.connected && !selected().tools.length) {
        status.textContent = "請探索工具後開始使用。";
      } else status.textContent = "";
    }
    function invalidate(message) {
      generation++;
      pending = false;
      revision = undefined;
      clearPreview();
      clearOAuth();
      clearOAuthSetup();
      clearSecrets();
      args.value = "";
      close.disabled = false;
      status.textContent = message;
      update();
    }
    async function request(body, receive, changesCatalog = false) {
      if (expired || pending || !panel.open || body.action && revision === undefined) return false;
      clearPreview();
      clearOAuth();
      const current = ++generation;
      pending = true;
      close.disabled = body.action === "confirm";
      update();
      status.textContent = body.action === "confirm" ? "正在執行，請等待回覆…" : "處理中…";
      try {
        const data = await post("/hhc/personal-mcp",body);
        if (changesCatalog && !expired) changes?.postMessage("changed");
        if (generation !== current || !panel.open) return false;
        receive(data);
        return true;
      } catch (error) {
        if (generation !== current || !panel.open) return false;
        if (changesCatalog || body.action === "confirm") changes?.postMessage("changed");
        if (error.status === 409 || changesCatalog || body.action === "confirm") {
          invalidate(body.action === "confirm" ? "未能確認執行結果。請先在遠端服務核對狀態，系統不會自動重送。請重新載入。" :
            "服務或授權狀態可能已變更。請重新載入再核對。");
        } else status.textContent = error.status === 422 || error.status === 400 ? "參數或設定不符合服務要求，請核對後再試。" : "無法取得服務回覆，請檢查設定或稍後再試。";
        return false;
      } finally {
        if (generation === current) {
          pending = false;
          close.disabled = false;
          update();
        }
      }
    }
    function load(preferredServer = server.value, preferredTool, argumentsValue) {
      return request({},data => catalog(data,preferredServer,preferredTool,argumentsValue));
    }
    function open(preferredServer, preferredTool, argumentsValue) {
      if (expired || panel.open) return;
      toggle(false);
      reset();
      panel.showModal();
      load(preferredServer,preferredTool,argumentsValue);
    }
    suggestPersonalMCP = open;
    el("personalMCP").hidden = false;
    el("ezraPersonalNotice").hidden = false;
    el("personalMCP").onclick = () => open();
    close.onclick = () => panel.close();
    panel.oncancel = e => { if (close.disabled) e.preventDefault(); };
    panel.onclose = () => { if (!panel.open) reset(); };
    session.signal.addEventListener("abort",() => { reset(); changes?.close(); });
    window.addEventListener("pagehide",reset);
    if (changes) changes.onmessage = e => {
      if (e.data === "changed" && panel.open) invalidate(close.disabled ?
        "其他分頁已變更 MCP 設定。未能確認本次執行結果，請先在遠端服務核對，再重新載入。" :
        "其他分頁可能已變更 MCP 設定，請重新載入。");
    };
    auth.onchange = authChanged;
    el("personalMCPURL").oninput = clearOAuthSetup;
    reload.onclick = async () => {
      const waiting = oauth.hasAttribute("href"), id = server.value;
      if (await load() && waiting && selected()?.id === id && selected().connected && !selected().tools.length) await explore();
    };
    server.onchange = () => { status.textContent = ""; showServer(); };
    tool.onchange = () => { status.textContent = ""; showTool(); };
    args.oninput = () => { status.textContent = ""; clearPreview(); };
    function explore() {
      const id = selected()?.id;
      const filter = el("personalMCPFilter").value.trim();
      if (id && selected().connected) return request({action:"discover",id,revision,...(filter ? {filter} : {})},data => {
        catalog(data,id);
        status.textContent = "已更新工具清單，共 " + selected().tools.length + " 項。尚未執行工具。";
      },true);
    }
    discover.onclick = explore;
    el("personalMCPOAuthDiscover").onclick = () => {
      let url;
      try { url = serverURL(); }
      catch { status.textContent = "請輸入不含查詢參數的 HTTPS MCP 網址，使用標準連接埠。"; return; }
      clearOAuthSetup();
      request({action:"oauth-info",url:url.href,revision},data => {
        const info = oauthInfo(data);
        if (typeof data.registrationAvailable !== "boolean") throw Error();
        oauthSetup = {url:url.href,registrationAvailable:data.registrationAvailable};
        el("personalMCPOAuthSetupInfo").textContent = ["OAuth 發行者：" + info.issuer.href,"權杖端點：" + info.tokenURL.href,
          "授權範圍：" + (info.scope || "由服務方決定"),data.registrationAvailable ? "服務支援自動註冊。" : "請先至服務方註冊 OAuth 用戶端，使用下方回呼網址，再填寫 Client ID。"].join("\n");
        el("personalMCPRedirectURI").value = info.redirect.href;
        el("personalMCPOAuthSetup").hidden = false;
        status.textContent = "已探索 OAuth 設定，尚未註冊用戶端或發出授權。";
      });
    };
    add.onclick = async () => {
      const name = el("personalMCPName").value.trim();
      let url;
      try { url = serverURL(); }
      catch { status.textContent = "請輸入不含查詢參數的 HTTPS MCP 網址，使用標準連接埠。"; return; }
      if (!name || !modes.has(auth.value)) { status.textContent = "請填寫名稱與認證方式。"; return; }
      const body = {action:"add",name,url:url.href,auth:auth.value,revision,secret:"",clientId:"",clientSecret:"",scope:""};
      if (body.auth === "oauth") {
        body.clientId = el("personalMCPClientID").value.trim();
        body.clientSecret = el("personalMCPClientSecret").value;
        body.scope = el("personalMCPScope").value.trim();
        if (body.clientSecret && !body.clientId) { status.textContent = "填寫 Client Secret 時也需要 Client ID。"; return; }
        if (oauthSetup?.url === url.href && !oauthSetup.registrationAvailable && !body.clientId) { status.textContent = "此服務需要先註冊 OAuth 用戶端並填寫 Client ID。"; return; }
      } else if (body.auth !== "none") {
        body.secret = el("personalMCPSecret").value;
        if (!body.secret.trim()) { status.textContent = "請填寫個人憑證。"; return; }
      }
      if (Object.entries({name:100,url:512,secret:4096,clientId:512,clientSecret:4096,scope:512}).some(([key,limit])=>new TextEncoder().encode(body[key]).length>limit)) {
        status.textContent = "請縮短名稱、網址或認證欄位。"; return;
      }
      if (!window.confirm("新增本人專用的 MCP「" + name + "」？\n" + url.href + "\n此動作可能連線探索遠端工具，請確認您信任此服務。")) return;
      clearSecrets();
      const existing = new Set(servers.map(item => item.id));
      const saved = await request(body,data => {
        const created = data.servers?.find(item => !existing.has(item.id));
        if (!created) throw Error();
        catalog(data,created.id);
        clearOAuthSetup();
        for (const id of ["personalMCPName","personalMCPURL","personalMCPClientID","personalMCPScope"]) el(id).value = "";
        el("personalMCPAddForm").open = false;
        status.textContent = created.connected ? "已新增服務。" : "已新增服務，請準備 OAuth 授權。";
      },true);
      if (saved && selected()?.connected && !selected().tools.length) await explore();
    };
    connect.onclick = () => {
      const item = selected();
      if (!item || item.connected || item.auth !== "oauth") return;
      request({action:"connect",id:item.id,revision},data => {
        const url = httpsURL(data.authorize), info = oauthInfo(data);
        if (url.searchParams.get("redirect_uri") !== info.redirect.href) throw Error();
        const details = "OAuth 發行者：" + info.issuer.href + "\n授權頁：" + url.origin + url.pathname + "\n權杖端點：" + info.tokenURL.href + "\n回呼網址：" + info.redirect.href + "\n授權範圍：" + (info.scope || "由服務方決定");
        el("personalMCPOAuthInfo").textContent = details;
        oauth.href = url.href;
        oauth.onclick = e => { if (!window.confirm(details + "\n確認前往此服務授權？")) e.preventDefault(); };
        el("personalMCPOAuthLink").hidden = false;
        status.textContent = "請核對 OAuth 發行者與授權範圍，再開啟新分頁授權。";
      },true);
    };
    el("personalMCPRemove").onclick = () => {
      const item = selected();
      if (item && window.confirm("移除「" + item.name + "」？平台將清除本人所有裝置的連結設定及憑證。供應商端授權可另至該服務撤銷。"))
        request({action:"remove",id:item.id,revision},data => {
          catalog(data);
          status.textContent = "已移除服務與平台上的個人憑證。";
        },true);
    };
    preview.onclick = () => {
      const item = selected(), t = selectedTool();
      if (!item || !t) return;
      let parameters;
      try {
        if (new TextEncoder().encode(args.value).length > 8192) throw Error();
        parameters = JSON.parse(args.value,(_key,value) => {
          if (typeof value === "number" && (!Number.isFinite(value) || Number.isInteger(value) && !Number.isSafeInteger(value))) throw Error();
          return value;
        });
        if (!plainObject(parameters)) throw Error();
      } catch { status.textContent = "請輸入 8 KiB 以內的 JSON 物件，並核對參數規格。超出安全整數範圍的識別碼請依規格以字串提供。"; clearPreview(); return; }
      request({action:"preview",id:item.id,tool:t.name,arguments:parameters,revision},data => {
        if (typeof data.label !== "string" || data.url !== item.url || data.tool !== t.name || typeof data.ticket !== "string" || !data.ticket ||
            !plainObject(data.args) || typeof data.readOnly !== "boolean") throw Error();
        proposal = {action:"confirm",id:item.id,tool:t.name,arguments:data.args,revision,ticket:data.ticket};
        status.textContent = ["服務：" + item.name,"目的地：" + item.url,"工具：" + data.tool,"實際傳送參數：",JSON.stringify(data.args,null,2),
          data.readOnly ? "遠端標記為唯讀，仍須核對。" : "可能變更、刪除遠端資料或觸發其他操作。", "兩分鐘內確認才會執行。"].join("\n");
        confirm.textContent = data.readOnly ? "確認執行" : "確認執行（可能變更資料）";
        confirm.hidden = false;
      });
    };
    confirm.onclick = () => {
      if (proposal) request(proposal,data => {
        if (typeof data.result !== "string" || !Number.isFinite(Date.parse(data.received))) throw Error();
        status.textContent = "收到回覆時間 " + new Date(data.received).toLocaleString("zh-TW") + "\n" + data.result;
      });
    };
  }
  const mcpEnabled = /*MCP_ENABLED*/false;
  if (mcpEnabled) {
    const panel = el("mcpPanel"), menu = el("mcpMenu"), question = el("mcpQuestion");
    const note = el("mcpStatus"), preview = el("mcpPreview"), confirm = el("mcpConfirm");
    let generation = 0, proposal, linksOnly = false;
    const providers = {
      drive: ["Google Drive", "讀取中繼資料，只回傳檔名。", /^https:\/\/accounts\.google\.com\/o\/oauth2\/v2\/auth$/],
      onedrive: ["OneDrive", "授予個人檔案讀取權。此工具只取名稱，不下載內容。", /^https:\/\/login\.microsoftonline\.com\/[a-f0-9-]{36}\/oauth2\/v2\.0\/authorize$/],
      canva: ["Canva", "只查設計中繼資料，顯示設計標題。", /^https:\/\/www\.canva\.com\/api\/oauth\/authorize$/],
    };
    const cloud = () => providers[menu.selectedOptions[0]?.dataset.provider];
    const linked = () => menu.selectedOptions[0]?.dataset.linked === "true";
    const oauth = el("linkOAuth");
    const reset = () => {
      generation++;
      proposal = undefined;
      confirm.hidden = true;
      note.textContent = "";
      preview.disabled = linksOnly || !menu.value || !question.value.trim() || (cloud() && !linked());
    };
    const runMCP = async (body, ready) => {
      reset();
      oauth.hidden = true;
      oauth.removeAttribute("href");
      const current = generation;
      el("mcpFields").disabled = true;
      note.textContent = "處理中…";
      try {
        const data = await post("/hhc/mcp", body);
        if (generation === current && panel.open) ready(data);
      } catch (error) {
        if (generation === current) note.textContent = body.ticket
          ? "未能確認結果。請先核對狀態，系統不會自動重送。"
          : error.status === 422 ? "無法確定要查的項目，請再說明。" : "工具或授權已變更，請重新開啟。";
      } finally {
        if (generation === current) el("mcpFields").disabled = false;
      }
    };
    const changeTool = () => {
      reset();
      oauth.hidden = true;
      oauth.removeAttribute("href");
      el("mcpIntro").hidden = linksOnly || !!cloud();
      el("mcpLink").hidden = !cloud();
      el("mcpPrompt").textContent = cloud() ? "要搜尋的關鍵字" : "想查什麼？";
      if (!cloud()) return;
      const [name, description] = cloud();
      el("linkNote").textContent = (linked()
        ? "已連結 " + name + "。下次登入 AI 可繼續使用。"
        : "以個人帳號連結 " + name + "，使用時自動續期。") + description + "結果不傳給模型。";
      if (menu.selectedOptions[0]?.dataset.forgetOnly === "true")
        el("linkNote").textContent = name + " 查詢已停用，仍可解除本人連結。";
      el("linkAction").textContent = linked() ? "解除連結" : "連結 " + name;
      oauth.textContent = "前往 " + name + " 授權";
    };
    const loadMenu = (selected = menu.value) => {
      menu.replaceChildren();
      changeTool();
      runMCP({}, items => {
        for (const item of items) {
          if (item.provider ? !Object.hasOwn(providers, item.provider) : linksOnly) continue;
          if (!linksOnly && item.forgetOnly === "true") continue;
          const option = new Option(linksOnly ? providers[item.provider][0] + " · " + item.label : item.label, item.id);
          option.dataset.provider = item.provider || "";
          option.dataset.linked = item.linked || "";
          option.dataset.forgetOnly = item.forgetOnly || "";
          menu.add(option);
        }
        if (selected && (!linksOnly || [...menu.options].some(option => option.value === selected)))
          menu.value = selected;
        const unavailable = !linksOnly && selected && menu.value !== selected;
        if (unavailable) question.value = "";
        changeTool();
        el("mcpFields").disabled = false;
        if (unavailable) note.textContent = "指定工具已停用或無權使用，請重新選擇。";
        else if (!menu.length) note.textContent = linksOnly ? "目前沒有可連結的個人服務。" : "目前沒有可用的唯讀工具。";
        (linksOnly ? menu : question).focus();
      });
    };
    el("linkCheck").onclick = () => loadMenu();
    el("linkAction").onclick = () => {
      const remove = linked();
      if (!cloud()) return;
      const [name, , destination] = cloud();
      if (remove && !window.confirm("解除這個 HHC 帳號在所有裝置的 " + name + " 連結？供應商端的授權可另至該服務撤銷。")) return;
      runMCP({id:menu.value, connection:remove ? "forget" : "connect"}, data => {
        if (remove) return loadMenu();
        const url = new URL(data.authorize);
        if (url.username || url.password || url.hash || !destination.test(url.origin + url.pathname)) throw Error();
        oauth.href = url.href;
        oauth.hidden = false;
        note.textContent = "請前往 " + name + " 授權，完成後回來更新連結狀態。";
      });
    };
    const openMCP = (value, connections = false, selected = "") => {
      toggle(false);
      linksOnly = connections;
      el("mcpTitle").textContent = linksOnly ? "我的連結" : "唯讀工具";
      el("mcpMenuLabel").textContent = linksOnly ? "選擇個人服務" : "選擇工具";
      el("mcpSearch").hidden = linksOnly;
      menu.replaceChildren();
      question.value = value;
      panel.showModal();
      loadMenu(selected);
    };
    suggestMCP = (id,query) => openMCP(query,false,id);
    el("mcp").hidden = false;
    el("mcp").onclick = () => openMCP("");
    el("connections").hidden = false;
    el("connections").onclick = () => openMCP("", true);
    el("closeMcp").onclick = () => panel.close();
    const clearPanel = () => {
      question.value = el("linkNote").textContent = el("linkAction").textContent = oauth.textContent = "";
      menu.replaceChildren();
      changeTool();
    };
    panel.onclose = () => { if (!panel.open) clearPanel(); };
    session.signal.addEventListener("abort", clearPanel);
    window.addEventListener("pagehide", clearPanel);
    menu.onchange = changeTool;
    question.oninput = reset;
    preview.onclick = () => runMCP({id:menu.value,question:question.value.trim()}, data => {
      proposal = cloud() ? {id:menu.value,question:question.value.trim(),ticket:data.ticket}
        : {id:menu.value,choice:data.choice,ticket:data.ticket};
      note.textContent = [data.label, data.tool, JSON.stringify(data.args,null,2), "兩分鐘內確認才會送出以上參數。"].join("\n");
      confirm.hidden = false;
    });
    confirm.onclick = () => {
      if (proposal) runMCP(proposal, data => {
        note.textContent = "收到回覆時間 " + new Date(data.received).toLocaleString("zh-TW") + "\n" + data.result;
      });
    };
    chatCommand(panel, /^\/mcp(?=\s|$)\s*([\s\S]*)$/i, openMCP, 160, "請將查詢縮短至 160 字。");
  }
  if (mcpEnabled && admin === "true") {
    const panel = el("mcpAdminPanel"), form = el("mcpAdminForm"), reload = el("mcpAdminReload");
    const endpoint = el("mcpEndpoint"), auth = el("mcpAuth"), tool = el("mcpTool"), role = el("mcpRole");
    const enable = el("mcpEnable"), disable = el("mcpDisable"), status = el("mcpAdminStatus");
    const state = el("mcpAdminState"), audience = {user:"同工及全域管理員",admin:"僅全域管理員"};
    let revision, items = [], tested, generation = 0;
    const selected = () => items.find(item => item.id === tool.value);
    function reset() {
      generation++;
      items = [];
      revision = tested = undefined;
      reload.disabled = false;
      form.disabled = form.hidden = true;
      for (const select of [endpoint,auth,tool,role]) select.replaceChildren();
      status.textContent = state.textContent = "";
    }
    function updateActions() {
      const item = selected();
      enable.disabled = !item || item !== tested || (item.enabled && role.value === item.role) ||
        (item.minRole === "admin" && role.value !== "admin");
      disable.disabled = !item?.enabled;
    }
    function selectTool() {
      const item = selected();
      tested = undefined;
      status.textContent = "";
      role.replaceChildren();
      if (item.minRole === "user") role.add(new Option(audience.user,"user"));
      role.add(new Option(audience.admin,"admin"));
      role.value = item.role;
      state.textContent = (item.enabled ? "已啟用 · " + audience[item.role] : "未啟用") + " · 共用 Skill " + item.skill;
      enable.textContent = item.enabled ? "更新權限" : "啟用";
      updateActions();
    }
    function selectAuth(preferred) {
      tool.replaceChildren();
      for (const item of items) {
        if (item.endpoint === endpoint.value && item.auth === auth.value)
          tool.add(new Option(item.label + " · " + item.tool, item.id));
      }
      if (preferred) tool.value = preferred.id;
      selectTool();
    }
    function selectEndpoint(preferred) {
      auth.replaceChildren();
      for (const name of new Set(items.filter(i => i.endpoint === endpoint.value).map(i => i.auth)))
        auth.add(new Option(name, name));
      if (preferred) auth.value = preferred.auth;
      selectAuth(preferred);
    }
    function catalog(data, id) {
      if (!data.revision || !Array.isArray(data.items) ||
          new Set(data.items.map(i => i.id)).size !== data.items.length ||
          data.items.some(i => !Object.hasOwn(audience,i.minRole) || !Object.hasOwn(audience,i.role) ||
            (i.minRole === "admin" && i.role !== "admin") || typeof i.enabled !== "boolean"))
        throw Error();
      items = data.items;
      revision = data.revision;
      endpoint.replaceChildren();
      if (!items.length) {
        form.hidden = true;
        status.textContent = "目前沒有已核准的工具。";
        return;
      }
      for (const address of new Set(items.map(i => i.endpoint)))
        endpoint.add(new Option(address || "個人 OAuth（使用固定服務）",address));
      const preferred = items.find(i => i.id === id);
      if (preferred) endpoint.value = preferred.endpoint;
      selectEndpoint(preferred);
      form.hidden = false;
    }
    async function request(action) {
      if (expired || reload.disabled || !panel.open) return;
      const item = selected(), body = {};
      if (action) {
        if (!item || form.disabled) return;
        Object.assign(body,{revision,id:item.id,action});
        if (action === "enable") {
          if (enable.disabled) return;
          body.role = role.value;
        }
        if (action !== "test") {
          const change = action === "disable" ? "停用" : enable.textContent + "，開放對象為" + audience[body.role];
          if (!window.confirm("「" + item.label + "」" + item.tool + "\n" +
              (item.endpoint || "個人 OAuth") + " · " + item.auth + "\n確認" + change + "？")) return;
        }
      }
      const id = ++generation;
      tested = undefined;
      form.disabled = reload.disabled = true;
      status.textContent = "處理中…";
      try {
        const data = await post("/hhc/mcp/admin",body);
        if (id !== generation || !panel.open) return;
        if (action === "test") {
          if (data.tool !== item.tool || data.source !== (item.endpoint ? "remote" : "profile")) throw Error();
          tested = item;
          status.textContent = data.source === "remote" ? "已在遠端清單找到核准的唯讀工具，未執行查詢。" :
            "OAuth 設定檔檢查通過。尚未驗證個人授權或連線。";
        } else {
          catalog(data,item?.id);
          if (action) {
            const saved = selected();
            if (saved?.id !== item.id || saved.enabled !== (action === "enable") ||
                (saved.enabled && saved.role !== body.role)) throw Error();
            status.textContent = action === "disable" ? "已停用工具。" : "已更新工具權限。";
          }
        }
      } catch (error) {
        if (id !== generation || !panel.open) return;
        if (action === "test" && error.status !== 409)
          status.textContent = "測試未通過，請核對設定或重新載入。";
        else {
          reset();
          status.textContent = error.status === 409 ? "請重新載入，核對目錄與共用 Skill 是否仍可用。" : "無法確認結果，請重新載入。";
        }
      } finally {
        if (id === generation) {
          reload.disabled = false;
          form.disabled = form.hidden;
          updateActions();
        }
      }
    }
    endpoint.onchange = () => selectEndpoint();
    auth.onchange = () => selectAuth();
    tool.onchange = selectTool;
    role.onchange = updateActions;
    el("mcpTest").onclick = () => request("test");
    enable.onclick = () => request("enable");
    disable.onclick = () => request("disable");
    reload.onclick = () => request();
    el("mcpAdmin").hidden = false;
    el("mcpAdmin").onclick = () => { reset(); panel.showModal(); request(); };
    el("mcpAdminClose").onclick = () => panel.close();
    panel.onclose = () => { if (!panel.open) reset(); };
    session.signal.addEventListener("abort", reset);
    window.addEventListener("pagehide", reset);
  } else {
    el("mcpAdmin").remove();
    el("mcpAdminPanel").remove();
  }
  const lib = el("libraryPanel"), list = el("sharedList"), manager = admin === "true";
  // Template names are not native skill IDs. Only the publisher allocates an ID.
  const templates = [
    {
      name: "教會公告", description: "把活動資料整理成官網公告或 LINE 短訊。",
      content: "依指定管道撰寫繁體中文公告草稿。若未指定，提供官網版和 LINE 短版。\n先說明邀請對象與參加方式，再列日期、時間、地點、報名截止日及已確認的連結。保留正式活動名稱。\n缺漏或矛盾的資訊另列給同工確認，不填入猜測的網址、個人聯絡方式或未核定的承諾。不要代為發送。",
    },
    {
      name: "週報編輯", description: "整理本週消息、聚會時間與下週提醒，標出需要核對的內容。",
      content: "依提供的週報期別及原稿整理可供排版的短文。沿用原有欄目和正式事工名稱，同一活動合併重複資訊，依日期排序。\n逐項核對日期與星期、聚會時間、場地、報名截止日及經文出處。標出已過期或前後矛盾的項目，另列待確認清單，不擅自順延上期資料。",
    },
    {
      name: "會議紀錄", description: "從會議筆記整理決議、負責人、期限與待辦事項。",
      content: "以會議原稿為準，先列會議名稱與日期，再按議題分列已決議、仍在討論的提案及待確認事項。\n將已指派的工作整理成表格，欄位為工作、負責人、期限及目前狀態。未指定時寫「待確認」。保留重要分歧，附上原稿已有的時碼，避免把建議寫成決議。",
    },
    {
      name: "講道整理", description: "依逐字稿整理主題、經文、講道大綱與生活應用。",
      content: "依講道原稿歸納主題，按講員思路整理各段要點與應用，保留原稿已有的經文章節和時碼。\n區分講員原話、經文引文與編輯摘要。只引用原稿提供的文字，不自行補寫經文、見證或神學立場。聽不清楚的人名、章節及譯本另列待核對。",
    },
    {
      name: "代禱事項", description: "整理代禱主題與簡短禱告方向，保護當事人隱私。",
      content: "將已獲同意分享的事項分組，每項寫出代禱主題和一句禱告方向，語氣溫和，避免評斷或保證結果。\n省略姓名、聯絡方式、病歷及足以辨識當事人的細節。分享範圍不明時只提供概括主題，提醒同工先確認同意，不轉載私密原文。",
    },
    {
      name: "活動企劃", description: "規劃活動流程、人力分工、物資及備案。",
      content: "先整理活動目的、對象、規模、日期與已知限制，將已確認條件與規劃建議分開。\n依籌備、當天、善後列出流程、分工、物資、期限及待確認項目。指出時間或人力衝突並提供備案。預估金額要標明依據，不假設場地已預約、同工已答應或預算已核准。",
    },
    {
      name: "文字校對", description: "校正錯字、標點及台灣用語，保留原意與教會名稱。",
      content: "以台灣繁體中文校對，先交付可直接使用的修訂稿，再列重要修改與待核對項目。\n保留原有排版、語氣及神學含義，統一同一事工的用字。遇到人名、正式名稱、數字、日期、網址及經文引文有疑義時保留原文並標示，不自行另造事實。",
    },
  ];
  let selected;
  const say = msg => { el("libraryMsg").textContent = msg; };
  async function nativeSkill(path, value) {
    const response = await fetch("/api/v1/skills/" + path, {
      headers: { "X-Document-Session": tab, "Content-Type": "application/json" },
      method: value ? "POST" : "GET", body: value ? JSON.stringify(value) : undefined,
      redirect: "error", signal: session.signal, cache: "no-store",
    });
    if (!response.ok) throw Error("無法讀取技能");
    return response.json();
  }
  async function libraryRun(task) {
    if (el("libraryForm").disabled || expired) return;
    el("libraryForm").disabled = true;
    say("處理中…");
    try { await task(); }
    catch (e) {
      say(e.status === 409 ? "名稱重複或版本已更新。請重新開啟清單後確認。" : "無法完成。請重新開啟清單或登入後再試。");
    } finally { el("libraryForm").disabled = false; }
  }
  function fields(skill) {
    return {name: skill.name.replace(/^共用 · /, ""), description: skill.description || "", content: skill.content};
  }
  async function showSkill() {
    selected = null;
    el("skillDetails").hidden = true;
    const id = list.value;
    if (!id && !manager) { say("目前沒有已發布的共用技能。"); return; }
    const draft = manager && templates.find(t => t.name === id);
    if (id && !draft) {
      const skill = await nativeSkill("id/" + id);
      if (skill.id !== id || !skill.is_active || !skill.version_id || typeof skill.content !== "string") throw Error();
      selected = skill;
    }
    const form = selected ? fields(selected) : draft || {name:"",description:"",content:""};
    for (const [k,v] of Object.entries({sharedName:form.name,sharedDesc:form.description,sharedBody:form.content})) {
      el(k).value = v;
      el(k).readOnly = !manager || (!!draft && k === "sharedName");
    }
    el("publishSkill").hidden = !manager;
    el("publishSkill").textContent = selected ? "發布更新" : "發布";
    el("retireSkill").hidden = !manager || !selected;
    el("copySkill").hidden = !selected;
    el("skillDetails").hidden = false;
    say(draft ? "這是未發布的範本。請先核對用途與指令，再逐一發布。" : "");
  }
  async function reloadLibrary(id) {
    list.replaceChildren();
    el("skillDetails").hidden = true;
    const all = await nativeSkill("");
    for (const s of all) {
      if (/^hhc-shared-[a-z0-9_-]{24}$/.test(s.id) && s.is_active && s.name.startsWith("共用 · "))
        list.add(new Option(s.name, s.id));
    }
    if (manager) {
      list.add(new Option("＋ 建立共用技能", ""));
      for (const {name} of templates) {
        if (!all.some(s => s.name === "共用 · " + name))
          list.add(new Option("範本 · " + name, name));
      }
    }
    if (id) list.value = id;
    await showSkill();
  }
  el("library").onclick = () => {
    toggle(false);
    lib.showModal();
    libraryRun(() => reloadLibrary());
  };
  el("closeLibrary").onclick = () => lib.close();
  list.onchange = () => libraryRun(showSkill);
  el("copySkill").onclick = () => libraryRun(async () => {
    const {name,description,content} = fields(selected);
    const id = "copy-" + crypto.randomUUID();
    const copy = name + " · 私人 " + id.slice(5,11);
    await nativeSkill("create", {id,name:copy,description,is_active:true,access_grants:[],files:[{path:"SKILL.md",content}]});
    say("已建立「" + copy + "」。請到「我的 Skills」編輯。");
  });
  function publish(retire) {
    const data = retire ? fields(selected) : {name:el("sharedName").value.trim(),description:el("sharedDesc").value.trim(),content:el("sharedBody").value};
    if (!data.name || !data.content.trim() || new TextEncoder().encode(data.content).length > 32000) {
      say("請填寫名稱和指令。指令最多 32,000 位元組。"); return;
    }
    const verb = retire ? "下架" : "發布";
    if (!window.confirm(verb + "「" + data.name + "」？所有已獲准登入的同工都會受到影響。")) return;
    libraryRun(async () => {
      if (!selected && (await nativeSkill("")).some(s => s.name === "共用 · " + data.name)) {
        say("已有同名的共用技能，未發布。請重新開啟清單查看。");
        return;
      }
      const result = await post("/hhc/skills/publish", {...data, action:retire ? "retire" : selected ? "update" : "publish",
        id:selected?.id || "",version:selected?.version_id || "",confirm:true});
      await reloadLibrary(retire ? "" : result.id);
      say("已" + verb + "。重新整理聊天室即可更新技能清單。");
    });
  }
  el("publishSkill").onclick = () => publish(false);
  el("retireSkill").onclick = () => publish(true);
  el("skills").onclick = () => {
    toggle(false);
    window.open("/workspace/skills", "_blank", "noopener,noreferrer");
  };
  el("launcher").onclick = () => toggle(el("actions").hidden);
  el("actions").onclick = () => toggle(false);
  el("close").onclick = () => dialog.close();
  if (nas === "true") {
    el("nas").hidden = false;
    el("nas").onclick = () => {
      if (!expired) window.open("/hhc/nas", "_blank", "noopener,noreferrer");
    };
  }
  if (files === "true") {
    el("documents").onclick = () => {
      dialog.showModal();
      run(refresh, "讀取檔案中…");
    };
  } else el("documents").remove();
  if (admin === "true") {
    if (worker === "true") {
      const panel=el("splitPanel"), source=el("splitSource"), msg=el("splitMsg"), jobs=el("splitJobs");
      const confirm=el("splitConfirm"), preview=el("splitPreview"), reload=el("splitList");
      const states={queued:"等待領取",claimed:"已領取",running:"分檔中",completed:"已完成",failed:"失敗，請核對現場紀錄",unknown:"結果不明，請先核對現場紀錄",expired:"未啟動，請重新確認"};
      let pending;
      source.oninput=()=>{ pending=null; confirm.hidden=true; msg.textContent=""; };
      panel.onclose=()=>{ source.value=""; source.oninput(); jobs.replaceChildren(); };
      el("splitClose").onclick=()=>panel.close();
      el("split").hidden=false;
      el("split").onclick=()=>{ panel.showModal(); reload.click(); };
      reload.onclick=async()=>{
        reload.disabled=true;
        try {
          const rows=await post("/hhc/split",{action:"list"});
          if (!panel.open) return;
          jobs.textContent=rows.length?"":"尚無工作";
          for (const j of rows) {
            const row=document.createElement("p");
            row.textContent=new Date(j.created*1000).toLocaleString("zh-TW")+" · "+states[j.state]+
              (j.count?" · "+j.count+" 軌":"")+" · 素材 "+j.sourceId.slice(0,12)+" · 工作 "+j.jobId;
            jobs.append(row);
          }
        } catch { jobs.textContent="無法讀取紀錄，請重新整理。"; }
        finally { reload.disabled=false; }
      };
      preview.onclick=async()=>{
        source.oninput();
        const sourceId=source.value.trim();
        if (!/^[a-f0-9]{64}$/.test(sourceId)) { msg.textContent="請貼上完整的 64 位素材識別碼。"; return; }
        preview.disabled=true;
        try {
          const result=await post("/hhc/split",{action:"preview",sourceId});
          if (!panel.open || source.value.trim()!==sourceId) return;
          pending={action:"confirm",sourceId,ticket:result.ticket,until:result.until};
          msg.textContent="將送至 Laptop-audio 分檔，請核對素材識別碼並在兩分鐘內確認。"+sourceId;
          confirm.hidden=false;
        } catch { msg.textContent="無法預覽，請再試一次。"; }
        finally { preview.disabled=false; }
      };
      confirm.onclick=async()=>{
        const request=pending;
        source.oninput();
        if (!request || Date.now()>=request.until*1000) { msg.textContent="請重新預覽。"; return; }
        source.disabled=preview.disabled=true;
        try {
          const job=await post("/hhc/split",request);
          msg.textContent="工作編號 "+job.jobId+"。請重新整理查看進度。";
        } catch { msg.textContent="未確認派工結果，請先重新整理工作紀錄。"; }
        finally { source.disabled=preview.disabled=false; if (panel.open) reload.click(); }
      };
    }
    const usage = el("usagePanel"), view = el("usageBody");
    const money = n => "US$" + (n / 1e6).toLocaleString("en-US", {minimumFractionDigits:2, maximumFractionDigits:6});
    function showUsage(data) {
      view.replaceChildren();
      const {rows,caps,total,workloads} = data;
      const label = {translation:"網站翻譯",summary:"網站摘要",assistant:"後台建議",webui:"同工聊天與文件",line:"LINE 對話",embedding:"LINE 向量",recognition:"週報辨識",classification:"週報分類",evaluation:"離線評估"};
      const provider = {openai:"OpenAI",azure:"Azure OpenAI"};
      function add(parent,tag,text) {
        const child=document.createElement(tag);
        child.textContent=text;
        parent.append(child);
        return child;
      }
      const sum = (items,k) => items.reduce((s,r)=>s+r[k],0);
      const spent = items => sum(items,"charged")+sum(items,"held");
      add(view,"strong",data.month+" · 台北時間");
      const bars=add(view,"div","");
      bars.className="usageBars";
      function meter(title,items,limit) {
        const block=add(bars,"section","");
        const used=spent(items);
        add(block,"b", title);
        add(block,"div",money(used)+" / "+money(limit));
        const bar=add(block,"progress","");
        bar.max=limit;
        bar.value=used;
        bar.setAttribute("aria-label",title+" 已使用及預留");
        if(used>=limit*.8) add(block,"strong",used>=limit?"已達上限":"剩餘不超過 20%").className="warning";
      }
      meter("合計",rows,total);
      for(const p of ["openai","azure"]) meter(provider[p],rows.filter(r=>r.provider===p),caps[p]);
      add(view,"p","已結算 "+money(sum(rows,"charged"))+"，未結預留 "+money(sum(rows,"held"))+"。這是平台估算，供應商實際餘額請另行核對。");
      const unresolved=sum(rows.filter(r=>r.state==="unknown"),"attempts");
      if(unresolved) add(view,"p",unresolved+" 筆計費結果未明，請核帳後再操作。").className="warning";
      for(const [w,limits] of Object.entries(workloads)) {
        meter(label[w]||w,rows.filter(r=>r.workload===w),limits.cap);
        add(view,"small",(label[w]||w)+" 保留額度 · OpenAI "+money(limits.openai||0)+" / Azure "+money(limits.azure||0));
      }
      if(!Object.keys(workloads).length) add(view,"small","目前沒有設定用途保留額度。");
      if(!rows.length) { add(view,"p","本月還沒有使用紀錄。");return; }
      function breakdown(title,items,key) {
        if(!items.length) return;
        const groups=new Map();
        for(const item of items) {
          const k=key(item);
          if(!groups.has(k)) groups.set(k,[]);
          groups.get(k).push(item);
        }
        const table=add(view,"table","");
        add(table,"caption",title);
        const thead=add(table,"thead",""), head=add(thead,"tr","");
        for(const title of ["項目","次數","Tokens","估算含預留"]) add(head,"th",title).scope="col";
        const body=add(table,"tbody","");
        for(const [name,rs] of [...groups].sort((a,b)=>spent(b[1])-spent(a[1]))) {
          const row=add(body,"tr","");
          add(row,"th",name).scope="row";
          for(const value of [sum(rs,"attempts"),(sum(rs,"inputTokens")+sum(rs,"outputTokens")).toLocaleString(),money(spent(rs))]) add(row,"td",value);
        }
      }
      breakdown("服務用途",rows,r=>label[r.workload]||r.workload);
      breakdown("模型與部署",rows,r=>provider[r.provider]+" · "+r.model);
      breakdown("同工用量",rows.filter(r=>r.workload==="webui"),r=>r.actor||"未歸戶");
      add(view,"small","次數依供應商呼叫計算，含失敗與額度切換。同工以代碼區分，舊資料無法追溯至個人。");
    }
    el("usage").hidden=false;
    el("usage").onclick=()=>{usage.showModal();el("usageReload").click();};
    el("usageClose").onclick=()=>usage.close();
    usage.onclose=()=>view.replaceChildren();
    el("usageReload").onclick=async()=>{
      const button=el("usageReload");
      button.disabled=true;
      view.textContent="核對本月用量中…";
      try {
        const data=await post("/hhc/usage");
        if(usage.open && !expired) showUsage(data);
      } catch { view.textContent="無法載入用量，請稍後重新整理。"; }
      finally {button.disabled=false;}
    };
    const panel = el("policyPanel"), form = el("policyForm"), text = el("policyText");
    const note = msg => { el("policyMsg").textContent = msg; };
    const initial = () => {
      el("policyResult").hidden = true;
      el("policyResult").textContent = "";
    };
    let version, published, scope = "global";
    const picker = el("policyScope");
    const policyRequest = data => post("/hhc/policy", { ...data, scope });
    picker.onchange = () => {
      if (form.disabled || !discard()) { picker.value = scope; return; }
      scope = picker.value;
      version = published = text.value = el("policyQuestion").value = "";
      el("policyHistory").replaceChildren();
      changed();
      runPolicy(loadPolicy);
    };
    function changed() {
      const size = new TextEncoder().encode(text.value).length;
      el("policySize").textContent = size + " / 12000 位元組";
      el("policyPublish").disabled = !version || !text.value.trim() || size > 12000 || (version !== "initial" && text.value === published);
      initial();
    }
    const discard = () => !version || text.value === published || window.confirm("要捨棄目前的草稿嗎？");
    async function runPolicy(task) {
      if (expired || form.disabled) return;
      form.disabled = true;
      note("處理中…");
      try { await task(); }
      catch (e) {
        note(e.status === 409 ? "已有人更新，請先複製草稿，再重新載入比對。" : "操作未完成或結果不明，請重新載入確認。");
      } finally { form.disabled = false; }
    }
    async function loadPolicy() {
      const current = await policyRequest({action:"load"});
      const history = el("policyHistory");
      history.replaceChildren();
      for (const item of current.history || []) {
        const date = new Date(item.created_at * 1000).toLocaleString("zh-TW");
        history.add(new Option((item.id === current.version ? "使用中 · " : "") + date + " · " + item.id.slice(0,8),item.id));
      }
      history.add(new Option("內建版本", "initial"));
      version = current.version;
      text.value = current.text;
      published = text.value;
      changed();
      note(version === "initial" ? "目前使用內建版本。" : "使用中版本 " + version.slice(0,8) + (current.history ? "" : "，歷史版本暫時無法載入。"));
    }
    el("policy").hidden = false;
    el("policy").onclick = () => {
      picker.value = scope = "global";
      if (!reader) picker.querySelector('[value="nas"]')?.remove();
      panel.showModal();
      runPolicy(loadPolicy);
    };
    panel.oncancel = event => { if (form.disabled || !discard()) event.preventDefault(); };
    el("policyClose").onclick = () => { if (!form.disabled && discard()) panel.close(); };
    panel.onclose = () => {
      text.value = el("policyQuestion").value = "";
      el("policyHistory").replaceChildren();
      version = published = "";
      changed();
      initial();
    };
    text.oninput = changed;
    el("policyQuestion").oninput = initial;
    el("policyReload").onclick = () => { if (discard()) runPolicy(loadPolicy); };
    el("policyTest").onclick = () => {
      const question = el("policyQuestion").value.trim();
      if (!question || !text.value.trim()) return note("請填寫草稿及測試問題。");
      if (!window.confirm("將草稿和問題送交教會共用 AI 測試一次？不會發布。")) return;
      runPolicy(async () => {
        initial();
        const result = await policyRequest({action:"test",text:text.value,question,confirm:true});
        el("policyResult").textContent = result.answer;
        el("policyResult").hidden = false;
        note("測試完成，草稿尚未發布。");
      });
    };
    el("policyRestore").onclick = () => {
      if (discard()) runPolicy(async () => {
        const prev = await policyRequest({action:"history",version:el("policyHistory").value});
        text.value = prev.text;
        changed();
        note("已載入歷史版本，請核對草稿後再發布。");
      });
    };
    el("policyPublish").onclick = () => {
      if (!window.confirm("發布目前「" + picker.selectedOptions[0].textContent + "」，套用至所有同工的新請求？")) return;
      runPolicy(async () => {
        await policyRequest({action:"publish",text:text.value,version,confirm:true});
        await loadPolicy();
        note("已發布並核對版本 " + version.slice(0,8));
      });
    };
    window.hhcPost = post;
    suggestAdmin = async (id) => {
      const b = el("agent");
      if (b.disabled) return;
      b.disabled = true;
      try {
        if (!window.openHHCAgent)
          await new Promise((resolve, reject) => {
            const script = document.createElement("script");
            script.src = "/hhc/agent.js";
            script.onload = resolve;
            script.onerror = reject;
            document.head.append(script);
          });
        if (!expired) await window.openHHCAgent(id,session.signal);
      } catch {
        if (!expired) window.alert("無法開啟後台操作，請重新登入後再試。");
      } finally {
        b.disabled = false;
      }
    };
    el("agent").onclick = () => suggestAdmin();
  } else el("agent").remove();
  el("exit").onclick = async () => {
    try {
      await post("/hhc/logout");
      expire();
      if ("BroadcastChannel" in window) {
        const changes = new BroadcastChannel("hhc-session-ended");
        changes.postMessage("logout");
        changes.close();
      }
      location.replace("/");
    } catch {
      if (!expired) window.alert("尚未完成登出，請再試一次。");
    }
  };
  if ("BroadcastChannel" in window) {
    const changes = new BroadcastChannel("hhc-session-ended");
    changes.onmessage = event => {
      if (event.data === "logout") expire();
    };
    session.signal.addEventListener("abort", () => changes.close());
  }
  // A visible, recently used tab may ask Account for a new authorization.
  // Heartbeats alone must not keep an unattended browser signed in.
  let activeAt = Date.now();
  for (const event of ["pointerdown", "keydown", "wheel", "touchstart"])
    window.addEventListener(event, e => {
      if (e.isTrusted && !document.hidden) activeAt = Date.now();
    }, { capture: true, passive: true, signal: session.signal });
  function renew(address) {
    const url = new URL(address);
    if (url.origin !== "https://account.alive.org.tw" ||
        url.pathname !== "/api/account/v1/oauth/authorize" ||
        url.searchParams.get("prompt") !== "none" ||
        url.searchParams.get("client_id") !== "hhc-webui" ||
        url.searchParams.get("redirect_uri") !== location.origin + "/hhc/callback")
      throw Error("無法確認登入來源");
    const frame = document.createElement("iframe");
    frame.hidden = true;
    frame.referrerPolicy = "no-referrer";
    frame.src = url.href;
    document.body.append(frame);
    // The callback returns 204. No document or token is read from the frame.
    const remove = () => {
      frame.remove();
      session.signal.removeEventListener("abort", remove);
    };
    session.signal.addEventListener("abort", remove);
    setTimeout(remove, 45000);
  }
  let epoch = 0;
  async function verify() {
    if (expired) return;
    const current = ++epoch;
    if (document.hidden) {
      document.body.style.visibility = "hidden";
      return;
    }
    try {
      const recent = Date.now() - activeAt < 10 * 60 * 1000;
      const { authorize } = await post("/hhc/check", "", recent ? "renew" : "");
      if (authorize && !document.hidden) renew(authorize);
      if (current === epoch && !expired)
        document.body.style.visibility = "visible";
    } catch {
      expire();
    }
  }
  document.addEventListener("visibilitychange", verify);
  window.addEventListener("pagehide", () => {
    document.body.style.visibility = "hidden";
  });
  setInterval(() => {
    if (!document.hidden) verify();
  }, 30000);
  window.addEventListener("pageshow", (e) => {
    if (e.persisted) location.reload();
  });
  const reader = /*nas-reader*/null;
  if (nas === "true" && reader) {
    const button = el("nasChat");
    const panel = document.createElement("dialog");
    panel.setAttribute("aria-label", "NAS 搜尋與問答");
    panel.innerHTML = '<header><strong>NAS 搜尋與問答</strong><button>關閉並結束</button></header><div></div>';
    panel.querySelector("button").onclick = () => panel.close();
    root.append(panel);
    const view = panel.querySelector("div").attachShadow({mode:"closed"});
    view.innerHTML = reader[0];
    const open = reader[1](view, tab, panel, session.signal);
    if (open) {
      suggestNAS = query => {
        open(query);
        if (!panel.open && !expired) window.alert("NAS 搜尋目前無法使用，請重新登入。");
      };
      button.hidden = false;
      button.onclick = () => open("");
      chatCommand(panel, /^(?:\/nas(?=\s|$)|(?:請)?(?:幫我)?(?:找一下|搜尋|查找|找)\s*nas(?=[\s：:]|$)[：:]?)\s*([\s\S]*)$/i,
        open, 128, "請縮短 NAS 檔名關鍵字。");
      button.addEventListener("nas-search", e => {
        if (typeof e.detail === "string" && e.detail.length <= 128) open(e.detail);
      });
    }
  }
})();
