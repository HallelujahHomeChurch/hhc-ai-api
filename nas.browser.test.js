// Launched by TestNASReaderBrowser against a synthetic loopback gate.
const assert = require("node:assert/strict");
const { chromium } = require(process.env.NAS_TEST_PLAYWRIGHT);
const [, , base, role] = process.argv;
assert.match(base, /^http:\/\/127\.0\.0\.1:\d+$/);
(async () => {
  const browser = await chromium.launch();
  try {
    const page = await browser.newPage({
      viewport:role==="user" ? {width:375,height:760} : {width:1280,height:850}
    });
    page.setDefaultTimeout(5000);
    const errors=[], actions=[];
    page.on("pageerror", e => errors.push(e.name));
    page.on("request", r => actions.push(r.url().slice(base.length)));
    await page.route("**/*", route => route.request().url().startsWith(base + "/hhc/nas") ?
      route.continue() : route.abort());
    await page.goto(base + "/hhc/nas");
    if (role!=="personal") {
      assert.equal(await page.locator("#account,#password,#otp").count(),0);
      await page.fill("#topic","周報");
      assert.equal(await page.inputValue("#root"),"");
      await page.click("#suggestions button");
      assert.equal(await page.inputValue("#root"),"/docs");
      assert.deepEqual(actions,["/hhc/nas"]);
      await page.fill("#topic","unrelated");
      assert.equal(await page.locator("#suggestions button").count(),0);
      assert.equal(await page.inputValue("#root"),"");
      await page.selectOption("#root","/docs");
    } else {
    assert.equal(await page.locator("#password").getAttribute("type"),"password");
    await page.fill("#account","fake");
    await page.fill("#password","test&+");
    await page.fill("#otp","000000");
    }
    await page.click("#enter");
    await page.waitForSelector("#query");
    if(role==="personal")assert.equal(await page.inputValue("#password"),"");
    await page.fill("#query","Item");
    await page.click("#find");
    await page.getByText("sub/Item.PDF").waitFor();
    assert(!actions.includes("/hhc/nas/read"));
    await page.locator("#results button").first().click();
    await page.waitForSelector("#content");
    assert.equal(await page.textContent("#content"),"entire\npreview");
    assert(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth));
    const loggedOut=page.waitForResponse(r=>r.url().endsWith("/logout") && r.status()===200);
    await page.click("#leave");
    await loggedOut;
    assert.equal(await page.textContent("#content"),"");
    assert.equal(await page.textContent("#results"),"");
    assert.equal(await page.inputValue("#query"),"");
    assert.equal(await page.evaluate(() => localStorage.length+sessionStorage.length),0);
    assert.deepEqual(errors,[]);
    assert.deepEqual(actions,["/hhc/nas","/hhc/nas/login","/hhc/nas/search","/hhc/nas/read","/hhc/nas/logout"]);
    // Hostile text stays inert. A denied re-check must clear the whole page.
    let check, resume, ask;
    const pending = new Promise(resolve => {resume = resolve;});
    await page.route("**/hhc/nas/*", async route => {
      const op=route.request().url().split("/").pop();
      const data={
        login:{expires:Math.floor(Date.now()/1000)+300},
        search:{files:[{name:"<img src=boom>.pdf",handle:"fixture",modified:1,size:30}]},
        read:{text:"<script>window.fail=true</script>",preview:"token"},logout:{},
        ask:{answer:"<img src=x> 模擬回覆"}
      };
      if(op==="login" && role!=="personal")await pending;
      if(op==="ask")ask=route.request().postDataJSON();
      if(op==="check") {check=true;return route.fulfill({status:403,body:""});}
      return route.fulfill({json:data[op]});
    });
    if(role!=="personal")await page.selectOption("#root","/docs");
    else {
      await page.fill("#account","fake");
      await page.fill("#password","fake");
    }
    await page.click("#enter");
    if(role!=="personal"){
      assert(await page.isDisabled("#root"));
      await page.evaluate(()=>{document.querySelector("#root").value=""});
      resume();
      await page.waitForSelector("#query");
      assert.match(await page.textContent("#session"),/^docs /);
    }
    await page.fill("#query","Item");
    await page.click("#find");
    await page.locator("#results button").click();
    await page.waitForSelector("#content");
    assert.equal(await page.locator("#content script, #results img").count(),0);
    if(role==="personal")assert.equal(await page.locator("#ask").count(),0);
    else {
      assert.equal(ask,undefined);
      assert(await page.isDisabled("#submit"));
      await page.check("#consent");
      await page.fill("#prompt","請摘要");
      assert.equal(await page.isChecked("#consent"),false);
      assert(await page.isDisabled("#submit"));
      await page.check("#consent");
      await page.click("#submit");
      await page.waitForSelector("#answer");
      assert.deepEqual(ask,{tab:ask.tab,question:"請摘要",preview:"token",confirm:"send"});
      assert.equal(await page.locator("#answer img").count(),0);
      assert.equal(await page.textContent("#answer"),"<img src=x> 模擬回覆");
      assert(await page.locator("#ask").isHidden());
    }
    await page.evaluate(()=>window.dispatchEvent(new Event("blur")));
    assert(await page.locator("#reader").isHidden());
    await page.evaluate(()=>window.dispatchEvent(new Event("focus")));
    await page.waitForFunction(()=>document.getElementById("content").textContent==="");
    await page.waitForSelector("#content",{state:"hidden"});
    assert(check);
    if(role!=="personal")assert.equal(await page.textContent("#answer"),"");
    assert.equal(await page.textContent("#content"),"");
    assert.equal(await page.textContent("#results"),"");
    // Exercise the actual embedded workspace.js in a minimal synthetic composer.
    // Keep both roots closed. Record handles locally only for fixture assertions.
    await page.addInitScript(()=>{
      const attach=Element.prototype.attachShadow;
      window.testRoots=[];
      Element.prototype.attachShadow=function(opts){
        const root=attach.call(this,opts);
        window.testRoots.push(root);
        return root;
      };
    });
    const admin = role!=="user";
    await page.route(base+"/hhc/workspace.js",r=>r.continue());
    await page.route(base+"/",r=>r.fulfill({contentType:"text/html",body:
      `<textarea id="chat-input" onkeydown="window.sent=true"></textarea>
       <button id="send-message-button" onclick="window.sent=true">送出</button>
       <script src="/hhc/workspace.js" data-session="${"a".repeat(64)}" data-nas="true" data-admin="${admin}"></script>`}));
    let version="initial";
    await page.route(base+"/hhc/policy", route=>{
      const cmd=route.request().postDataJSON();
      assert.equal(admin,true);
      if(cmd.scope==="soul"){
        assert.equal(cmd.action,"load");
        return route.fulfill({json:{version:"initial",text:"Ezra",history:[]}});
      }
      if(cmd.scope==="nas"){
        assert.equal(cmd.action,"load");
        return route.fulfill({json:{version:"initial",text:"NAS-only",history:[]}});
      }
      assert.equal(cmd.scope,"global");
      if (cmd.action==="publish" && cmd.confirm && cmd.text==="updated" && cmd.version==="initial") version="rev1";
      return route.fulfill({json:{version,text:version==="initial"?"default":"updated",history:[]}});
    });
    await page.goto(base+"/");
    assert.equal(await page.evaluate(()=>testRoots[0].getElementById("policy").hidden),!admin);
    if(admin){
      await page.evaluate(()=>{window.p=id=>testRoots[0].getElementById(id);p("policy").click();});
      await page.waitForFunction(()=>p("policyText").value==="default" && !p("policyForm").disabled);
      page.once("dialog", d=>d.accept());
      await page.evaluate(()=>{
        p("policyText").value="updated";
        p("policyText").dispatchEvent(new Event("input"));
        p("policyPublish").click();
      });
      await page.waitForFunction(()=>p("policyMsg").textContent.includes("rev1"));
      const scopes = [["soul","Ezra"],["global","updated"]];
      if(role!=="personal")scopes.unshift(["nas","NAS-only"]);
      assert.equal(await page.evaluate(()=>p("policyScope").closest("label").hidden),false);
      assert.equal(await page.evaluate(()=>p("policyScope").options.length),scopes.length);
      for (const [scope,expected] of scopes){
        await page.evaluate(value=>{
          p("policyScope").value=value;
          p("policyScope").dispatchEvent(new Event("change"));
        },scope);
        await page.waitForFunction(value=>p("policyText").value===value && !p("policyForm").disabled,expected);
      }
      await page.evaluate(()=>p("policyClose").click());
      assert.equal(version,"rev1");
    }
    assert.equal(await page.evaluate(()=>testRoots[0].getElementById("nasChat").hidden),role==="personal");
    if (role!=="personal"){
      await page.fill("#chat-input",role==="user"?"/nas Item":"幫我找一下 NAS Item");
      if(role==="user")await page.press("#chat-input","Enter");
      else await page.click("#send-message-button");
      assert.equal(await page.inputValue("#chat-input"),"");
      assert.equal(await page.evaluate(()=>window.sent),undefined);
      assert.equal(await page.evaluate(()=>testRoots.every(r=>r.mode==="closed")),true);
      assert.equal(await page.evaluate(()=>testRoots[1].getElementById("query").value),"Item");
      await page.evaluate(()=>{
        window.control=id=>testRoots[1].getElementById(id);
        control("root").value="/docs";
        control("enter").click();
      });
      await page.waitForFunction(()=>!control("library").hidden);
      await page.evaluate(()=>control("find").click());
      await page.waitForFunction(()=>control("results").querySelector("button"));
      await page.evaluate(()=>control("results").querySelector("button").click());
      await page.waitForFunction(()=>!control("ask").hidden);
      assert.equal(await page.evaluate(()=>control("consent").checked),false);
      const done=page.waitForResponse(r=>r.url().endsWith("/logout"));
      await page.keyboard.press("Escape");
      await done;
      assert.equal(await page.evaluate(()=>control("content").textContent+control("query").value),"");
      assert.equal(await page.evaluate(()=>localStorage.length+sessionStorage.length),0);
    }
    assert.deepEqual(errors,[]);
  } finally {await browser.close();}
})().catch(e=>{console.error(e);process.exitCode=1;});
