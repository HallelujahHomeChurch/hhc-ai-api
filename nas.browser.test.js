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
    let check, resume;
    const pending = new Promise(resolve => {resume = resolve;});
    await page.route("**/hhc/nas/*", async route => {
      const op=route.request().url().split("/").pop();
      const data={
        login:{expires:Math.floor(Date.now()/1000)+300},
        search:{files:[{name:"<img src=boom>.pdf",handle:"fixture",modified:1,size:30}]},
        read:{text:"<script>window.fail=true</script>"},logout:{}
      };
      if(op==="login" && role!=="personal")await pending;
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
    await page.evaluate(()=>window.dispatchEvent(new Event("blur")));
    assert(await page.locator("#reader").isHidden());
    await page.evaluate(()=>window.dispatchEvent(new Event("focus")));
    await page.waitForFunction(()=>document.getElementById("content").textContent==="");
    await page.waitForSelector("#content",{state:"hidden"});
    assert(check);
    assert.equal(await page.textContent("#content"),"");
    assert.equal(await page.textContent("#results"),"");
    assert.deepEqual(errors,[]);
  } finally {await browser.close();}
})().catch(e=>{console.error(e);process.exitCode=1;});
