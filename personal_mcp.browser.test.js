// The actual workspace script against a synthetic shell and same-origin fixtures.
// No external requests or provider accounts are used.
const {chromium} = require(process.env.MCP_TEST_PLAYWRIGHT);
const assert = require("node:assert/strict");
const script = require("node:fs").readFileSync("workspace.js","utf8");
const tab = "b".repeat(64);
const origin = "https://fixture.invalid";
const redirectUri = origin + "/hhc/personal-mcp/callback/" + "a".repeat(64);
const authorizeURL = "https://auth-fixture.invalid/authorize?" + new URLSearchParams({state:"synthetic",redirect_uri:redirectUri});
const oauthMetadata = {issuer:"https://auth-fixture.invalid/",tokenUrl:"https://auth-fixture.invalid/token",redirectUri,scope:"read write"};
const schema = {type:"object",properties:{title:{type:"string"}},required:["title"]};
const tools = [
  {name:"read",description:"<em>讀取資料</em>",schema,readOnly:true},
  {name:"write",description:"可能改動遠端資料",schema,readOnly:false},
];

async function check(browser,width,admin,enabled) {
  const context = await browser.newContext({viewport:{width,height:780}});
  const page = await context.newPage();
  page.setDefaultTimeout(5000);
  const errors=[], calls=[];
  let revision=1, reject=0, invalidAuthorization=false, dialogsAccept=true;
  let servers=[{id:"oauth",name:"合成 OAuth",url:"https://oauth-fixture.invalid/mcp",auth:"oauth",connected:false,tools:[]}];
  page.on("pageerror",e=>errors.push(e.message));
  page.on("dialog",async d=>dialogsAccept ? d.accept() : d.dismiss());
  await context.addInitScript(()=>{
    const attach=Element.prototype.attachShadow;
    Element.prototype.attachShadow=function(options){return attach.call(this,{...options,mode:"open"});};
  });
  await context.route("**/*",route=>{
    const req=route.request(), u=new URL(req.url()), path=u.pathname;
    if (u.origin!==origin) {errors.push("unexpected external navigation");return route.abort();}
    if (path==="/") return route.fulfill({contentType:"text/html; charset=utf-8",body:
      '<body><textarea id="chat-input"></textarea><button id="send-message-button">送出</button>'+
      '<script src="/hhc/workspace.js" data-session="'+tab+'" data-admin="'+admin+'" data-files="true"></script></body>'});
    if (path==="/hhc/workspace.js") return route.fulfill({contentType:"text/javascript; charset=utf-8",body:
      script.replace("/*PERSONAL_MCP_ENABLED*/false",String(enabled))});
    if (req.method()!=="POST" || req.headers()["x-document-session"]!==tab) errors.push("unbound request");
    if (path==="/hhc/check") return route.fulfill({json:{}});
    const body=req.postDataJSON();
    calls.push([path,body]);
    if (path==="/hhc/dispatch") return route.fulfill({json:{kind:"personal_mcp",id:"personal",tool:"write",label:"合成服務 · write",query:"",skill:"",arguments:{title:"合成建議"}}});
    if (path!=="/hhc/personal-mcp") {errors.push(path);return route.abort();}
    if (reject) {const status=reject;reject=0;return route.fulfill({status});}
    if (body.action && body.revision!==String(revision)) return route.fulfill({status:409});
    const list=()=>route.fulfill({json:{revision:String(revision),servers}});
    switch (body.action) {
      case undefined: return list();
      case "add":
        servers.push({id:"personal",name:body.name,url:body.url,auth:body.auth,connected:true,tools:[]});
        revision++;
        return list();
      case "discover":
        servers.find(s=>s.id===body.id).tools=tools;
        revision++;
        return list();
      case "oauth-info":
        return route.fulfill({json:{...oauthMetadata,registrationAvailable:false}});
      case "connect":
        return route.fulfill({json:{authorize:invalidAuthorization?"javascript:alert(1)":authorizeURL,...oauthMetadata}});
      case "preview":
        return route.fulfill({json:{label:"合成服務",url:servers.find(s=>s.id===body.id).url,tool:body.tool,args:body.arguments,readOnly:body.tool==="read",ticket:"single-use-fixture"}});
      case "confirm":
        if (body.ticket!=="single-use-fixture") errors.push("missing confirmation");
        return route.fulfill({json:{result:"<em>純文字結果</em>",received:"2026-12-28T00:00:00Z"}});
      case "remove":
        servers=servers.filter(item=>item.id!==body.id);
        revision++;
        return list();
      default: errors.push("unknown action");return route.abort();
    }
  });
  await page.goto(origin+"/");
  await page.click("#launcher");
  if (!enabled) {
    assert.ok(await page.locator("#personalMCP").isHidden());
    assert.deepEqual(calls,[]);
    await context.close();
    return;
  }
  await page.click("#personalMCP");
  const status=page.locator("#personalMCPStatus"), confirm=page.locator("#personalMCPConfirm");
  const choose=page.locator("#personalMCPServer"), tool=page.locator("#personalMCPTool");
  const args=page.locator("#personalMCPArgs");
  await page.locator("#personalMCPFields:enabled").waitFor();
  assert.ok(await page.locator("#personalMCPPanel").evaluate(el=>el.scrollWidth<=el.clientWidth));
  assert.deepEqual(calls.at(-1),["/hhc/personal-mcp",{}]);

  // Provider metadata is displayed before an individually initiated authorization.
  await page.click("#personalMCPConnect");
  await page.locator("#personalMCPOAuthLink").waitFor();
  const info=await page.locator("#personalMCPOAuthInfo").textContent();
  assert.match(info,/https:\/\/auth-fixture.invalid\/.*\n.*\n.*token\n.*callback\/a{64}\n.*read write/);
  assert.equal(await page.locator("#personalMCPAuthorize").getAttribute("href"),authorizeURL);
  dialogsAccept=false;
  await page.click("#personalMCPAuthorize");
  assert.equal(context.pages().length,1);
  dialogsAccept=true;
  invalidAuthorization=true;
  await page.click("#personalMCPConnect");
  await status.filter({hasText:"重新載入"}).waitFor();
  assert.ok(await page.locator("#personalMCPOAuthLink").isHidden());
  assert.equal(await page.locator("#personalMCPAuthorize").getAttribute("href"),null);
  invalidAuthorization=false;
  await page.click("#personalMCPReload");
  await page.locator("#personalMCPFields:enabled").waitFor();

  // A personal token is sent in the add request, then cleared. Server responses
  // never contain it. Discovery runs on a newly connected service.
  await page.locator("#personalMCPAddForm summary").click();
  await page.fill("#personalMCPName","合成服務");
  await page.fill("#personalMCPURL","https://service-fixture.invalid/mcp");
  await page.fill("#personalMCPClientSecret","synthetic-manual-client-only");
  await page.click("#personalMCPOAuthDiscover");
  await status.filter({hasText:"已探索 OAuth 設定"}).waitFor();
  assert.deepEqual(calls.at(-1)[1],{action:"oauth-info",url:"https://service-fixture.invalid/mcp",revision:"1"});
  assert.equal(await page.inputValue("#personalMCPRedirectURI"),redirectUri);
  assert.match(await page.locator("#personalMCPOAuthSetupInfo").textContent(),/請先至服務方註冊/);
  await page.fill("#personalMCPClientSecret","");
  await page.click("#personalMCPAdd");
  assert.match(await status.textContent(),/填寫 Client ID/);
  await page.selectOption("#personalMCPAuth","bearer");
  await page.fill("#personalMCPSecret","synthetic-credential-only");
  assert.equal(await page.locator("#personalMCPSecret").getAttribute("type"),"password");
  await page.click("#personalMCPAdd");
  await status.filter({hasText:"已更新工具清單"}).waitFor();
  assert.equal(await choose.inputValue(),"personal");
  assert.equal(await page.inputValue("#personalMCPSecret"),"");
  assert.equal(calls.filter(([,b])=>b.action==="add")[0][1].secret,"synthetic-credential-only");
  assert.deepEqual(calls.at(-1)[1],{action:"discover",id:"personal",revision:"2"});
  assert.equal(await tool.locator("option").count(),2);
  assert.match(await page.locator("#personalMCPToolInfo").textContent(),/<em>讀取資料<\/em>/);
  assert.equal(await page.locator("#personalMCPToolInfo em").count(),0);
  await args.fill("[]");
  let count=calls.length;
  await page.click("#personalMCPPreview");
  assert.match(await status.textContent(),/JSON 物件/);
  assert.equal(calls.length,count);
  await args.fill('{"title":9007199254740993}');
  await page.click("#personalMCPPreview");
  assert.match(await status.textContent(),/安全整數/);
  assert.equal(calls.length,count);
  await args.fill('{"title":"合成內容"}');
  await page.click("#personalMCPPreview");
  await confirm.waitFor();
  assert.match(await status.textContent(),/https:\/\/service-fixture.invalid\/mcp/);
  assert.match(await status.textContent(),/遠端標記為唯讀/);
  assert.equal(calls.filter(([,b])=>b.action==="confirm").length,0);
  await args.fill('{"title":"改變參數"}');
  assert.ok(await confirm.isHidden());
  await page.selectOption("#personalMCPTool","write");
  await args.fill('{"title":"合成異動"}');
  await page.click("#personalMCPPreview");
  await confirm.waitFor();
  assert.match(await status.textContent(),/可能變更、刪除/);
  assert.match(await confirm.textContent(),/可能變更資料/);
  await confirm.click();
  await status.filter({hasText:"<em>純文字結果</em>"}).waitFor();
  assert.equal(await status.locator("em").count(),0);
  assert.deepEqual(calls.at(-1)[1],{action:"confirm",id:"personal",tool:"write",arguments:{title:"合成異動"},revision:"3",ticket:"single-use-fixture"});
  assert.ok(await confirm.isHidden());

  // Ezra opens the personal tool with proposed arguments. A manual preview and
  // confirmation remain necessary for the actual external call.
  await page.click("#personalMCPClose");
  await page.fill("#chat-input","/ezra 提議個人工具");
  await page.press("#chat-input","Enter");
  await page.locator("#ezraNext").waitFor();
  assert.match(await page.locator("#ezraStatus").textContent(),/我的 MCP/);
  await page.click("#ezraNext");
  await page.locator("#personalMCPFields:enabled").waitFor();
  assert.equal(await choose.inputValue(),"personal");
  assert.equal(await tool.inputValue(),"write");
  assert.deepEqual(JSON.parse(await args.inputValue()),{title:"合成建議"});
  assert.equal(calls.filter(([,b])=>b.action==="confirm").length,1);
  await page.click("#personalMCPPreview");
  await confirm.waitFor();
  reject=409;
  await confirm.click();
  await status.filter({hasText:"不會自動重送"}).waitFor();
  assert.ok(await confirm.isHidden());
  assert.ok(await page.locator("#personalMCPFields").evaluate(el=>el.disabled));
  count=calls.filter(([,b])=>b.action==="confirm").length;
  assert.equal(count,2);
  await page.click("#personalMCPReload");
  await page.locator("#personalMCPFields:enabled").waitFor();
  assert.ok(await confirm.isHidden());
  assert.equal(calls.filter(([,b])=>b.action==="confirm").length,count);

  // Another tab's revision change discards the current proposal. No token or
  // preview survives a conflict, logout, or panel closure.
  await page.selectOption("#personalMCPServer","personal");
  await args.fill('{"title":"待確認"}');
  await page.click("#personalMCPPreview");
  await confirm.waitFor();
  const other=await context.newPage();
  await other.goto(origin+"/");
  await other.click("#launcher");
  await other.click("#personalMCP");
  await other.locator("#personalMCPFields:enabled").waitFor();
  await other.selectOption("#personalMCPServer","personal");
  other.on("dialog",d=>d.accept());
  await other.click("#personalMCPRemove");
  await other.locator("#personalMCPStatus").filter({hasText:"已移除"}).waitFor();
  await status.filter({hasText:"其他分頁"}).waitFor();
  assert.ok(await confirm.isHidden());
  assert.equal(await args.inputValue(),"");
  await other.close();
  await page.click("#personalMCPReload");
  await page.locator("#personalMCPFields:enabled").waitFor();
  assert.equal(await choose.locator("option").count(),1);
  await page.selectOption("#personalMCPServer","oauth");
  await page.click("#personalMCPConnect");
  await page.locator("#personalMCPOAuthLink").waitFor();
  // A synthetic successful callback changes only the server-side catalog.
  servers[0].connected=true;
  revision++;
  await page.click("#personalMCPReload");
  await status.filter({hasText:"已更新工具清單"}).waitFor();
  assert.equal(calls.at(-1)[1].action,"discover");
  // Server-side denial clears the workspace rather than letting a stale page proceed.
  reject=403;
  await page.click("#personalMCPReload");
  await page.getByText("登入已結束，點此重新登入").waitFor();
  assert.equal(await page.locator("#personalMCPPanel").count(),0);
  assert.deepEqual(errors,[]);
  await context.close();
}

(async()=>{
  const browser=await chromium.launch();
  try {
    await check(browser,375,false,true);
    await check(browser,1280,true,true);
    await check(browser,375,false,false);
    console.log("Personal MCP registration, auth preview, Ezra, one-time calls and session isolation UI passed");
  } finally {await browser.close();}
})().catch(e=>{console.error(e);process.exitCode=1;});
