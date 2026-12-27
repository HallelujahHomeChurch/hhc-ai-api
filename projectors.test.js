const { test } = require("node:test");
const assert = require("node:assert/strict");
const vm = require("node:vm");
const fs = require("node:fs");
const { setImmediate: tick } = require("node:timers/promises");

function workspace(admin, replies, worker = true) {
  const form = {}, actions = [];
  const root = {
    querySelector() { return {}; },
    getElementById(id) {
      return form[id] ??= {
        showModal() { this.open = true; },
        close() { this.open = false; this.onclose(); },
        remove() {}, setAttribute() {},
      };
    },
  };
  const document = {
    currentScript: { dataset: { session: "fixture", admin: String(admin), worker: String(worker) } },
    createElement: () => ({ attachShadow: () => root }),
    body: { append() {} }, addEventListener() {},
  };
  const fetch = async (path, options) => {
    actions.push([path, options.headers["X-Document-Session"], JSON.parse(options.body)]);
    return { ok: true, json: async () => replies.shift() };
  };
  vm.runInNewContext(fs.readFileSync("workspace.js", "utf8"), {
    window: { addEventListener() {} }, document, fetch, AbortController, AbortSignal,
    TextEncoder, setInterval() {}, setTimeout: setImmediate,
  });
  return { form, actions };
}

test("explicit read only for both roles, audio stays admin only", async () => {
  assert.equal(workspace(true, [], false).form.projectors, undefined);
  for (const admin of [false, true]) {
    const { form, actions } = workspace(admin, [
      { state: "waiting" }, { state: "ready", observed: 1735689600, l200: "standby", l635: "mismatch" },
    ]);
    assert.equal(form.projectors.hidden, false);
    assert.equal(!!form.split?.onclick, admin);
    form.projectors.onclick();
    assert.deepEqual(actions, []);
    const pending = form.projectorRead.onclick();
    assert.equal(form.projectorRead.disabled, true);
    await form.projectorRead.onclick();
    await pending;
    assert.deepEqual(actions, ["refresh", "status"].map(action => ["/hhc/projectors", "fixture", { action }]));
    assert.equal(form.projectorLeft.textContent, "待機");
    assert.match(form.projectorCenter.textContent, /無法確認.*位址與設備不符/);
    assert.match(form.projectorMsg.textContent, /台北.*2025.*08:00:00/);
    assert.equal(form.projectorRead.disabled, false);
  }
});

test("timeout, invalid states and closing while waiting", async () => {
  const { form, actions } = workspace(false, [
    { state: "expired" }, { state: "ready", observed: 1, l200: "on", l635: "unknown" },
    { state: "waiting" },
  ]);
  form.projectors.onclick();
  await form.projectorRead.onclick();
  assert.match(form.projectorMsg.textContent, /逾時/);
  assert.equal(form.projectorLeft.textContent, "無法確認");
  await form.projectorRead.onclick();
  assert.equal(form.projectorLeft.textContent, "開機");
  assert.equal(form.projectorCenter.textContent, "無法確認");
  const pending = form.projectorRead.onclick();
  await tick();
  form.projectorClose.onclick();
  await pending;
  assert.equal(actions.length, 3);
  assert.equal(form.projectorMsg.textContent, "");
  assert.equal(form.projectorLeft.textContent, "尚未查詢");
});
