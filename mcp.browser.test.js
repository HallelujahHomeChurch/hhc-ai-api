// No live upstream. Only the fixtures below can answer requests.
const { chromium } = require(process.env.MCP_TEST_PLAYWRIGHT);
const assert = require("node:assert/strict");
const fs = require("node:fs");
async function testAdmin(page,expire) {
  const base = {endpoint:"https://test.invalid/mcp",auth:"Bearer",skill:"sample",minRole:"user",role:"user",enabled:false};
  const items = [
    {...base,id:"a",label:"大廳",tool:"status"},
    {...base,id:"b",label:"內部",tool:"report",minRole:"admin",role:"admin"},
    {...base,id:"c",label:"教室",tool:"lookup",auth:"X-API-Key"},
    {...base,id:"d",label:"檔案",tool:"search_files",endpoint:"",auth:"OAuth · drive"},
  ];
  const calls = [];
  let version = 1, reject = 0;
  await page.route("**/hhc/mcp/admin",route => {
    const req=route.request();
    assert.equal(req.method(),"POST");
    assert.equal(req.headers()["x-document-session"],"fixture");
    const body=req.postDataJSON();
    calls.push(body);
    if (reject) return route.fulfill({status:reject});
    if (body.action) {
      const item=items.find(i=>i.id===body.id);
      if (body.action==="test") return route.fulfill({json:{tool:item.tool,source:item.endpoint?"remote":"profile"}});
      item.enabled = body.action==="enable";
      item.role = body.role || item.minRole;
      version++;
    }
    return route.fulfill({json:{revision:String(version),items}});
  });
  await page.click("#launcher");
  await page.click("#mcpAdmin");
  const enable = page.locator("#mcpEnable"), status = page.locator("#mcpAdminStatus");
  await page.locator("#mcpTool").waitFor();
  assert.deepEqual(calls,[{}]);
  assert.ok(await page.locator("#mcpAdminPanel").evaluate(el=>el.scrollWidth<=el.clientWidth));
  assert.equal(await page.locator("#mcpAdminPanel input, #mcpAdminPanel textarea").count(),0);
  assert.ok(await enable.isDisabled());
  await page.click("#mcpTest");
  await status.filter({hasText:"遠端清單"}).waitFor();
  assert.deepEqual(calls.at(-1),{action:"test",id:"a",revision:"1"});
  await page.selectOption("#mcpTool","b");
  assert.ok(await enable.isDisabled());
  assert.equal(await page.locator("#mcpRole option").count(),1);
  assert.equal(await page.locator("#mcpRole").inputValue(),"admin");
  await page.selectOption("#mcpAuth","X-API-Key");
  assert.equal(await page.locator("#mcpTool").inputValue(),"c");
  assert.equal(await page.locator("#mcpTool option").count(),1);
  reject=502;
  await page.click("#mcpTest");
  await status.filter({hasText:"未通過"}).waitFor();
  assert.ok(await enable.isDisabled());
  reject=0;
  await page.selectOption("#mcpEndpoint","");
  assert.equal(await page.locator("#mcpAuth").inputValue(),"OAuth · drive");
  await page.click("#mcpTest");
  await status.filter({hasText:"尚未驗證個人授權"}).waitFor();
  await page.selectOption("#mcpRole","admin");
  const before=calls.length;
  page.once("dialog",dialog=>dialog.dismiss());
  await enable.click();
  assert.equal(calls.length,before);
  page.once("dialog",dialog=>dialog.accept());
  await enable.click();
  await status.filter({hasText:"已更新"}).waitFor();
  assert.deepEqual(calls.at(-1),{action:"enable",id:"d",revision:"1",role:"admin"});
  assert.equal(await page.locator("#mcpTool").inputValue(),"d");
  assert.ok(await enable.isDisabled());
  await page.selectOption("#mcpRole","user");
  await page.click("#mcpTest");
  page.once("dialog",dialog=>dialog.accept());
  await enable.click();
  await status.filter({hasText:"已更新"}).waitFor();
  assert.deepEqual(calls.at(-1),{action:"enable",id:"d",revision:"2",role:"user"});
  page.once("dialog",dialog=>dialog.accept());
  await page.click("#mcpDisable");
  await status.filter({hasText:"已停用"}).waitFor();
  assert.deepEqual(calls.at(-1),{action:"disable",id:"d",revision:"3"});
  await page.click("#mcpTest");
  await status.filter({hasText:"尚未驗證個人授權"}).waitFor();
  reject=409;
  page.once("dialog",dialog=>dialog.accept());
  await enable.click();
  await status.filter({hasText:"重新載入"}).waitFor();
  assert.ok(await enable.isHidden());
  reject=0;
  await page.click("#mcpAdminReload");
  await page.locator("#mcpTool").waitFor();
  const server=await page.locator("#mcpEndpoint").elementHandle();
  if (expire) {
    reject=403;
    await page.click("#mcpTest");
    await page.getByText("登入已結束，點此重新登入").waitFor();
  } else await page.click("#mcpAdminClose");
  await page.waitForFunction(el=>!el.options.length,server);
}
async function testMemory(page, calls) {
  const text = page.locator("#memoryText"), enabled = page.locator("#memoryEnabled");
  const save = page.locator("#memorySave"), msg = page.locator("#memoryMsg");
  const open = async () => {
    if (await page.locator("#actions").isHidden()) await page.click("#launcher");
    await page.click("#memory");
    await page.locator("#memoryText:enabled").waitFor();
  };
  assert.equal(calls.length,0);
  await open();
  assert.deepEqual(calls,[{action:"load"}]);
  assert.ok(!await enabled.isChecked() && await save.isDisabled());
  assert.ok(await page.locator("#memoryPanel").evaluate(el => el.scrollWidth <= el.clientWidth));
  await enabled.check();
  await text.fill("偏".repeat(667));
  assert.match(await page.locator("#memorySize").textContent(),/2001/);
  assert.ok(await save.isDisabled());
  const note = "偏".repeat(666)+"ok";
  await text.fill(note);
  await save.click();
  await msg.filter({hasText:"已儲存並啟用"}).waitFor();
  assert.deepEqual(calls[1],{action:"save",version:"v1",enabled:true,text:note});
  await enabled.uncheck();
  await save.click();
  await msg.filter({hasText:"已停用"}).waitFor();
  assert.deepEqual(calls[2],{action:"save",version:"v2",enabled:false,text:note});
  await page.click("#memoryClose");
  await open();
  assert.equal(await text.inputValue(),note);
  assert.ok(!await enabled.isChecked());
  assert.match(await page.locator("#memoryLearned").textContent(),/繁中.*精簡.*<em>條列<\/em>/);
  assert.equal(await page.locator("#memoryLearned em").count(),0);
  await text.fill("draft");
  await save.click();
  await msg.filter({hasText:"重新載入比對"}).waitFor();
  assert.equal(await text.inputValue(),"draft");
  assert.ok(await save.isDisabled() && await page.locator("#memoryClear").isDisabled());
  page.once("dialog",dialog => dialog.accept());
  await page.click("#memoryReload");
  await page.locator("#memoryText:enabled").waitFor();
  assert.equal(await text.inputValue(),"newer");
  let prompt;
  page.once("dialog",dialog => { prompt = dialog.message(); return dialog.dismiss(); });
  await page.click("#memoryClear");
  assert.match(prompt,/不會刪除原對話/);
  assert.equal(calls.length,6);
  page.once("dialog",dialog => dialog.accept());
  await page.click("#memoryClear");
  await msg.filter({hasText:"已清除全部"}).waitFor();
  assert.deepEqual(calls[6],{action:"clear",version:"v4"});
  assert.equal(await text.inputValue(),"");
  assert.ok(!await enabled.isChecked());
  assert.doesNotMatch(await page.locator("#memoryLearned").textContent(),/繁中/);
  await text.fill("fixture draft");
  const field = await text.elementHandle();
  await save.click();
  await page.getByText("登入已結束，點此重新登入").waitFor();
  assert.equal(await field.inputValue(),"");
  assert.equal(await page.locator("#memoryPanel").count(),0);
  assert.equal(calls.length,8);
}
(async () => {
  const browser = await chromium.launch();
  try {
    for (const [width,enabled,files,admin] of [[375,true,true,false],[1280,true,true,true],[375,false,true,false],[1280,false,false,true],[375,true,false,true]]) {
      const memory = [];
      const initial = {version:"v1",enabled:false,text:"",language:"",length:"",format:""};
      let state = initial;
      const page = await browser.newPage({ viewport: {width,height:800} });
      page.setDefaultTimeout(4000);
      const failures = [], requests = [];
      let drive=false, linked=false, forgetOnly=false, provider, authorize;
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
              '<body><textarea id="chat-input"></textarea><script src="/workspace.js" data-files="'+files+'" data-admin="'+admin+'" data-session="fixture"></script></body>'});
          case "/workspace.js": return route.fulfill({ contentType:"text/javascript; charset=utf-8",
              body: fs.readFileSync("workspace.js","utf8").replace("/*MCP_ENABLED*/false",String(enabled)) });
          case "/hhc/check": return route.fulfill({json:{}});
          case "/hhc/memory": {
            if (req.method()!=="POST" || req.headers()["x-document-session"]!=="fixture" ||
                req.headers()["content-type"]!=="application/json") failures.push("memory session");
            const body = req.postDataJSON();
            memory.push(body);
            if (memory.length===8) return route.fulfill({status:403});
            if (memory.length===5) {
              state = {...state,version:"v4",text:"newer"};
              return route.fulfill({status:409});
            }
            if (body.action==="save") state = {...state,version:"v"+memory.length,enabled:body.enabled,text:body.text};
            if (memory.length===4) state = {...state,language:"繁中",length:"精簡",format:"<em>條列</em>"};
            if (body.action==="clear") state = {...initial,version:"v5"};
            return route.fulfill({json:state});
          }
          case "/hhc/mcp":
            const body=req.postDataJSON();
            requests.push(body);
            if (drive) {
              if (forgetOnly && body.ticket) return route.fulfill({status:409});
              if (!body.id) {
                const service = {id:provider,provider,label:"雲端檔名",linked:String(linked),forgetOnly:String(forgetOnly)};
                const json = [{id:"fixture",label:"一般工具"}];
                if (!forgetOnly || linked) json.unshift(service);
                return route.fulfill({json});
              }
              if (body.connection==="connect") {
                linked=true;
                return route.fulfill({json:{authorize:authorize+"?state=fixture"}});
              }
              if (body.connection==="forget") {
                linked=false;
                return route.fulfill({json:{}});
              }
              return route.fulfill({json:body.ticket ? {received:"2026-01-01T00:00:00Z",result:"1. 週報"}
                :{ticket:"test",label:"雲端檔名",tool:"search_files",args:{query:"週報"}}});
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
      if (!admin || !enabled) assert.equal(await page.locator("#mcpAdmin, #mcpAdminPanel").count(),0);
      if (!enabled) {
        await page.click("#launcher");
        assert.ok(await page.locator("#mcp").isHidden());
        assert.ok(await page.locator("#connections").isHidden());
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
        provider="drive";
        authorize=services[0][2];
        await page.click("#launcher");
        await page.click("#connections");
        await page.locator("#linkAction").waitFor();
        assert.equal(await page.locator("#mcpTitle").textContent(),"我的連結");
        assert.equal(await page.locator("#mcpMenu option").count(),1);
        assert.ok(await page.locator("#mcpQuestion").isHidden() && await page.locator("#mcpPreview").isHidden());
        await page.click("#linkAction");
        await page.locator("#linkOAuth").waitFor();
        assert.deepEqual(requests.at(-1),{id:"drive",connection:"connect"});
        forgetOnly=true;
        await page.click("#linkCheck");
        await page.getByText("查詢已停用",{exact:false}).waitFor();
        await page.getByText("解除連結",{exact:true}).waitFor();
        page.once("dialog",dialog=>dialog.accept());
        await page.click("#linkAction");
        await page.getByText("目前沒有可連結的個人服務。",{exact:true}).waitFor();
        forgetOnly=false;
        assert.deepEqual(requests.at(-2),{id:"drive",connection:"forget"});
        assert.equal(await page.locator("#linkOAuth").getAttribute("href"),null);
        await page.click("#closeMcp");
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
          await page.click("#mcpPreview");
          forgetOnly=true;
          await page.click("#mcpConfirm");
          await page.getByText(/未能確認結果/).waitFor();
          assert.ok(await page.locator("#chat-input").count());
          forgetOnly=false;
          page.once("dialog",d=>d.accept());
          await page.click("#linkAction");
          await page.getByText("連結 "+name,{exact:true}).waitFor();
          assert.ok(await page.locator("#mcpPreview").isDisabled());
          await page.click("#closeMcp");
        }
        if (admin) await testAdmin(page,!files);
      }
      if (files) await testMemory(page,memory);
      else {
        assert.equal(await page.locator("#memory, #memoryPanel").count(),0);
        assert.deepEqual(memory,[]);
      }
      assert.deepEqual(failures,[]);
      await page.close();
    }
    console.log("MCP query, personal OAuth, admin controls and memory desktop/phone UI passed");
  } finally {await browser.close();}
})().catch(e=>{console.error(e);process.exitCode=1;});
