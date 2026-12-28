// Isolated from the conversation and attachment DOM. Never auto-submit a
// suggestion or expose a business capability to model-produced markup.
;(() => {
  'use strict'
  const call = (op, input = {}) => window.hhcPost('/hhc/agent/' + op, input)
  const labels = {
    id: '對象或完整 ID',
    pdf: '週報版本',
    title: '標題',
    description: '說明（選填）',
    name: '名稱',
    body: '內文',
    date: '顯示日期',
    time: '預定時間（台北）',
    from: '開始日期',
    to: '結束日期',
    origin: '影片來源',
    scope: '適用對象',
    target: '目標語言',
    channel: '通知管道',
    subject: '主旨',
  }
  const choices = {
    channel: { email: '電子郵件給電子報訂閱者', web_push: '推播給所有訂閱者，點擊開啟首頁' },
    scope: { common: '一般使用者', 'verified-member': '認證會員' },
    target: { en: '英文', ja: '日文', ko: '韓文' },
    origin: { all: '全部影片', live: '直播及回放', upload: '上傳錄影' },
  }
  const host = document.createElement('div')
  document.body.append(host)
  const root = host.attachShadow({ mode: 'closed' })
  root.innerHTML = `<style>
    *{box-sizing:border-box}
    dialog{color-scheme:light;background:#f7f8f7;color:#1e3335;font:16px/1.6 system-ui,sans-serif;border:0;border-radius:18px;margin:auto;padding:1rem;width:min(580px,96vw);max-height:90dvh;overflow:auto}
    dialog::backdrop{background:rgba(16,30,35,.53)}
    header{display:flex;align-items:center;justify-content:space-between;gap:1rem}
    h1{font-size:1.2rem;margin:0}
    label,p,small{display:block;margin:.6rem 0}
    small{color:#516667}
    input,button,select,textarea{font:inherit;color:inherit;border:1px solid #c5d3d0;border-radius:12px;background:white;min-height:44px;padding:.5rem .7rem;width:100%}
    textarea{resize:vertical;min-height:7rem}
    button{width:auto;cursor:pointer}
    button:hover{background:#edf5f2}
    button:disabled{opacity:.5;cursor:default}
    .primary{background:#146457;color:white;font-weight:600}
    #list{display:grid;grid-template-columns:repeat(auto-fit,minmax(min(220px,100%),1fr));gap:.5rem}
    #list button{text-align:left}
    article{white-space:pre-wrap;overflow-wrap:anywhere;unicode-bidi:plaintext;border-left:3px solid #146457;padding:.6rem;background:white}
    fieldset{min-width:0;margin:0;padding:0;border:none}
  </style>
  <dialog aria-labelledby="heading"><header><h1 id="heading">後台操作</h1><button id="close">關閉</button></header>
  <p role="status"></p><fieldset></fieldset></dialog>`
  const dialog = root.querySelector('dialog'),
    controls = root.querySelector('fieldset')
  const status = root.querySelector('p'),
    heading = root.querySelector('h1')
  let generation = 0,
    tools = [],
    writing = false
  function element(tag, text = '') {
    const el = document.createElement(tag)
    el.textContent = text
    return el
  }
  function button(text, fn, primary = false) {
    const btn = element('button', text)
    if (primary) btn.className = 'primary'
    btn.type = 'button'
    btn.onclick = fn
    return btn
  }
  function clear(label) {
    heading.textContent = label
    status.textContent = ''
    controls.replaceChildren()
    dialog.scrollTop = 0
  }
  root.getElementById('close').onclick = () => {
    if (!writing) dialog.close()
  }
  dialog.oncancel = (e) => {
    if (writing) e.preventDefault()
  }
  function reset() {
    generation++
    clear('後台操作')
    tools = []
  }
  dialog.onclose = () => { if (!dialog.open) reset() }
  window.addEventListener('pagehide', reset)
  async function run(task, confirming = false) {
    if (controls.disabled) return
    const current = ++generation
    controls.disabled = true
    status.textContent = confirming ? '送出中，請勿重複操作。' : '核對權限與資料中…'
    writing = confirming
    root.getElementById('close').disabled = writing
    try {
      const next = await task()
      if (current === generation && dialog.open) {
        status.textContent = ''
        next()
      }
    } catch (err) {
      if (current !== generation || !dialog.open) return
      if (confirming) {
        controls.replaceChildren(button('返回工作清單', menu))
        status.textContent =
          err.status === 422
            ? '權限、資料已變動或預覽過期，請重新核對。'
            : '無法確認是否已送出。請先到後台查看結果，勿重複操作。'
      } else status.textContent = '目前無法處理。請核對權限、內容與狀態，或返回後台查看。'
    } finally {
      if (current === generation) {
        controls.disabled = false
        writing = false
        root.getElementById('close').disabled = false
      }
    }
  }
  // Match a single local topic and action. Only a catalogue ID can reach CMS.
  function intent(text) {
    const q = text
      .normalize('NFKC')
      .replace(/「[^」]*」|"[^"]*"|\s/g, '')
      .replace(/取消發[布佈]/g, '下架')
    if (
      q.length > 100 ||
      /不要|不准|未|別|禁止|沒有|怎麼|如何|為何|年會|報名|付款|名單|密碼|金鑰|@|https?:/.test(q)
    )
      return []
    const topics = {
      news: /公告|消息|新聞/,
      pages: /網站|首頁|頁面/,
      legal: /隱私|條款/,
      bulletins: /週報|周報|PDF/i,
      recordings: /錄影|影片|影音/,
      live: /直播/,
      notifications: /通知|電子報|推播/,
      schedules: /排程/,
      members: /會籍|入會/,
      units: /組織|小組|單位/,
      meetings: /聚會/,
      resources: /場地|車輛|教室/,
      bookings: /預約|借車|借用/,
      rosters: /值班/,
      users: /帳號|使用者/,
      roles: /角色/,
      principals: /服務帳號|服務身分/,
      groups: /群組/,
      files: /檔案/,
      audit: /稽核/,
      correction: /更正/,
      donations: /沙盒/,
      analytics: /分析|統計/,
      video_trace: /影音調查|影片調查/,
      paper_trace: /週報調查|周報調查/,
      overview: /我的授權|我的權限/,
    }
    const verbs = {
      create: /新增|建立|新建|起草|建一|排一/,
      update: /更改|修改|更名|更新|改名|編輯/,
      publish: /發[布佈]|上架|刊登|上線/,
      withdraw: /撤下|下架|撤回/,
      translate: /翻譯|簡中|簡體|英文|日文|韓文/,
      inspect: /查詢|查看|檢查|核對|分析|統計|進度/,
      approve: /核准|同意|批准|通過/,
      reject: /駁回|拒絕|退回/,
      enable: /啟用|恢復/,
      disable: /停用|暫停|停權/,
      retry: /重試|重跑|重新掃描|重新處理/,
    }
    const match = (map) => Object.keys(map).filter((k) => map[k].test(q))
    const names = new Set(match(topics))
    for (const [a, b] of [
      ['bookings', 'resources'],
      ['principals', 'users'],
      ['schedules', 'notifications'],
      ['analytics', 'recordings'],
      ['paper_trace', 'bulletins'],
      ['video_trace', 'recordings'],
      ['groups', 'files'],
    ]) {
      if (names.has(a)) names.delete(b)
    }
    const actions = match(verbs)
    if (names.size !== 1 || actions.length > 1) return []
    const topic = [...names][0]
    if (!actions.length && topic === 'news' && q.includes('草稿')) {
      return tools.filter((t) => ['news.create', 'news.update'].includes(t.ID))
    }
    if (actions[0] === 'translate' && /英文|日文|韓文/.test(q)) actions[0] = 'foreign'
    return tools.filter((t) => t.ID === topic + '.' + actions[0])
  }
  function menu() {
    clear('後台操作')
    const search = element('input'),
      list = element('div')
    search.type = 'search'
    search.placeholder = '想處理什麼？例如「核准預約」'
    search.setAttribute('aria-label', '尋找後台工作')
    list.id = 'list'
    const ai = button('請 AI 建議工作', () =>
      run(async () => {
        const candidates = intent(search.value)
        const draft = candidates.length === 2
        const tool = draft
          ? /整理|修改|現有|更新/.test(search.value)
            ? 'news.update'
            : 'news.create'
          : candidates[0].ID
        const answer = await call('suggest', { tool, values: { intent: draft ? 'draft' : 'task' } })
        const target = candidates.find((t) => t.ID === answer.tool)
        if (!target) throw Error()
        return () => {
          list.replaceChildren(button('建議 · ' + target.Label, () => open(target), true))
        }
      }),
    )
    function filter() {
      const q = search.value
        .trim()
        .toLowerCase()
        .replace(/幫我|請|想要|我要|一下|的|\s/g, '')
        .replaceAll('上架', '發布')
        .replaceAll('周報', '週報')
        .replaceAll('公告', '消息')
      list.replaceChildren()
      const candidates = intent(search.value)
      for (const tool of tools) {
        if (candidates.includes(tool) || [...q].every((ch) => tool.Label.toLowerCase().includes(ch)))
          list.append(button(tool.Label, () => open(tool)))
      }
      ai.hidden = !candidates.length
      status.textContent = list.childElementCount ? '' : '查無符合權限的工作，請改用其他關鍵字。'
    }
    search.oninput = filter
    controls.append(
      search,
      element('small', '依你的權限列出可用工作。搜尋在本機進行，AI 建議只傳工作代碼，可能使用額度。'),
      ai,
      list,
    )
    filter()
    search.focus()
  }
  function open(tool) {
    run(async () => {
      const { options } = await call('choices', { tool: tool.ID })
      return () => {
        clear(tool.Label)
        controls.append(button('返回工作清單', menu))
        if (options?.length === 0) {
          status.textContent = '目前清單沒有可操作的項目。'
          return
        }
        if (tool.ID === 'news.update')
          controls.append(element('small', '標題與內文至少填寫一項，留空會保留原文。'))
        const fields = {}
        for (const key of tool.Fields.split(' ').filter(Boolean)) {
          const label = element('label', labels[key])
          const select =
            key === 'id' || key === 'pdf'
              ? options
              : choices[key] && Object.entries(choices[key]).map(([ID, Label]) => ({ ID, Label }))
          const field = element(
            select ? 'select' : ['body', 'description'].includes(key) ? 'textarea' : 'input',
          )
          if (select) {
            field.append(new Option('請選擇', ''))
            for (const item of select) field.append(new Option(item.Label, item.ID))
          } else {
            if (field.tagName === 'INPUT')
              field.type =
                key === 'time' ? 'datetime-local' : ['from', 'to', 'date'].includes(key) ? 'date' : 'text'
            field.maxLength = { body: 100000, description: 5000 }[key] || 200
          }
          field.required =
            key !== 'description' && !(tool.ID === 'news.update' && ['title', 'body'].includes(key))
          fields[key] = field
          label.append(field)
          controls.append(label)
        }
        controls.append(
          button(
            '核對內容',
            () => {
              if (Object.values(fields).some((el) => !el.reportValidity())) return
              const values = Object.fromEntries(
                Object.entries(fields).map(([key, el]) => [key, el.value.trim()]),
              )
              const input = { tool: tool.ID, values }
              run(async () => {
                const response = await call('preview', input)
                return () => review(tool, input, response)
              })
            },
            true,
          ),
        )
      }
    })
  }
  function review(tool, input, { summary, ticket }) {
    clear(tool.Label)
    for (const line of summary) controls.append(element('article', line))
    controls.append(button(ticket ? '取消' : '返回工作清單', menu))
    if (!ticket) return
    controls.append(element('small', '請在兩分鐘內核對對象及影響。按下確認後會以你的帳號執行。'))
    controls.append(
      button(
        '確認' + tool.Label,
        (event) => {
          if (!event.isTrusted || !navigator.userActivation.isActive) return
          run(async () => {
            const result = await call('confirm', { ...input, ticket })
            return () => review(tool, input, result)
          }, true)
        },
        true,
      ),
    )
  }
  window.openHHCAgent = async (id, signal) => {
    if (dialog.open || signal?.aborted) return
    signal?.addEventListener('abort', reset, {once:true})
    controls.disabled = false
    dialog.showModal()
    let target
    await run(async () => {
      const result = await call('tools')
      return () => {
        tools = result.tools
        if (!id) return menu()
        target = tools.find(tool => tool.ID === id)
        if (!target) {
          status.textContent = '指定工作已停用或無權操作，請重新選擇。'
          controls.replaceChildren(button('返回工作清單', menu))
        }
      }
    })
    if (target && dialog.open && !signal?.aborted) open(target)
  }
})()
