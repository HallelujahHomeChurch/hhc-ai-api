// No live upstream. Only the fixtures below can answer requests.
const { chromium } = require(process.env.MCP_TEST_PLAYWRIGHT);
const assert = require("node:assert/strict");
const fs = require("node:fs");
(async () => {
  const browser = await chromium.launch();
  try {
    for (const [width,enabled] of [[375,true],[1280,true],[375,false]]) {
      const page = await browser.newPage({ viewport: {width,height:800} });
      page.setDefaultTimeout(4000);
      const failures = [], requests = [];
      let drive=false, linked=false, provider, authorize;
      const services = [
        ["drive","Google Drive","https://accounts.google.com/o/oauth2/v2/auth"],
        ["onedrive","OneDrive","https://login.microsoftonline.com/11111111-1111-4111-8111-111111111111/oauth2/v2.0/authorize"],
        ["canva","Canva","https://www.canva.com/api/oauth/authorize"],
      ];
      page.on("pageerror", err => failures.push(err.message));
      await page.route("**/*", route => {
        const req = route.request(), path = new URL(req.url()).pathname;
        switch (path) {
          case "/": return route.fulfill({contentType:"text/html; charset=utf-8",body:
              '<body><textarea id="chat-input"></textarea><script src="/workspace.js" data-files="true" data-session="fixture"></script></body>'});
          case "/workspace.js": return route.fulfill({ contentType:"text/javascript; charset=utf-8",
              body: fs.readFileSync("workspace.js","utf8").replace("/*MCP_ENABLED*/false",String(enabled)) });
          case "/hhc/check": return route.fulfill({json:{}});
          case "/hhc/mcp":
            const body=req.postDataJSON();
            requests.push(body);
            if (drive) {
              if (!body.id) return route.fulfill({json:[{id:provider,provider,label:"雲端檔名",linked:String(linked)}]});
              if (body.connection==="connect") {
                linked=true;
                return route.fulfill({json:{authorize:authorize+"?state=fixture"}});
              }
              if (body.connection==="forget") {
                linked=false;
                return route.fulfill({json:{}});
              }
              return route.fulfill({json:body.ticket ? {received:"2026-01-01T00:00:00Z",result:"1. 週報"}
                :{ticket:"test",label:"雲端檔名",tool:"search_files",args:{query:"title contains '週報'"}}});
            }
            return route.fulfill({json:requests.length===1 ? [{id:"fixture",label:"測試項目"}] :
              requests.length===2 ? {label:"測試項目",tool:"lookup",ticket:"nonce",args:{target:"left"},choice:"0"} :
              {received:"2026-01-01T00:00:00Z",result:"<em>untrusted</em>"}});
          default: failures.push(path);return route.abort();
        }
      });
      await page.addInitScript(() => {
        const attach = Element.prototype.attachShadow;
        Element.prototype.attachShadow = function(options) {return attach.call(this,{...options,mode:"open"});};
      });
      await page.goto("https://fixture.invalid/");
      if (!enabled) {
        await page.click("#launcher");
        assert.ok(await page.locator("#mcp").isHidden());
        assert.equal(requests.length,0);
      } else {
        await page.fill("#chat-input","/mcp 想查詢左邊");
        await page.press("#chat-input","Enter");
        await page.click("#mcpPreview");
        await page.locator("#mcpConfirm").waitFor();
        assert.equal(requests.length,2);
        assert.deepEqual(requests[1],{id:"fixture",question:"想查詢左邊"});
        assert.match(await page.locator("#mcpStatus").textContent(), /left/);
        await page.click("#mcpConfirm");
        await page.getByText("<em>untrusted</em>",{exact:false}).waitFor();
        assert.equal(await page.locator("#mcpStatus em").count(),0);
        assert.deepEqual(requests[2],{id:"fixture",ticket:"nonce",choice:"0"});
        assert.ok(await page.locator("#mcpConfirm").isHidden());
        await page.click("#closeMcp");
        drive=true;
        for (const [id,name,destination] of services) {
          provider=id;
          authorize=destination;
          await page.fill("#chat-input","/mcp 週報");
          await page.press("#chat-input","Enter");
          await page.locator("#linkAction").waitFor();
          assert.ok(await page.locator("#mcpPreview").isDisabled());
          await page.click("#linkAction");
          await page.locator("#linkOAuth").waitFor();
          assert.equal(await page.locator("#linkOAuth").getAttribute("href"),destination+"?state=fixture");
          assert.equal(await page.locator("#linkOAuth").getAttribute("rel"),"noopener noreferrer");
          await page.click("#linkCheck");
          await page.click("#mcpPreview");
          await page.click("#mcpConfirm");
          await page.getByText(/1. 週報/).waitFor();
          assert.deepEqual(requests.at(-1),{id:provider,ticket:"test",question:"週報"});
          page.once("dialog",d=>d.accept());
          await page.click("#linkAction");
          await page.getByText("連結 "+name,{exact:true}).waitFor();
          assert.ok(await page.locator("#mcpPreview").isDisabled());
          await page.click("#closeMcp");
        }
      }
      assert.deepEqual(failures,[]);
      await page.close();
    }
    console.log("MCP desktop, phone, and disabled UI passed");
  } finally {await browser.close();}
})().catch(e=>{console.error(e);process.exitCode=1;});
