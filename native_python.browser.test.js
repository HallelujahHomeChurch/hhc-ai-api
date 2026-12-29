const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const { chromium } = require(process.env.MCP_TEST_PLAYWRIGHT);
const { transformSync } = require(process.env.MCP_TEST_ESBUILD);

const origin = process.env.HHC_PYODIDE_FIXTURE_ORIGIN;
const source = fs.readFileSync(path.join(process.env.HHC_PYODIDE_UPSTREAM,
  'src/lib/pyodide/pyodideSandboxHost.ts'), 'utf8');
const nativeSandbox = transformSync(source, {
  loader: 'ts', format: 'iife', globalName: 'NativeWebUISandbox'
}).code;

(async () => {
  const browser = await chromium.launch({ args: ['--no-proxy-server'],
    ...(process.env.HHC_PYODIDE_CHROMIUM ? { executablePath: process.env.HHC_PYODIDE_CHROMIUM } : {}) });
  try {
    const context = await browser.newContext({ ignoreHTTPSErrors: true });
    const offsite = [];
    await context.route('**/*', async route => {
      const url = new URL(route.request().url());
      if (url.origin !== origin) {
        offsite.push(url.origin);
        return route.abort();
      }
      return route.continue();
    });
    await context.addCookies([{ name: '__Host-hhc-chat', value: 'fixture', url: origin,
      secure: true, httpOnly: true, sameSite: 'Lax' }]);
    const page = await context.newPage();
    await page.goto(origin);
    await page.addScriptTag({ content: nativeSandbox });
    await page.evaluate(() => {
      window.worker = new NativeWebUISandbox.PyodideSandboxHost();
      window.runPython = (code, packages = [], files = []) => new Promise((resolve, reject) => {
        const id = crypto.randomUUID();
        const timer = setTimeout(() => reject(new Error('Python timeout')), 120000);
        const listener = event => {
          if (event.data.id !== id) return;
          worker.removeEventListener('message', listener);
          clearTimeout(timer);
          resolve(event.data);
        };
        worker.addEventListener('message', listener);
        worker.postMessage({ id, type: 'execute', code, packages, files });
      });
      window.acceptPython = async result => (await fetch('/_fixture/ack', {
        method: 'POST', headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify([{ stdout: result.stdout ?? null, stderr: result.stderr ?? null,
          result: result.result ?? null }])
      })).status;
    });
    assert.equal(await page.locator('iframe[title=pyodide-sandbox]').getAttribute('sandbox'), 'allow-scripts');

    const standard = await page.evaluate(() => runPython('import json, math\nprint(json.dumps({"sqrt":math.sqrt(81)}))\n2+2'));
    assert.equal(standard.result, 4);
    assert.match(standard.stdout, /"sqrt": 9\.0/);
    assert.equal(standard.stderr, null);
    assert.equal(await page.evaluate(result => acceptPython(result), standard), 204);

    const chart = await page.evaluate(() => runPython(
      'import numpy as np\nimport matplotlib.pyplot as plt\nprint(int(np.arange(4).sum()))\nplt.plot([1,2,3],[3,1,2])\nplt.show()',
      ['numpy', 'matplotlib']));
    assert.equal(chart.stderr, null);
    assert.match(chart.stdout, /6\n/);
    assert.match(chart.stdout, /data:image\/png;base64,iVBOR/);
    assert.equal(await page.evaluate(result => acceptPython(result), chart), 204);

    const office = await page.evaluate(() => runPython([
      'from pptx import Presentation', 'from docx import Document', 'from openpyxl import Workbook',
      'from zipfile import ZipFile',
      'p = Presentation()', 'slide = p.slides.add_slide(p.slide_layouts[5])', 'slide.shapes.title.text = "Fixture"',
      'p.save("/mnt/uploads/demo.pptx")',
      'd = Document()', 'd.add_paragraph("Fixture")', 'd.save("/mnt/uploads/demo.docx")',
      'w = Workbook()', 'w.active["A1"] = 42', 'w.save("/mnt/uploads/demo.xlsx")',
      'for name, part in [("demo.pptx","ppt/slides/slide1.xml"),("demo.docx","word/document.xml"),("demo.xlsx","xl/worksheets/sheet1.xml")]:',
      '    with ZipFile("/mnt/uploads/"+name) as f:', '        assert part in f.namelist()', '    print(name)',
    ].join('\n'), ['python-pptx', 'python-docx', 'openpyxl']));
    assert.equal(office.stderr, null);
    assert.match(office.stdout, /demo\.pptx\ndemo\.docx\ndemo\.xlsx/);
    assert.equal(await page.evaluate(result => acceptPython(result), office), 204);
    // Mount the same {name, data: ArrayBuffer} payload used by +layout.svelte.
    const mounted = await page.evaluate(async () => {
      const data = await new Promise((resolve, reject) => {
        const id = crypto.randomUUID();
        const listener = event => {
          if (event.data.id !== id) return;
          worker.removeEventListener('message', listener);
          if (!event.data.data) reject(new Error(event.data.error));
          else resolve(event.data.data);
        };
        worker.addEventListener('message', listener);
        worker.postMessage({ id, type: 'fs:read', path: '/mnt/uploads/demo.xlsx' });
      });
      return runPython([
        'import csv', 'from openpyxl import load_workbook',
        'n = int(open("/mnt/uploads/週報.txt").read())',
        'n += int(next(csv.reader(open("/mnt/uploads/values.csv")))[1])',
        'n + load_workbook("/mnt/uploads/input.xlsx").active["A1"].value'
      ].join('\n'), ['openpyxl'], [
        { name: '週報.txt', data: new TextEncoder().encode('3').buffer },
        { name: 'values.csv', data: new TextEncoder().encode('a,7').buffer },
        { name: 'input.xlsx', data }
      ]);
    });
    assert.equal(mounted.stderr, null);
    assert.equal(mounted.result, 52);
    assert.equal(await page.evaluate(result => acceptPython(result), mounted), 204);
    // Exercise the same browser-local file read and Blob download used by
    // upstream PyodideFileNav, without posting document bytes to the AI API.
    const download = page.waitForEvent('download');
    await page.evaluate(() => new Promise((resolve, reject) => {
      const id = crypto.randomUUID();
      const listener = event => {
        if (event.data.id !== id) return;
        worker.removeEventListener('message', listener);
        if (!event.data.data) return reject(new Error(event.data.error));
        const link = document.createElement('a');
        link.download = 'demo.pptx';
        link.href = URL.createObjectURL(new Blob([event.data.data]));
        link.click();
        setTimeout(() => URL.revokeObjectURL(link.href), 100);
        resolve();
      };
      worker.addEventListener('message', listener);
      worker.postMessage({ id, type: 'fs:read', path: '/mnt/uploads/demo.pptx' });
    }));
    const outputFile = await download;
    assert.equal(outputFile.suggestedFilename(), 'demo.pptx');
    const zip = fs.readFileSync(await outputFile.path());
    assert.equal(zip.subarray(0, 4).toString('hex'), '504b0304');
    assert(zip.length > 1000 && zip.length < 8 * 1024 * 1024);

    // A separate loopback origin is intercepted by the fixture if the
    // sandbox policy ever permits this request to reach the network.
    const restricted = await page.evaluate(() => runPython([
      'import js',
      'try:', '    await js.fetch("https://127.0.0.1:18443/fixture")',
      'except Exception:', '    print("blocked")'
    ].join('\n')));
    assert.match(restricted.stdout, /blocked/);
    const isolation = await page.evaluate(fixtureOrigin => runPython([
      'import js',
      'try:', '    _ = js.parent.document.cookie', '    print("parent accessible")',
      'except Exception:', '    print("parent denied")',
      'try:', '    _ = js.localStorage.length', '    print("storage accessible")',
      'except Exception:', '    print("storage denied")',
      'try:', `    r = await js.fetch(${JSON.stringify(fixtureOrigin + '/api/v1/auths/')})`,
      '    print("sensitive status", r.status)', 'except Exception:', '    print("sensitive denied")',
    ].join('\n')), origin);
    assert.equal(isolation.stderr, null);
    assert.match(isolation.stdout, /parent denied/);
    assert.match(isolation.stdout, /storage denied/);
    assert.match(isolation.stdout, /sensitive denied|sensitive status 403/);
    // Simulate Account B receiving a new authenticated shell in the same
    // browser context. The old tab's check now returns 403.
    const second = await context.newPage();
    await second.goto(origin + '/_fixture/second');
    await page.getByText('登入已結束，點此重新登入').waitFor({ timeout: 3000 });
    assert.equal(await page.locator('iframe[title=pyodide-sandbox]').count(), 0);
    await second.addScriptTag({content: nativeSandbox});
    const fresh = await second.evaluate(() => new Promise(resolve => {
      const worker = new NativeWebUISandbox.PyodideSandboxHost();
      const id = crypto.randomUUID();
      worker.addEventListener('message', event => {
        if (event.data.id === id) resolve(event.data);
      });
      worker.postMessage({ id, type: 'execute', packages: [],
        code: 'import os\nos.listdir("/mnt/uploads")' });
    }));
    assert.equal(fresh.stderr, null);
    assert.deepEqual(fresh.result, []);
    await second.evaluate(() => fetch('/api/v1/auths/signout', {method:'POST'}).then(r => r.ok));
    assert.equal(await second.locator('iframe[title=pyodide-sandbox]').count(), 0);
    assert.deepEqual(offsite, []);
    console.log('Pinned upstream Pyodide opaque iframe: stdlib, NumPy, PNG, TXT/CSV/XLSX input, PPTX/DOCX/XLSX, browser download, private API denial and fresh filesystem passed offline.');
  } finally {
    await browser.close();
  }
})().catch(error => { console.error(error.message); process.exitCode = 1; });
