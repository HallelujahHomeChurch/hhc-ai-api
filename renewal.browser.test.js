// Two loopback HTTPS origins. Exercise the real browser redirect, SameSite
// cookies, frame restrictions, logout notification and idle clock.
const { chromium } = require(process.env.MCP_TEST_PLAYWRIGHT);
const assert = require("node:assert/strict");
const fs = require("node:fs");
const https = require("node:https");
const { execFileSync } = require("node:child_process");
const { once } = require("node:events");

(async () => {
  const pem = execFileSync("openssl", ["req","-x509","-newkey","rsa:2048","-nodes","-days","1",
    "-subj","/CN=*.hhc.invalid","-keyout","/dev/stdout"], {stdio:["ignore","pipe","ignore"]});
  const server = https.createServer({key:pem,cert:pem});
  server.listen(0,"127.0.0.1");
  await once(server,"listening");
  const port = server.address().port;
  const ai = "https://ai.hhc.invalid:" + port;
  const account = "https://account.hhc.invalid:" + port;
  const authorize = account + "/api/account/v1/oauth/authorize?prompt=none&client_id=hhc-webui&redirect_uri=" + encodeURIComponent(ai + "/hhc/callback");
  const browser = await chromium.launch({args:["--no-proxy-server","--host-resolver-rules=MAP *.hhc.invalid 127.0.0.1, MAP * ~NOTFOUND"]});
  try {
    const context = await browser.newContext({ignoreHTTPSErrors:true});
    const page = await context.newPage();
    const errors = [], checks = [];
    page.on("pageerror", e => errors.push(e.message));
    await context.addCookies([["__Host-hhc-chat", "fixture", ai], ["sso", "fake", account]].map(([name,value,url]) =>
      ({name,value,url,secure:true,httpOnly:true,sameSite:"Lax"})));
    server.on("request",(req,res)=>{
      const url = new URL(req.url, "https://"+req.headers.host);
      res.setHeader("X-Frame-Options","DENY");
      res.setHeader("Content-Security-Policy","frame-ancestors 'none'; base-uri 'self'; form-action 'self'");
      res.setHeader("Referrer-Policy","no-referrer");
      if (url.href === authorize) {
        if (req.headers.cookie !== "sso=fake") errors.push("SSO cookie");
        res.writeHead(302,{Location:ai+"/hhc/callback?code=fixture"});
        return res.end();
      }
      if (url.origin !== ai || req.headers.cookie !== "__Host-hhc-chat=fixture") errors.push("chat cookie");
      switch(url.pathname) {
        case "/": res.setHeader("Content-Type","text/html; charset=utf-8");
          return res.end('<body><aside><div id="pinned-menu-items-list"></div></aside><textarea id="chat-input"></textarea><script src="/workspace.js" data-session="tab"></script></body>');
        case "/workspace.js": res.setHeader("Content-Type","application/javascript; charset=utf-8");
          return res.end(fs.readFileSync("workspace.js","utf8").replace("https://account.alive.org.tw",account));
        case "/hhc/check":
          if(req.headers["x-document-session"]!=="tab") errors.push("tab");
          checks.push(req.headers["x-document-type"]);
          return res.end(JSON.stringify(checks.length===1?{authorize}:{}));
        case "/hhc/callback":
          if (req.headers.origin || req.headers.referer) errors.push("unexpected redirect headers");
          res.writeHead(204);return res.end();
        case "/favicon.ico":
          res.writeHead(204);return res.end();
        default: errors.push(url.pathname);res.writeHead(404);res.end();
      }
    });
    await page.clock.install();
    await page.goto(ai);
    await page.fill("#chat-input","private draft");
    const done = page.waitForResponse(ai+"/hhc/callback?code=fixture",{timeout:4000});
    await page.clock.fastForward(31000);
    assert.equal((await done).status(),204);
    assert.equal(await page.inputValue("#chat-input"),"private draft");
    const idle = page.waitForResponse("**/hhc/check",{timeout:2000});
    await page.clock.fastForward(660000);
    await idle;
    assert.deepEqual(checks,["renew",""]);
    const second = await context.newPage();
    await second.goto(ai);
    await second.evaluate(()=>new BroadcastChannel("hhc-session-ended").postMessage("logout"));
    await page.getByText("登入已結束，點此重新登入").waitFor({timeout:2000});
    assert.equal(await page.locator("#chat-input").count(),0);
    assert.deepEqual(errors,[]);
    console.log("silent callback, draft, idle limit, cross-tab logout passed");
  } finally {await browser.close(); server.close();}
})();
