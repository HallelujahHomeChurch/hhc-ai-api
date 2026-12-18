// Same-origin extension of the authenticated WebUI shell. No chat transcript,
// browser storage, provider key or business bearer is exposed by this module.
(() => {
  "use strict";
  const { session: tab, admin, files } = document.currentScript.dataset;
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
#actions{padding:6px;right:70px;display:grid;gap:6px}
#actions[hidden]{display:none}
#launcher{writing-mode:vertical-rl;letter-spacing:2px;padding:12px 6px}
#exit{color:#843d30}
@media(max-width:520px){#launcher{right:0}#actions{right:46px}}
</style>
<button id="launcher" aria-expanded="false" aria-controls="actions">同工工具</button>
<nav id="actions" hidden aria-label="同工工具">
<button id="skills">我的 Skills</button>
<button id="documents">私人文件</button>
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
</main></dialog>`;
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
      !/^\/hhc\/(?:files\/[a-z]+|agent\/[a-z-]+|check|logout)$/.test(path)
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
  el("skills").onclick = () => {
    toggle(false);
    window.open("/workspace/skills", "_blank", "noopener,noreferrer");
  };
  el("launcher").onclick = () => toggle(el("actions").hidden);
  el("actions").onclick = () => toggle(false);
  el("close").onclick = () => dialog.close();
  if (files === "true") {
    el("documents").onclick = () => {
      dialog.showModal();
      run(refresh, "讀取檔案中…");
    };
  } else el("documents").remove();
  if (admin === "true") {
    window.hhcPost = post;
    el("agent").onclick = async () => {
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
        if (!expired) await window.openHHCAgent();
      } catch {
        if (!expired) window.alert("無法開啟後台操作，請重新登入後再試。");
      } finally {
        b.disabled = false;
      }
    };
  } else el("agent").remove();
  el("exit").onclick = async () => {
    try {
      await post("/hhc/logout");
      expire();
    } catch {
      if (!expired) window.alert("尚未完成登出，請再試一次。");
    }
  };
  let epoch = 0;
  async function verify() {
    if (expired) return;
    const current = ++epoch;
    if (document.hidden) {
      document.body.style.visibility = "hidden";
      return;
    }
    try {
      await post("/hhc/check");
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
})();
