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
    const response = send(request ? input : url.href, {
      ...init, headers, credentials: "same-origin", redirect: "error"
    });
    if (url.pathname === "/api/v1/auths/signout" && (init?.method ?? input.method) === "POST")
      response.then(res => res.ok && window.dispatchEvent(new Event("hhc-native-signout")), () => {});
    return response;
  };
})();
