// Synthetic browser only. All network requests are fulfilled locally.
const { chromium } = require(process.env.SLIDES_TEST_PLAYWRIGHT);
const assert = require("node:assert/strict");
const fs = require("node:fs");

(async () => {
  const browser = await chromium.launch();
  try {
    for (const [width, admin] of [[375, true], [1280, true], [375, false]]) {
      const page = await browser.newPage({ viewport: { width, height: 780 } });
      page.setDefaultTimeout(4000);
      const failures = [], requests = [];
      page.on("pageerror", err => failures.push(err.message));
      const id = "a".repeat(43) + ".pptx";
      await page.route("**/*", route => {
        const req = route.request(), url = new URL(req.url());
        if (url.origin !== "https://fixture.invalid") {
          failures.push("external request");
          return route.abort();
        }
        switch (url.pathname) {
          case "/": return route.fulfill({ contentType: "text/html; charset=utf-8", body:
            `<body><script src="/workspace.js" data-session="fixture" data-admin="${admin}" data-files="true"></script></body>` });
          case "/workspace.js": return route.fulfill({ contentType: "text/javascript; charset=utf-8",
            body: fs.readFileSync("workspace.js", "utf8") });
          case "/hhc/files/list": return route.fulfill({json: []});
          case "/hhc/files/ask": return route.fulfill({json: {file:{id},text:"合成測試",canPublish:true}});
          case "/hhc/files/slides":
            requests.push(req.postDataJSON());
            return route.fulfill({json: requests.length === 1 ?
              { name:"測試.pptx",folder:"詩歌投影片驗收",bytes:2048,ticket:"fixture" } :
              { outcome:"created" }});
          default: failures.push(url.pathname); return route.abort();
        }
      });
      await page.addInitScript(() => {
        const attach = Element.prototype.attachShadow;
        Element.prototype.attachShadow = function(options) {
          return attach.call(this, { ...options, mode: "open" });
        };
      });
      await page.goto("https://fixture.invalid/");
      const click = name => page.locator("#" + name).click();
      await click("launcher");
      await click("documents");
      await page.locator("#format").selectOption("pptx");
      await page.locator("#question").fill("合成測試");
      await click("send");
      await page.getByText("下載 新版-", {exact:false}).waitFor();
      const field = page.getByLabel("簡報檔名");
      assert.equal(await field.count(), admin ? 1 : 0);
      if (admin) {
        await field.fill("測試");
        await page.getByText("預覽上傳").click();
        const confirm = page.getByText("確認上傳");
        await confirm.waitFor();
        assert.deepEqual(requests, [{id,title:"測試"}]);
        assert.ok(await page.getByText("文件／詩歌投影片驗收／測試.pptx", {exact:false}).isVisible());
        assert.ok(await page.locator("#preview").evaluate(el => el.scrollWidth <= el.clientWidth));
        await confirm.click();
        await page.getByText("已上傳 測試.pptx", {exact:false}).waitFor();
        assert.ok(await confirm.isDisabled());
        assert.deepEqual(requests[1], {id,title:"測試",ticket:"fixture"});
      }
      assert.deepEqual(failures, []);
      console.log("PASS", width, admin ? "admin" : "user");
      await page.close();
    }
  } finally {
    await browser.close();
  }
})().catch(err => { console.error(err); process.exitCode = 1; });
