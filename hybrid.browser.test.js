// Synthetic native sidebar and composer. No network passthrough.
const {chromium} = require(process.env.MCP_TEST_PLAYWRIGHT);
const assert = require("node:assert/strict");
const read = path => require("node:fs").readFileSync(path,"utf8");
const tab = "a".repeat(64);

async function check(browser,width,admin,files) {
  const page = await browser.newPage({viewport:{width,height:760}});
  page.setDefaultTimeout(4000);
  const errors=[], calls=[];
  page.on("pageerror",e=>errors.push(e.message));
  await page.addInitScript(()=>{
    const attach=Element.prototype.attachShadow;
    Element.prototype.attachShadow=function(options){return attach.call(this,{...options,mode:"open"});};
  });
  await page.route("**/*",route=>{
    const req=route.request(), url=new URL(req.url());
    const path=url.pathname;
    if (url.origin!=="https://fixture.invalid") {errors.push("external");return route.abort();}
    if (path==="/") return route.fulfill({contentType:"text/html; charset=utf-8",body:
      '<body><aside id="sidebar"><div id="pinned-menu-items-list"></div></aside>'+
      '<textarea id="chat-input" onkeydown="if(event.key===\'Enter\') {event.preventDefault();window.sent=this.value}"></textarea>'+
      '<button id="send-message-button" onclick="window.sent=document.getElementById(\'chat-input\').value">送出</button>'+
      '<script src="/hhc/workspace.js" data-session="'+tab+'" data-admin="'+admin+'" data-files="'+files+'" data-nas="'+files+'" data-worker="'+admin+'"></script></body>'});
    if (path==="/hhc/workspace.js") return route.fulfill({contentType:"text/javascript; charset=utf-8",
      body:read("workspace.js").replace("/*MCP_ENABLED*/false",String(files))});
    if (path==="/hhc/check") return route.fulfill({json:{}});
    if (admin && path==="/hhc/agent.js") return route.fulfill({contentType:"text/javascript; charset=utf-8",body:read("agent.js")});
    if (admin && path==="/hhc/agent/tools") {
      assert.equal(req.method(),"POST");
      assert.equal(req.headers()["x-document-session"],tab);
      calls.push(path);
      return route.fulfill({json:{tools:[{ID:"news.create",Label:"新增消息",Fields:"title body"}]}});
    }
    calls.push(path);
    return route.abort();
  });
  await page.goto("https://fixture.invalid/");
  const launcher=page.locator("#launcher"), menu=page.locator("#actions");
  assert.ok(await launcher.isVisible());
  assert.equal(await page.locator("#pinned-menu-items-list + #hhc-sidebar-settings").count(),1);
  assert.ok(await page.locator("#hhc-sidebar-settings").evaluate(el=>getComputedStyle(el).position!=="fixed"));
  await launcher.click();
  assert.equal(await launcher.getAttribute("aria-expanded"),"true");
  assert.ok(await menu.isVisible());
  assert.equal(await page.locator("#agent").count(),admin?1:0);
  assert.equal(await page.locator("#policy").isVisible(),admin);
  assert.equal(await page.locator("#split").isVisible(),admin);
  assert.equal(await page.locator("#nas").isVisible(),files);
  assert.equal(await page.locator("#connections").isVisible(),files);
  assert.ok(await page.locator("#skills").isVisible());
  assert.equal(await page.locator("#nativeMemory").getAttribute("href"),"/settings/personalization");
  assert.equal(await page.locator("#ezraPanel,#ezra,#mcp,#nasChat").count(),0);
  await launcher.click();
  assert.ok(await menu.isHidden());

  // Chat input and send events remain the native composer's responsibility.
  const editor=page.locator("#chat-input");
  for (const [message,click] of [["/ezra 請查詢",true],["/mcp 查檔名",false],
    ["/nas 週報",true],["幫我找一下 NAS 文件",false]]) {
    await editor.fill(message);
    if (click) await page.click("#send-message-button");
    else await editor.press("Enter");
    assert.equal(await editor.inputValue(),message);
    assert.equal(await page.evaluate(()=>window.sent),message);
  }
  assert.deepEqual(calls,[]);

  // Native sidebar collapse/remount and Svelte DOM replacement do not move
  // the HHC menu onto the chat canvas or create duplicate launchers.
  await page.evaluate(()=>document.getElementById("sidebar").hidden=true);
  assert.ok(await launcher.isHidden());
  await page.evaluate(()=>document.getElementById("sidebar").remove());
  await launcher.waitFor({state:"detached"});
  await page.evaluate(()=>{
    const sidebar=document.createElement("aside");
    sidebar.id="sidebar";
    sidebar.innerHTML='<div id="pinned-menu-items-list"></div>';
    document.body.prepend(sidebar);
  });
  await launcher.waitFor();
  assert.equal(await page.locator("#pinned-menu-items-list + #hhc-sidebar-settings").count(),1);
  assert.equal(await launcher.count(),1);
  if (admin) {
    await launcher.click();
    await page.click("#agent");
    await page.getByLabel("尋找後台工作").waitFor();
    await page.getByText("新增消息",{exact:true}).waitFor();
    assert.deepEqual(calls,["/hhc/agent/tools"]);
    await page.keyboard.press("Escape");
  }
  assert.deepEqual(errors,[]);
  await page.close();
}
(async()=>{
  const browser=await chromium.launch();
  try {
    await check(browser,375,false,true);
    await check(browser,1280,true,true);
    await check(browser,375,false,false);
    console.log("Native sidebar placement, roles, chat composer and remount passed");
  } finally {await browser.close();}
})().catch(e=>{console.error(e);process.exitCode=1;});
