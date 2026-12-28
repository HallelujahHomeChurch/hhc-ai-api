// Synthetic shell, real workspace/agent/reader scripts. No network passthrough.
const { chromium } = require(process.env.MCP_TEST_PLAYWRIGHT);
const assert = require("node:assert/strict");
const read = path => require("node:fs").readFileSync(path,"utf8");
const tab = "a".repeat(64);
const markup = read("nas.html").match(/<main [\s\S]*?<\/main>/)[0]
  .replace(/<!-- credentials -->[\s\S]*?<!-- end credentials -->/,
    '<form id="login" hidden><input id="topic"><div id="suggestions" data-hints=\'{"週報":[0]}\'></div>' +
    '<select id="root"><option value=""></option><option value="/docs">文件</option></select><button id="enter">開啟</button>');
const script = read("workspace.js").replace("/*nas-reader*/null",()=>"["+JSON.stringify(markup)+","+read("nas.js")+"]");

async function check(browser,width,admin,files) {
  const page = await browser.newPage({viewport:{width,height:760}});
  page.setDefaultTimeout(4000);
  const errors=[], calls=[];
  const picks = {
    nas:{kind:"nas",label:"文字事工",query:"週報",skill:"週報編輯"},
    skill:{kind:"skill",skill:"共用 · 校對",answer:"<em>純文字</em>"},
    admin:{kind:"admin",label:"新增消息",id:"news.create"},
    revoked:{kind:"admin",label:"過期工作",id:"news.expired"},
    mcp:{kind:"mcp",label:"查檔名",id:"drive",query:"週報"},
    stale:{kind:"mcp",id:"old",label:"舊工具",query:"不要送出"},
  };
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
      '<body><textarea id="chat-input"></textarea><button id="send-message-button">送出</button>'+
      '<script src="/hhc/workspace.js" data-session="'+tab+'" data-admin="'+admin+'" data-files="'+files+'" data-nas="'+files+'"></script></body>'});
    if (path==="/hhc/workspace.js") return route.fulfill({contentType:"text/javascript; charset=utf-8",
      body:script.replace("/*MCP_ENABLED*/false",String(files))});
    if (path==="/hhc/agent.js" && admin) return route.fulfill({contentType:"text/javascript; charset=utf-8",body:read("agent.js")});
    if (req.method()!=="POST" || req.headers()["x-document-session"]!==tab) errors.push("unbound");
    if (path==="/hhc/check") return route.fulfill({json:{}});
    const body=req.postDataJSON();
    calls.push([path,body]);
    if (path==="/hhc/dispatch") {
      if (body.question==="expired") return route.fulfill({status:403});
      return route.fulfill({json:{kind:"none",id:"",skill:"",label:"",query:"",...picks[body.question]}});
    }
    if (path==="/hhc/mcp" && !Object.keys(body).length)
      return route.fulfill({json:[{id:"other",label:"另一項"},{id:"drive",label:"查檔名",provider:"drive",linked:"true"},
        {id:"old",label:"舊工具",provider:"canva",forgetOnly:"true",linked:"true"}]});
    if (admin && path==="/hhc/agent/tools")
      return route.fulfill({json:{tools:[{ID:"news.create",Label:"新增消息",Fields:"title body"}]}});
    if (admin && path==="/hhc/agent/choices") return route.fulfill({json:{}});
    if (admin && path==="/hhc/agent/preview") return route.fulfill({json:{summary:["合成預覽"],ticket:"fixture"}});
    errors.push(path);
    return route.abort();
  });
  await page.goto("https://fixture.invalid/");
  const editor=page.locator("#chat-input"), status=page.locator("#ezraStatus"), next=page.locator("#ezraNext");
  const submit = async (message,click=false) => {
    await editor.fill(message);
    if (click) await page.click("#send-message-button");
    else await editor.press("Enter");
  };
  await submit("/ezrather");
  assert.ok(await page.locator("#ezraPanel").isHidden());
  await submit("/ezra nas",true);
  assert.equal(await editor.inputValue(),"");
  if (!files) {
    await status.filter({hasText:"停用"}).waitFor();
    assert.deepEqual(calls,[]);
  } else {
    await next.waitFor();
    assert.match(await status.textContent(),/週報編輯/);
    assert.deepEqual(calls,[["/hhc/dispatch",{question:"nas"}]]);
    assert.ok(await page.locator("#ezraPanel").evaluate(el=>el.scrollWidth<=el.clientWidth));
    await next.click();
    await page.locator("#topic").waitFor();
    assert.equal(await page.inputValue("#topic"),"週報");
    assert.equal(await page.inputValue("#root"),"");
    await page.getByText("關閉並結束").click();
    await submit("/nas 舊指令");
    assert.equal(await page.inputValue("#topic"),"舊指令");
    await page.getByText("關閉並結束").click();
    assert.equal(calls.length,1);
    await page.click("#launcher");
    await page.click("#ezra");
    for (const text of ["字".repeat(241),"分\n行"]) {
      await page.fill("#ezraQuestion",text);
      await page.click("#ezraAsk");
      assert.match(await status.textContent(),/240/);
    }
    assert.equal(calls.length,1);
    await page.fill("#ezraQuestion","skill");
    await page.click("#ezraAsk");
    await status.filter({hasText:"<em>純文字</em>"}).waitFor();
    assert.match(await status.textContent(),/^共用 Skill · 校對/);
    assert.equal(await status.locator("em").count(),0);
    assert.ok(await next.isHidden());
    await page.click("#ezraClose");
    await submit("/ezra 不確定");
    await status.filter({hasText:"無法判斷"}).waitFor();
    await page.click("#ezraClose");
    await submit("/ezra mcp");
    await next.waitFor();
    await page.fill("#ezraQuestion","改變需求");
    assert.ok(await next.isHidden());
    await page.click("#ezraClose");
    await submit("/ezra mcp");
    await next.click();
    await page.locator("#mcpPreview:enabled").waitFor();
    assert.equal(await page.inputValue("#mcpMenu"),"drive");
    assert.equal(await page.inputValue("#mcpQuestion"),"週報");
    await page.click("#closeMcp");
    await submit("/ezra stale");
    await next.click();
    await page.locator("#mcpStatus").filter({hasText:"停用"}).waitFor();
    assert.equal(await page.inputValue("#mcpMenu"),"");
    assert.equal(await page.inputValue("#mcpQuestion"),"");
    assert.ok(await page.locator("#mcpPreview").isDisabled());
    await page.click("#closeMcp");
    await submit("/ezra admin");
    if (admin) {
      await next.click();
      await page.getByLabel("標題",{exact:true}).fill("合成標題");
      assert.deepEqual(calls.at(-1),["/hhc/agent/choices",{tool:"news.create"}]);
      await page.getByLabel("內文",{exact:true}).fill("合成內文");
      await page.getByText("核對內容",{exact:true}).click();
      await page.getByText("確認新增消息").waitFor();
      await page.getByText("取消",{exact:true}).click();
      await page.getByLabel("尋找後台工作").waitFor();
      await page.keyboard.press("Escape");
      await submit("/ezra revoked");
      await next.click();
      await page.getByText(/指定工作已停用/).waitFor();
      assert.deepEqual(calls.at(-1),["/hhc/agent/tools",{}]);
      await page.keyboard.press("Escape");
    } else {
      await status.filter({hasText:"權限"}).waitFor();
      assert.ok(await next.isHidden());
      await page.click("#ezraClose");
    }
    await submit("/ezra");
    const field=await page.locator("#ezraQuestion").elementHandle();
    await field.fill("expired");
    await page.click("#ezraAsk");
    await page.getByText("登入已結束，點此重新登入").waitFor();
    assert.equal(await field.inputValue(),"");
    assert.equal(await page.locator("#ezraPanel").count(),0);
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
    console.log("Ezra dispatch, NAS, MCP, admin review, denial and session cleanup passed");
  } finally {await browser.close();}
})().catch(e=>{console.error(e);process.exitCode=1;});
