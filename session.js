// Install before Open WebUI captures fetch. Browser mode has no native bearer.
// The page binding prevents a stale tab writing under a newer Account cookie.
(() => {
  "use strict";
  const tab = document.currentScript.dataset.session;
  if (!/^[0-9a-f]{64}$/.test(tab) || window.top !== window.self) return;
  // The pinned v0.14.2 host constructs its opaque Pyodide frame via srcdoc.
  // Narrow this frame only. A document-wide policy would break Account renewal.
  if (window.HTMLIFrameElement) {
    const proto = window.HTMLIFrameElement.prototype;
    const srcdoc = Object.getOwnPropertyDescriptor(proto, "srcdoc");
    const runtime = location.origin + "/pyodide/";
    const csp = "default-src 'none'; base-uri 'none'; form-action 'none'; " +
      "script-src 'unsafe-inline' 'unsafe-eval' " + runtime + "; connect-src " + runtime;
    Object.defineProperty(proto, "srcdoc", { ...srcdoc, set(value) {
      if (this.title === "pyodide-sandbox") {
        if (this.getAttribute("sandbox") !== "allow-scripts" ||
            typeof value !== "string" || !value.startsWith("<!doctype html><html><head>"))
          throw new Error("Unexpected Pyodide frame");
        value = value.replace("<head>", '<head><meta http-equiv="Content-Security-Policy" content="' + csp + '">');
      }
      return srcdoc.set.call(this, value);
    }});
  }
  // Engine.IO uses XHR by default, including on a reconnect with a new sid.
  const poll = "/ws/socket.io/";
  const open = XMLHttpRequest.prototype.open;
  XMLHttpRequest.prototype.open = function (method, input, ...args) {
    const url = new URL(input, document.baseURI);
    const result = open.call(this, method, url.href, ...args);
    if (url.origin === location.origin && url.pathname === poll)
      this.setRequestHeader("X-Document-Session", tab);
    return result;
  };
  const send = window.fetch.bind(window);
  window.fetch = (input, init) => {
    const request = input instanceof Request;
    const url = new URL(request ? input.url : input, document.baseURI);
    if (url.origin !== location.origin || (url.pathname !== poll && !url.pathname.startsWith("/api/")))
      return send(input, init);
    // Upstream encodes the separators. The edge rejects encoded paths.
    if (!request && /^\/api\/v1\/chats\/(?:temporary|local)%3A[\w-]+(?:%3A[a-f0-9-]+)?\/runs\/(?:cancel|resume)$/.test(url.pathname))
      url.pathname = url.pathname.replaceAll("%3A", ":");
    const headers = new Headers(init?.headers ?? (request ? input.headers : undefined));
    headers.set("X-Document-Session", tab);
    if (/^\/api\/v1\/automations\/[a-f0-9-]{36}\/(toggle|run)$/.test(url.pathname) && init?.method === "POST") {
      return (async () => {
        const manual = url.pathname.endsWith("/run");
        const current = await window.fetch(url.pathname.slice(0, manual ? -4 : -7));
        if (!current.ok) return current;
        const item = await current.json();
        if (manual) {
          if (!item.is_active || init.body) return Response.json({detail: "請先啟用排程，立即執行僅支援已儲存的提示詞。"}, {status:409});
          headers.set("X-HHC-Automation-Mode", "run");
          headers.set("X-HHC-Automation-Version", item.revision);
          return send(url.href, {...init, headers, credentials:"same-origin", redirect:"error"});
        }
        if (!item.is_active && !window.confirm("啟用「" + item.name + "」？登出後仍會按排程執行，使用教會共用額度。每次產生新的私人聊天。\n" +
          item.data.action.model_id + " · " + item.data.triggers[0].rrule + "\n" + item.data.action.prompt))
          return Response.json({detail: "已取消啟用"}, {status:409});
        if (!item.is_active && window.confirm("允許此排程視需要搜尋公開網頁嗎？搜尋關鍵字會送往外部服務。取消則只執行提示詞及已選的 Skill。"))
          headers.set("X-HHC-Automation-Web", "yes");
        headers.set("X-HHC-Automation-Mode", item.is_active ? "pause" : "enable");
        headers.set("X-HHC-Automation-Version", item.revision);
        return send(url.href, {...init, headers, credentials:"same-origin", redirect:"error"});
      })();
    }
    const response = send(request ? input : url.href, {
      ...init, headers, credentials: "same-origin", redirect: "error"
    });
    if (/^\/api\/v1\/automations\/(?:create|[a-f0-9-]{36}\/update)$/.test(url.pathname) && init?.method === "POST")
      response.then(res => res.ok && window.alert("已儲存為暫停。請在排程頁面開啟這項排程，確認執行內容及公開搜尋權限。"), () => {});
    if (url.pathname === "/api/v1/auths/signout" && (init?.method ?? input.method) === "POST")
      response.then(res => res.ok && window.dispatchEvent(new Event("hhc-native-signout")), () => {});
    return response;
  };
})();
