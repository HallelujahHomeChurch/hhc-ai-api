const { test } = require("node:test");
const assert = require("node:assert/strict");
const vm = require("node:vm");
const fs = require("node:fs");
const { setImmediate: tick } = require("node:timers/promises");

const names = ["教會公告", "週報編輯", "會議紀錄", "講道整理", "代禱事項", "活動企劃", "文字校對"];

async function openLibrary(admin, saved = []) {
  const form = {}, posted = [];
  const root = {
    querySelector() { return {}; },
    getElementById(id) {
      return form[id] ??= { remove() {}, showModal() {}, setAttribute() {} };
    },
  };
  const list = form.sharedList = {
    replaceChildren() { this.options = []; this.value = ""; },
    add(option) { if (!this.options.length) this.value = option.value; this.options.push(option); },
  };
  const window = { addEventListener() {}, confirm: () => false };
  const anchor = {
    after(host) { this.nextElementSibling = host; },
  };
  const document = {
    getElementById: id => id === "pinned-menu-items-list" ? anchor : null,
    currentScript: { dataset: { session: "fixture", admin: String(admin) } },
    createElement: () => ({ attachShadow: () => root }),
    body: { append() {} }, addEventListener() {},
  };
  const fetch = async (path, options) => {
    const reply = data => ({ ok: true, json: async () => data });
    if (path === "/api/v1/skills/") return reply(saved);
    if (path.startsWith("/api/v1/skills/id/")) return reply(saved.find(s => path.endsWith("/" + s.id)));
    assert.equal(path, "/hhc/skills/publish");
    const data = JSON.parse(options.body);
    posted.push(data);
    const id = "hhc-shared-" + String(posted.length).padStart(24, "a");
    saved.push({ ...data, id, name: "共用 · " + data.name, is_active: true, version_id: "v1" });
    return reply({ id });
  };
  vm.runInNewContext(fs.readFileSync("workspace.js", "utf8"), {
    window, document, fetch, AbortController, TextEncoder, setInterval() {},
    MutationObserver: class { observe() {} disconnect() {} },
    Option: class { constructor(text, value) { Object.assign(this, {text, value}); } },
  });
  form.library.onclick();
  await tick();
  return { form, list, window, posted };
}

test("each template starts a new skill, confirmation required, published skills leave the template list", async () => {
  const saved = [];
  const { form, list, window, posted } = await openLibrary(true, saved);
  assert.deepEqual(list.options.slice(1).map(o => o.value), names);
  for (const name of names) {
    list.value = name;
    await list.onchange();
    assert.equal(form.sharedName.value, name);
    assert.ok(form.sharedName.readOnly && form.retireSkill.hidden && form.copySkill.hidden);
    window.confirm = () => false;
    form.publishSkill.onclick();
    await tick();
    assert.equal(posted.length, names.indexOf(name));
    window.confirm = () => true;
    form.publishSkill.onclick();
    await tick();
    const data = posted.at(-1);
    assert.deepEqual([data.name, data.id, data.version, data.action, data.confirm], [name, "", "", "publish", true]);
    assert.ok(data.description && Buffer.byteLength(data.description) <= 512);
    assert.ok(data.content && Buffer.byteLength(data.content) <= 32000);
    assert.ok(!list.options.some(o => o.value === name));
  }
  const staff = await openLibrary(false, saved.slice(0, 1));
  assert.deepEqual(staff.list.options.map(o => o.text), ["共用 · 教會公告"]);
  assert.ok(staff.form.sharedBody.readOnly && staff.form.publishSkill.hidden);
});

test("a stale template cannot replace a newly published skill", async () => {
  const saved = [];
  const { form, list, window, posted } = await openLibrary(true, saved);
  list.value = names[0];
  await list.onchange();
  saved.push({ name: "共用 · 教會公告" });
  window.confirm = () => true;
  form.publishSkill.onclick();
  await tick();
  assert.equal(posted.length, 0);
  assert.match(form.libraryMsg.textContent, /未發布/);
});
