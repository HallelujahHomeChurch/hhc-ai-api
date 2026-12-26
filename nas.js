function initNASReader(scope, binding, panel, signal) {
  "use strict";
  const $ = id => scope.getElementById(id);
  const status = (text, error = false) => {
    $("status").textContent = text;
    $("status").classList.toggle("error", error);
  };
  if (self !== top || !window.isSecureContext || !crypto.randomUUID ||
      navigator.serviceWorker?.controller || !/^[a-f0-9]{64}$/.test(binding)) {
    status("此環境無法安全登入，請在獨立的安全瀏覽器視窗重新開啟。", true);
    return;
  }

  const root = $("root");
  const topic = $("topic"), suggestions = $("suggestions");
  if (root) {
    const hints = JSON.parse(suggestions.dataset.hints) || {};
    const options = Array.from(root.options).slice(1);
    topic.oninput = () => {
      suggestions.replaceChildren();
      root.value = "";
      $("query").value = topic.value.trim();
      const key = topic.value.normalize("NFKC").toLowerCase().replaceAll("周報","週報").trim();
      if (!key) return;
      const ids = new Set();
      for (const [i,opt] of options.entries())
        if (key.includes(opt.text.toLowerCase())) ids.add(i);
      for (const term of Object.keys(hints).sort((a,b) => b.length-a.length))
        if (key.includes(term)) for (const i of hints[term]) ids.add(i);
      if (!ids.size) suggestions.textContent = "沒有符合的主題，仍可自行選擇資料夾。";
      for (const i of ids) {
        const button = document.createElement("button");
        button.type = "button";
        button.textContent = options[i].text;
        button.onclick = () => { root.value = options[i].value; $("enter").focus(); };
        suggestions.append(button);
      }
    };
  }
  let current = null, closed = false, visibility = 0;
  const request = async (s, op, data = {}) => {
    const timeout = new AbortController();
    const timer = setTimeout(() => timeout.abort(), op === "read" || op === "ask" ? 95000 : 30000);
    const stop = () => timeout.abort();
    if (op !== "logout") s.controller.signal.addEventListener("abort", stop);
    try {
      const r = await fetch("/hhc/nas/" + op, {
        method:"POST", mode:"same-origin", credentials:"same-origin", cache:"no-store",
        redirect:"error", referrerPolicy:"no-referrer", signal:timeout.signal,
        keepalive:op === "logout",
        headers:{"Content-Type":"application/json", "X-Document-Session":binding},
        body:JSON.stringify({tab:s.tab, ...data}),
      });
      if (!r.ok) throw r.status;
      return await r.json();
    } finally {
      clearTimeout(timer);
      s.controller.signal.removeEventListener("abort", stop);
    }
  };
  let preview = "", timer;
  function clearAsk() {
    clearTimeout(timer);
    preview = "";
    if ($("ask")) {
      $("ask").hidden = true;
      $("ask").reset();
      $("submit").disabled = true;
    }
  }
  function clearText() {
    clearAsk();
    if ($("answer")) {
      $("answer").hidden = true;
      $("answer").textContent = "";
    }
    $("preview").hidden = true;
    $("title").textContent = $("content").textContent = "";
  }
  function clearFiles() {
    clearText();
    $("results").replaceChildren();
  }
  function reset(message, fatal = false) {
    const s = current;
    current = null;
    if (s) {
      clearTimeout(s.timer);
      s.controller.abort();
    }
    clearFiles();
    $("search").reset();
    $("login").reset();
    suggestions?.replaceChildren();
    $("session").textContent = "";
    $("reader").classList.add("login");
    $("welcome").hidden = false;
    $("library").hidden = true;
    $("login").hidden = fatal;
    $("find").disabled = $("query").disabled = false;
    $("dismiss").disabled = false;
    $("enter").disabled = false;
    if (root) root.disabled = false;
    closed = fatal;
    status(message, fatal);
    const stamp = visibility;
    if (s) request(s, "logout").catch(() => {
      if (!current && !closed && stamp === visibility)
        status("已清除此頁內容，未能確認伺服器登出。請勿共用此裝置。", true);
    });
  }
  function fail(s, code) {
    if (s !== current) return;
    if (code === 403) return reset("同工登入已失效，請回聊天室重新登入。", true);
    if (!s.expires || code === 401) {
      reset("");
      status(code === 429 ? "嘗試次數過多，請稍後再試。" :
        s.expires ? "NAS 登入已失效，請重新登入。" :
        root ? "無法開啟資料夾，請稍後再試。" : "NAS 登入未完成。請確認帳號、密碼、驗證碼及連線。", true);
      return;
    }
    clearFiles();
    status(code === 429 ? "目前忙碌，請稍後重新搜尋。" :
      code === 400 ? "請確認關鍵字或重新搜尋。" :
      root && code === 503 ? "無法確認檔案資訊或讀取文件。請稍後重新搜尋。" :
      "無法完成操作。請重新搜尋並確認檔案權限與格式。", true);
  }
  function setExpiry(s, expires) {
    if (!Number.isSafeInteger(expires)) throw Error();
    const remaining = Math.min(600000, expires * 1000 - Date.now());
    if (remaining <= 0) throw 401;
    s.expires = expires;
    s.timer = setTimeout(() => {
      if (current === s) reset("本次 NAS 登入已到期，請重新登入。");
    }, remaining);
    $("session").textContent = "本次登入將於 " +
      new Date(expires * 1000).toLocaleTimeString("zh-TW") + " 結束。";
  }
  $("login").onsubmit = async e => {
    e.preventDefault();
    if (current || closed || document.hidden) return;
    const s = current = {tab:crypto.randomUUID(), controller:new AbortController()};
    $("enter").disabled = true;
    if (root) { s.root = root.value; root.disabled = true; }
    status("正在登入 NAS…");
    try {
      const login = request(s, "login", root ? {root:s.root} : {
        account:$("account").value.trim(), password:$("password").value, otp:$("otp").value.trim(),
      });
      if (!root) $("password").value = $("otp").value = "";
      const response = await login;
      if (current !== s) return;
      setExpiry(s, response.expires);
      if (root) $("session").textContent = s.root.slice(1) + " · 唯讀 · " + $("session").textContent;
      $("login").reset();
      $("welcome").hidden = true;
      $("reader").classList.remove("login");
      $("library").hidden = false;
      status("已登入。預覽內容只顯示在此分頁。");
      $("query").focus();
    } catch (code) { fail(s, code); }
  };
  async function run(op, args, show) {
    const s = current;
    if (!s?.expires || s.busy || document.hidden) return;
    s.busy = true;
    $("find").disabled = $("query").disabled = true;
    for (const b of $("results").querySelectorAll("button")) b.disabled = true;
    if (op === "ask") {
      clearAsk();
      $("dismiss").disabled = true;
      status("正在請 Luna 讀取本次預覽…");
    } else {
      clearText();
      status(op === "read" ? "正在讀取並擷取文字…" : "正在搜尋…");
    }
    try {
      const response = await request(s, op, args);
      if (s !== current) return;
      if (s.expires * 1000 <= Date.now()) throw 401;
      show(response);
    } catch (code) {
      if (op === "ask" && s === current && code !== 401 && code !== 403) {
        status("本次問答未完成，沒有自動重試。請重新搜尋並選取文件。", true);
      } else fail(s, code);
    } finally {
      s.busy = false;
      if (!current || current === s) {
        $("dismiss").disabled = false;
        $("find").disabled = $("query").disabled = false;
        for (const b of $("results").querySelectorAll("button")) b.disabled = false;
      }
    }
  }
  $("search").onsubmit = e => {
    e.preventDefault();
    const query = $("query").value.trim();
    if (current?.busy) return;
    clearFiles();
    if (!query) return status("請輸入檔名關鍵字。", true);
    run("search", {query}, ({files}) => {
      if (!Array.isArray(files) || files.length > 50) throw Error();
      for (const file of files) {
        const row = document.createElement("li"), button = document.createElement("button");
        const meta = document.createElement("small");
        button.type = "button";
        button.textContent = file.name;
        meta.textContent = Math.ceil(file.size / 1024) + " KiB · " +
          new Date(file.modified * 1000).toLocaleString("zh-TW") + " · 讀取文字";
        button.append(meta);
        button.onclick = () => {
          button.onclick = null;
          meta.textContent = "已選取，再次讀取請重新搜尋";
          button.setAttribute("aria-disabled","true");
          run("read", {handle:file.handle}, ({text, preview:id}) => {
            if (typeof text !== "string" || !text.trim()) throw Error();
            $("title").textContent = file.name;
            $("content").textContent = text;
            $("preview").hidden = false;
            if (root && id) {
              preview = id;
              $("ask").hidden = false;
              timer = setTimeout(() => {
                clearAsk();
                status("確認期限已過。如需提問，請重新搜尋並選取文件。");
              }, 120000);
            }
            status("文字擷取完成。");
            $("title").focus();
          });
        };
        row.append(button);
        $("results").append(row);
      }
      status(files.length ? "找到 " + files.length + " 份可預覽文件。點選檔案讀取。" :
        "沒有符合的文件。可改用較短的關鍵字，或確認檔案格式和權限。");
    });
  };
  if ($("ask")) {
    $("consent").onchange = () => { $("submit").disabled = !$("consent").checked; };
    $("prompt").oninput = () => {
      $("consent").checked = false;
      $("submit").disabled = true;
    };
    $("ask").onsubmit = e => {
      e.preventDefault();
      if (!preview || !$("consent").checked || !document.hasFocus() || $("reader").hidden) return;
      const question = $("prompt").value.trim();
      if (!question) return status("請輸入問題。", true);
      run("ask", {preview, question, confirm:"send"}, ({answer}) => {
        if (typeof answer !== "string" || !answer.trim()) throw Error();
        $("answer").textContent = answer;
        $("answer").hidden = false;
        $("answer").focus();
        status("Luna 已回覆，請對照下方原文確認。");
      });
    };
  }
  $("dismiss").onclick = () => {
    const s = current;
    if (s && preview) request(s, "dismiss", {preview}).catch(code => {
      if (code === 401 || code === 403) fail(s, code);
    });
    clearText();
    status("");
    $("query").focus();
  };
  $("leave").onclick = () => reset("已清除此分頁的 NAS 登入與預覽。");
  async function verify() {
    if (panel && !panel.open) return;
    const epoch = ++visibility, s = current;
    if (document.hidden || !document.hasFocus()) return conceal();
    if (closed) {
      $("reader").hidden = false;
      return;
    }
    if (!s && $("reader").hidden) {
      try {
        const r = await fetch("/hhc/check", {
          method:"POST", mode:"same-origin", credentials:"same-origin", cache:"no-store",
          redirect:"error", headers:{"Content-Type":"application/json","X-Document-Session":binding},
          body:"{}", signal:AbortSignal.timeout(10000)
        });
        if (!r.ok) throw Error();
      } catch {
        if (epoch === visibility) reset("請回聊天室重新登入。", true);
      }
    }
    if (s?.expires) {
      try {
        const r = await request(s, "check");
        if (r.expires !== s.expires || Date.now() >= 1000 * s.expires) throw 401;
      } catch (code) {
        if (s === current && epoch === visibility)
          reset("無法確認登入狀態，已清除內容。請重新登入。", code === 403);
      }
    }
    if (epoch === visibility && !document.hidden && document.hasFocus()) $("reader").hidden = false;
  }
  function conceal() {
    if (panel && !panel.open) return;
    ++visibility;
    $("reader").hidden = true;
    $("login").reset();
    if ($("consent")) {
      $("consent").checked = false;
      $("submit").disabled = true;
    }
    if (current && !current.expires) reset("已取消尚未完成的登入，請重新登入。");
  }
  window.addEventListener("blur", conceal);
  window.addEventListener("focus", verify);
  if ("BroadcastChannel" in window) {
    const changes = new BroadcastChannel("hhc-session-ended");
    changes.onmessage = () => {
      ++visibility;
      reset("同工登入狀態已變更，請回聊天室重新登入。", true);
      if (!document.hidden && document.hasFocus()) $("reader").hidden = false;
    };
  }
  document.addEventListener("visibilitychange", verify);
  window.addEventListener("pagehide", () => {
    $("reader").hidden = true;
    reset("", true);
  });
  window.addEventListener("pageshow", e => { if (e.persisted) location.reload(); });
  setInterval(() => { if (!document.hidden && current?.expires && !$("reader").hidden) verify(); }, 30000);
  $("login").hidden = false;
  status("");
  if (panel) {
    for (const key of ["keydown", "keyup", "input", "paste", "submit"])
      panel.addEventListener(key, event => event.stopPropagation());
    panel.addEventListener("close", () => reset("", closed));
    signal.addEventListener("abort", () => {
      reset("", true);
      panel.close();
    }, {once:true});
    return query => {
      if (closed || panel.open || signal.aborted) return;
      $("reader").hidden = false;
      topic.value = query;
      topic.oninput();
      panel.showModal();
      (query ? root : topic).focus();
    };
  }
}
