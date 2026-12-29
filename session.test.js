const { test } = require("node:test");
const assert = require("node:assert/strict");
const vm = require("node:vm");
const fs = require("node:fs");

const origin = "https://example.invalid";
const session = "b".repeat(64);
class XMLHttpRequest {
  open() { this.headers = new Headers(); }
  setRequestHeader(k,v) { this.headers.set(k,v); }
}
const window = { fetch: (input, init) => ({ input, init }) };
const document = { baseURI: origin, currentScript: { dataset: { session } } };
vm.runInNewContext(fs.readFileSync("session.js", "utf8"), {
  window, XMLHttpRequest, location: { origin }, document, URL, Request, Headers
});
test("bind native requests only on this origin", () => {
  const init = { method: "POST", body: "{}", headers: { "Content-Type": "application/json" } };
  for (const url of ["/hhc/check", "https://other.invalid/api/chat", "/other/"]) {
    assert.equal(window.fetch(url, init).init, init);
  }
  const bound = window.fetch("/api/v1/auths/sessions/refresh/browser", init).init;
  assert.equal(bound.headers.get("X-Document-Session"), session);
  assert.equal(bound.headers.get("Content-Type"), "application/json");
  assert.equal(bound.redirect, "error");
  assert.equal(bound.body, "{}");
  const req = new Request(origin + "/api/chat/completions", {headers: { Authorization: "Bearer stale" }});
  assert.equal(window.fetch(req).init.headers.get("Authorization"), "Bearer stale");
});
test("normalize only ephemeral run separators", () => {
  const url = "/api/v1/chats/temporary%3Aabc%3A123/runs/resume";
  assert.equal(window.fetch(url).input, origin + url.replaceAll("%3A", ":"));
  for (const s of [url + "/admin", url.replace("abc", "%2f")]) {
    assert.equal(window.fetch(s).input, origin + s);
  }
});

test("bind Engine.IO handshakes on both browser transports", () => {
  const xhr = new XMLHttpRequest();
  const path = "/ws/socket.io/?transport=polling&EIO=4";
  xhr.open("GET", path, true);
  assert.equal(xhr.headers.get("X-Document-Session"), session);
  xhr.open("GET", "https://other.invalid" + path);
  assert.equal(xhr.headers.has("X-Document-Session"), false);
  assert.equal(window.fetch(path).init.headers.get("X-Document-Session"), session);
});

test("schedule toggle requires explicit owner consent, optional web, and the current revision", async () => {
  const path = "/api/v1/automations/11111111-1111-4111-8111-111111111111/toggle";
  for (const [active, choices, mode, web] of [
    [false, [false], null, null], [false, [true, false], "enable", null],
    [false, [true, true], "enable", "yes"], [true, [], "pause", null]
  ]) {
    const calls = [];
    const browser = {
      confirm() { assert.ok(choices.length); return choices.shift(); },
      async fetch(url, options) {
        calls.push({url, headers:options.headers});
        return Response.json({name:"Test", is_active:active, revision:"rev", data:{
          action:{model_id:"hhc-chat",prompt:"test"}, triggers:[{rrule:"FREQ=DAILY"}]
        }});
      }
    };
    vm.runInNewContext(fs.readFileSync("session.js", "utf8"), {
      window:browser, XMLHttpRequest:class extends XMLHttpRequest {}, location:{origin},
      document, URL, Request, Headers, Response
    });
    const res = await browser.fetch(path, {method:"POST"});
    assert.equal(calls[0].url, origin+path.slice(0,-7));
    assert.equal(choices.length, 0);
    assert.equal(res.status, mode ? 200 : 409);
    assert.equal(calls.length, mode ? 2 : 1);
    if (mode) {
      const {headers} = calls[1];
      assert.equal(headers.get("X-Document-Session"),session);
      assert.equal(headers.get("X-HHC-Automation-Mode"),mode);
      assert.equal(headers.get("X-HHC-Automation-Web"),web);
      assert.equal(headers.get("X-HHC-Automation-Version"),"rev");
    }
  }
});

test("manual schedule trigger sends only a revision-bound active run", async () => {
  const path = "/api/v1/automations/11111111-1111-4111-8111-111111111111/run";
  for (const [active, body, allowed] of [[false, undefined, false], [true, "{}", false], [true, undefined, true]]) {
    const calls = [];
    const browser = { async fetch(url, options) {
      calls.push({url, headers: options.headers});
      return Response.json({is_active:active, revision:"rev"});
    }};
    vm.runInNewContext(fs.readFileSync("session.js", "utf8"), {
      window:browser, XMLHttpRequest:class extends XMLHttpRequest {}, location:{origin},
      document, URL, Request, Headers, Response
    });
    const res = await browser.fetch(path, {method:"POST",body});
    assert.equal(calls[0].url,origin+path.slice(0,-4));
    assert.equal(calls.length,allowed ? 2 : 1);
    assert.equal(res.status,allowed ? 200 : 409);
    if (allowed) {
      assert.equal(calls[1].headers.get("X-HHC-Automation-Mode"),"run");
      assert.equal(calls[1].headers.get("X-HHC-Automation-Version"),"rev");
    }
  }
});
