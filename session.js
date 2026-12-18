// Install before Open WebUI captures fetch. Browser mode has no native bearer.
// The page binding prevents a stale tab writing under a newer Account cookie.
(() => {
  "use strict";
  const tab = document.currentScript.dataset.session;
  if (!/^[0-9a-f]{64}$/.test(tab) || window.top !== window.self) return;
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
    return send(request ? input : url.href, {
      ...init, headers, credentials: "same-origin", redirect: "error"
    });
  };
})();
