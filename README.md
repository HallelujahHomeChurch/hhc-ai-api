# HHC AI API

私有推論服務，供 LINE Harness、CMS、週報 PDF、離線評估、後台同工助理及 Open WebUI 使用。設計與驗收順序見 [架構](ARCHITECTURE.md)。PR CI 產出已驗證的映像與範本，合併後受保護流程核對完全相同的原始碼樹，再發布既有映像至 ACR。沒有自動開通流量。

## 存取管理

原始碼公開，推論介面限內部服務使用。取得程式碼或 GitHub 權限都不會取得服務憑證或模型額度。除健康檢查外，每個工作用途必須符合下表的呼叫身分。後台使用者權限和 LINE 群籍仍由各來源在呼叫前查驗。持有有效服務憑證且能連到私網的程式即可使用該身分允許的功能，請限制憑證讀取及網路來源。

正式值只在執行時由祕密管理系統注入。禁止將金鑰、私有連線字串或真實請求加入 Git、映像、測試資料或 PR。測試內的固定值都是合成資料，禁止套用到正式環境。若發現外洩，先撤銷或輪替受影響憑證，再處理歷史記錄及核對用量。

登入及後續資料請求以 HHC Account 目前的有效身分判定。僅全域角色 `admin` 有管理權。staff 模式也接受明確具 `ai:webui:use` 的一般同工。萬用權限及舊 `ai:webui:admin` 均不能單獨登入。角色變更後須重新登入。

聊天室只在目前分頁已驗證的個人工作階段回應顯示 HHC Account 暱稱與已驗證信箱。無暱稱時使用已驗證信箱，兩者皆無時顯示「HHC 同工」。內部身分、檔案及權限仍綁定固定帳號 ID。正式信箱不寫入 Open WebUI 帳號資料表，不自動帶入提示詞。

瀏覽器網站名稱為「助理｜哈利路亞家教會」，favicon 沿用 `api-gateway/www/favicon.ico`，包含其原始圖示及對應的瀏覽器格式。

## 個人記憶

Open WebUI 原生記憶預設開啟，同工可在「設定 → 個人化」自行停用。一般聊天可依本人記憶跨對話沿用偏好，Ezra 在聊天中依全域規則自動學習常用語言、篇幅與排版，其他偏好由本人要求記住。可以查看、編輯及刪除自己的記憶。

- 臨時和本機對話不啟用記憶。原生背景回顧每十輪檢視一般對話，依本人記憶設定學習偏好，相關模型呼叫計入共用額度。本人可隨時清除或停用。
- 原生記憶及向量存於既有 WebUI PostgreSQL，以本人身分查詢。向量走 AI API 的 text-embedding-3-small，計入既有用量。
- 首次明確開啟原生記憶會將原先已啟用的偏好移轉一次，保留加密來源以便回復。移轉前僅沿用既有已啟用偏好，自動學習由原生記憶處理。未開啟的舊偏好不自動移轉。左側「既有記憶偏好（移轉用）」可在移轉前核對及編輯。

## 個人附件

一般聊天可在原生輸入框上傳 TXT、Markdown、CSV、PDF、DOCX、PPTX 及 XLSX，使用文件文字進行分析。原生上傳每檔上限 25 MiB，同一對話最多十份附件。單次模型請求仍受內容長度上限約束，PDF 原生文字辨識另有 8 MiB 和 120,000 字元上限。附件保存在個人工作區，重新開啟對話後可續用。只有本人可以存取並在設定的檔案管理員刪除。暫時對話不提供附件。

啟用圖片理解後，可分次上傳 PNG 或 JPEG 並輸入問題。圖片上限為 1,600 萬像素，系統只保存移除中繼資料、最長邊不超過 768 像素的 PNG。每次推論只傳送最新一張圖片，換圖後仍保留先前的文字對話。刪除最新圖片後不會自動使用舊圖，請重新上傳要看的圖片。

## 服務邊界

由受控的內部 HTTPS 入口終止 TLS。應用程式只在隔離網段以 HTTP 監聽 PORT，預設 8080。禁止建立公開路由或記錄請求內容、授權標頭、回應及查詢參數。健康檢查使用 GET /healthz，資料庫就緒檢查使用 GET /readyz。兩者都不做推論。

呼叫端送 POST `/priv/v1/{workload}/responses`，使用 JSON、各用途的 Bearer 服務憑證和每次新請求獨立的 UUID v4 `X-Request-ID`。成功時讀取 `X-AI-Provider` 及 `X-AI-Model`，兩者代表路由與設定的模型或部署。上游回傳的修訂版另見 Responses 的 model。只收非串流、store=false、無背景處理的請求。LINE 可傳入本地函式定義，WebUI 專用的調度請求由服務附加固定的選項函式。另允許 PDF 辨識、評估和私人文件的單張內嵌 PNG。權限、實際工具、結果驗證及發布都由來源服務處理。

| workload | 來源 | 服務憑證 | 最大輸出 tokens | 期限 |
| --- | --- | --- | ---: | ---: |
| translation | CMS 翻譯 | AI_CMS_TOKEN | 16384 | 40 秒 |
| summary | CMS 摘要 | AI_CMS_TOKEN | 4096 | 40 秒 |
| classification | PDF 分類 | AI_PDF_TOKEN | 4096 | 40 秒 |
| recognition | PDF 辨識、驗證、修復 | AI_PDF_TOKEN | 16384 | 90 秒 |
| assistant | 後台工作選項建議 | AI_ASSISTANT_TOKEN | 256 | 6 秒 |
| line | LINE 群組與預約 | AI_LINE_TOKEN | 2048 | 40 秒 |
| embedding | LINE 索引和查詢 | AI_EMBEDDING_TOKEN | 0 | 40 秒 |
| evaluation | 週報離線評估 | AI_EVAL_TOKEN | 16384 | 90 秒 |
| webui | 同工對話與文件 | AI_WEBUI_TOKEN | 4096 | 40 秒 |

評估須攜帶 X-AI-Expected-Revision，指定的完整模型修訂須同時符合路由設定和提供者回應。向量只收 POST /priv/v1/embedding/embeddings，兩端固定 text-embedding-3-small 與 1536 維，兩端輸入費率必須與 LINE v1 的每百萬 tokens 20,000 微美元相同，輸出費率設為 0。這是內部估算契約，若核定費率不同，須同步更新兩端並驗證後才能啟用。X-AI-Embedding-Version 必須是 shared-text-embedding-3-small-v1，沿用下方 LINE 續行規則。先驗證兩邊向量空間和費率，再以新索引回填及評估。

同工可從 Open WebUI 工作區 Skills 建立私人文字指令，聊天由模型自動探索使用，也可輸入 `$` 指定。每個 Skill 限單一 SKILL.md，最多 32,000 UTF-8 位元組。請勿放入密碼或個資。私人技能禁止直接分享、匯入程式、外部工具及權限修改。登入後顯示 HHC Account 的名稱、已驗證信箱和允許來源的公開頭像，沒有合適的圖片時沿用原生預設圖。

從左側「教會設定與服務」進入「共用 Skills」。HHC 全域管理員可以發布、更新或下架，每次都要確認。只有已獲准登入的同工可用，輸入 `$` 選取，或複製為獨立的私人版本。請使用全站唯一名稱。下架會停用原版並撤回讀取權，既有私人副本不連動。發布使用固定的內部擁有者及唯讀授權，建立後立即撤回內部管理角色。同工帳號不會取得原生管理權，技能無法新增工具或代替網站操作確認。

目前未連結個人 ChatGPT 訂閱。授權同工登入後即可使用教會共用 OpenAI API，無須另填金鑰。左側「教會設定與服務」會顯示聊天額度來源。

一般聊天使用 GET /priv/v1/webui/models 和 POST /priv/v1/webui/chat/completions，支援 Open WebUI Native Function Calling 的函式宣告、工具呼叫及工具結果。私人 POST /priv/v1/webui/embeddings 提供 Native Memory 等功能的固定 1536 維 embedding。模型選單預設為 GPT-6 Luna（便宜，沿用 hhc-chat），另有 GPT-6.1 Terra、GPT-6.2 Sol（中價）與 GPT-6.3 Astra（高價）。四款共享同一個 webui 並行限制和兩個供應商的月預算。只有上游明確表示額度用完時才切至 Azure 同款部署。文件工作區固定使用 Luna。支援文字訊息及文件模式的一張受限 PNG。帳本結算後才回傳完整內容或相容的 SSE 事件，不會逐字輸出。只接受標準 function tools 與四款已核准聊天模型；實際工具執行由 Open WebUI/MCP 服務處理，AI API 保持模型路由與用量結算。拒絕可任意執行或路由的提供者工具、自訂上游參數與未支援的內容。登入、權限、私網與開通條件見 [基礎設施](infra/README.md)。

所有新請求先透過固定的 CONNECT Proxy 和官方 OpenAI Go SDK 呼叫 Responses 或 Embeddings。只接受明確的 429 餘額、配額或強制支出上限錯誤，最多轉 Azure 一次。不因一般限流、超時、5xx、驗證失敗、無法連線、未判明的錯誤或本地預算不足切換。新請求會再試 OpenAI，補值無須重啟。詳見 [支出限制](https://developers.openai.com/api/docs/guides/spend-limits) 與 [預付點數說明](https://help.openai.com/en/articles/8264644-how-can-i-set-up-prepaid-billing)。

LINE 同時送 X-AI-Expected-OpenAI 與 X-AI-Expected-Azure，核對本地費率適用的模型。僅當服務回 409、X-AI-Continue 為 azure 且 X-AI-Outcome 為 unbilled 才能重新查驗權限和剩餘呼叫次數。沿用原始內容、識別碼及整體期限，另帶 X-AI-Continue 為 azure。伺服器驗證以該來源憑證計算的 HMAC，資料庫只接受十秒內的一次續行。過期且確認未使用回 410 unbilled。其他 409 禁止重送，不可假設未計費。

## 設定與帳務

- AI_DATABASE_URL 指向專用 PostgreSQL。只在核准的新環境或隔離測試資料庫執行 `go run . migrate` 建立資料表。執行身分只需查詢與新增、更新資料，另以唯讀身分執行 `go run . report` 查閱當月彙總。正式遷移、祕密交付、網路與監控另行審核。
- 各來源使用不同的高熵憑證，限 32 至 256 個英數或下列符號 `_.~-`。呼叫端設定 HHC_AI_URL 與相對應的 HHC_AI_CMS_TOKEN、HHC_AI_PDF_TOKEN、HHC_AI_ASSISTANT_TOKEN 或 HHC_AI_LINE_TOKEN。不可轉送使用者的權杖或讓前端取得服務身分。
- AI_OPENAI_API_KEY 是九種工作共用的唯一主金鑰。AI_OPENAI_PROXY_URL 為必填 HTTP 或 HTTPS 來源，不得內嵌帳密或路徑。AI_AZURE_ENDPOINT 使用核准的 Azure 資源 HTTPS 根網址，搭配受控身分 AZURE_CLIENT_ID 和 AI_AZURE_POLICY，設定 AI_AZURE_API_KEY 時拒絕啟動。Azure 不走主服務 Proxy。部署前應確認實際權限、模型、費率與資料處理條款。
- AI_ROUTES_JSON 只開放列出的用途。範例是合成設定，無有效金鑰或正式價格。OpenAI.Model 指上游模型，Azure.Model 指部署名稱。翻譯與摘要可下調 MaxOutput，其他用途必須等於表中上限。recognition 的設定保留 gpt-6.1-terra-2026-10-26 作為舊客戶端和 Azure 的版本基準。新版 CMS 送出 X-AI-Recognition-Route 為 terra-v2 時，僅 OpenAI 使用一般版 gpt-6.1-terra，服務核對回應模型，帳本和回應標頭記錄實際請求模型。Azure 若回傳部署名稱，只接受 CMS 發版檢查已固定版本並關閉自動升級的 hhc-bulletin-ai。推論 POST 使用其他值、重複標頭或其他用途指定此標頭一律拒絕。離線評估繼續使用指定修訂，沒有該版本的供應商無法通過驗證。
- AI_OPENAI_MONTHLY_MICROS 和 AI_AZURE_MONTHLY_MICROS 都是正整數，以百萬分之一美元計。正式範本的 OpenAI 每月 US$10、Azure US$5，依台北月份跨副本共用預算，先按請求位元組數加額外空間及輸出上限保守預留，再以實際 tokens 和每百萬 tokens 費率估算。未設定快取讀取費率時以輸入價計，短寫入預設輸入價，長寫入預設短寫入價。快取費率必須由維運核實。
- pending 或 unknown 保留預算，人工核對供應商使用量後才可調整，不可自動重試。報表不含內容。LINE 保有本地安全限制，兩邊金額不能相加。估計支出與供應商點數餘額不同，啟用前須確認自動加值與硬上限。上游執行限制可能延遲，無法保證零超支。

```json
{
  "assistant": {
    "OpenAI": {"Model":"fixture-primary","InputMicrosPerMillion":1000000,"OutputMicrosPerMillion":2000000,"CachedInputMicrosPerMillion":100000,"CacheWriteMicrosPerMillion":1200000,"CacheWriteLongMicrosPerMillion":2000000},
    "Azure": {"Model":"fixture-deployment","InputMicrosPerMillion":1000000,"OutputMicrosPerMillion":2000000},
    "MaxOutput":256
  }
}
```

### 選用的用途預算

未設定 AI_BUDGET_JSON 時維持原本供應商上限。啟用後，以台北月及微美元計算。以下為合成測試值。

```json
{"total":150,"workloads":{"line":{"cap":90,"openai":40},"recognition":{"cap":60,"azure":20},"evaluation":{"cap":10}}}
```

total 是兩家合計上限，cap 是該用途跨供應商上限。選填的 openai、azure 分別為該用途在各供應商的保留額度，僅同一用途在該供應商的用量可抵銷，未用部分不外借。未列出的用途受供應商及 total 限制並僅用剩餘共用額度。WebUI 各模型統一使用 webui。保留額度不保證可完成請求，請為單次最大預留和跨供應商切換留足空間。超限回 429，不觸發備援。

啟用前先按尖峰與週報批次核定上限，檢查月中既有用量與未結清款項。使用交易鎖及既有帳本，每次預留會彙總當月資料，需先以預期月末資料量測試延遲。部署時先讓所有副本支援新契約，再暫停接單、排空舊請求、一致套用設定並確認所有接單版本後恢復流量。變更及回復同樣須排空。新舊策略混用無法隔離額度。[範本與離線預覽](infra/README.md)已支援選配政策，既有服務須另審啟用。

## 驗證

使用 go.mod 指定的工具鏈。AI_TEST_DATABASE_URL 必須是可建立和刪除測試 schema 的一次性 PostgreSQL URL。未提供時會略過資料庫與本機 SDK 完整流程。另提供 AI_TEST_CMS 和 AI_TEST_LINE 兩個絕對路徑可執行跨儲存庫測試，分別指向已備妥 Go 相依及 Node 26 套件的消費端分支。Go overlay 不會寫入 CMS 工作目錄。測試只用合成資料、回環 TLS、替身供應商與代理。

```sh
go mod verify
go vet ./...
go test -race -count=1 -v ./...
docker build -t hhc-ai-api:check .
```

啟用前依序驗證服務、CMS 文字、後台助理、LINE、PDF。各來源僅在完整設定且通過驗收後切入，發生異常時停用該功能或恢復已核准的上一版設定。禁止在單次請求失敗後繞過本服務直連供應商。

## 私人文件工作區

登入 HHC Account 後從 Open WebUI 左側的「教會設定與服務」開啟私人文件。AI 使用者和 AI 管理員都能處理自己的文件。管理員另可使用後台助理，仍須通過每項業務授權。文件處理不會建立網站資產。網站正式檔案需經原本的 CMS 及 Asset API 流程。

支援 UTF-8 TXT、Markdown、CSV、一般 DOCX、XLSX、PPTX、文字型 PDF、JPG、PNG。最多四件，含一張圖片。以固定程式擷取文字與表格、計算數值欄合計及平均、縮小並重編圖片。超過 80 頁、單份擷取文字超過 120000 位元組、合計提問內容超過 220000 位元組、密碼保護、巨集與外部關聯等情況會拒絕。無法擷取無文字的掃描 PDF，工作簿只讀快取數值。原檔名稱只在分頁記憶體保留。

選擇 Word、簡報、Excel、長條圖或純文字可將回答另存新版，輸出受 4096 tokens 限制，不保留原版式、公式或全部嵌入物件。文件面板只提交本次指示和勾選內容，不附帶一般聊天記錄。無任意程式執行、檔案工具或網址抓取權限。模型回覆只當文字資料處理。試算表輸出禁止公式與自動連結。若輸出不符合選定格式或空間不足，保留回答並提示未存檔。上線條件見 [私有入口](infra/README.md)。

## 後台操作

HHC 全域管理員可從左側教會設定與服務開啟後台操作，無須另外授予個別業務權限。後端仍以本人身分驗證每次操作。搜尋文字留在本機，要求 AI 建議時只送核准代碼。管理員也只有原生 WebUI user 權限。模型無法存取後台憑證或按下確認。核對變更內容後兩分鐘內由本人確認一次，執行前重新讀取權限和版本。資料變動需重新預覽，結果不明先至原頁核對。

涵蓋消息、頁面、週報、錄影、通知、聚會、預約、資源、會員、組織、LINE 和帳號等工作。詳見 [操作及必要權限](agent_tools.go)。部分工作僅供核對，帳號啟停仍回後台操作。消息與通知先存繁中草稿，翻譯預覽須另行確認費用。報名業務等待正式契約。

開啟 AI 首頁時，HHC Account 會在同一裝置的登入仍有效時自動登入。AI 工作階段每次最長 15 分鐘。頁面可見且最近 10 分鐘有操作時，最後 3 分鐘由同一瀏覽器的分頁共用一次背景 SSO 驗證。HHC 與 WebUI 身分及角色都一致才更新，不重載對話或移動草稿。切換帳號、撤權、SSO 失效、網路中斷或瀏覽器阻擋驗證時，可能需要重新登入。尚未確認的操作可能需重新預覽，NAS 工作階段不延長。

「教會設定與服務 → 登出 AI」結束本機 AI 工作階段並通知其他分頁。瀏覽器保留登出記號 90 天，主動點選「使用 HHC 帳號登入 AI」才重新開始。共用裝置請另到 HHC 帳號中心登出。清除 Cookie 也會清除登出記號。AI 工作階段識別使用 HttpOnly Cookie，HHC 和 WebUI 登入權杖只在登入代理記憶體內。

以 `go test -race -run 'TestSilentSession|TestAccountAccess' .` 測試續期與撤權。將 MCP_TEST_PLAYWRIGHT 指向本機的 Playwright 套件後執行 `node renewal.browser.test.js`，以兩個本機 HTTPS 網域檢查重新導向、草稿、閒置和跨分頁登出。

啟用個人聊天清單後，普通對話由 Open WebUI 存在既有 WebUI 資料庫，重登後仍可續聊、改名、釘選、封存或逐筆刪除。一般對話可由模型自動產生標題、標籤與後續問題，輔助請求計入共用額度。可同時選取多個模型比較答案，各模型分別計量。請避免在對話放入密碼和個資，敏感問題先選臨時聊天。臨時聊天不加入清單，舊臨時聊天無法補回。只在本次對話續接上下文，不會把其他對話當成記憶。長對話仍受單次模型請求 64 則訊息（含系統規則）限制。

全域管理員與一般同工均使用本人對應的原生 user。拒絕分享、匯入、整批刪除、任意改寫歷史，以及透過管理身分讀取他人對話。未啟用或缺少必要權限欄位時只接受臨時聊天。聊天原文不寫入 AI 用量帳本。

### 週報圖片預留

限定 recognition 的 GPT-6.1 Terra 路由（含一般版與固定版），單張已驗證且明確指定 `detail=high` 的 PNG 的 Base64 傳輸部分超過 262,144 位元組時，以 262,144 個輸入單位預留。這是保守的服務估值，非供應商的實際計費公式。參照 [影像計量說明](https://developers.openai.com/api/docs/guides/images-vision) 的 30,000 個圖塊門檻，保留超過八倍空間。其餘內容、額外 4,096 單位、最高費率及輸出上限照舊預留，依回傳用量結算。若圖片格式、選項或模型改變，回到完整位元組計算。

## AI 全域設定及共用 Skills

全域管理員可在「教會設定與服務 → AI 全域設定」分別預覽、發布及回復共用人格 [SOUL.md](SOUL.md)、全域 AGENTS.md 與 NAS AGENTS.md。共用人格預設為 Ezra（以斯拉），只設定一般聊天及 NAS 摘要的稱呼與語氣。全域規則、NAS 規則及工具限制優先。未啟用 NAS 時仍可編輯人格及全域規則。

十二目錄模式在未發布自訂版本時採用經核對的部署規則，未啟用 NAS 時沿用[全域預設](chat-policy.md)。四款聊天模型依序套用共用人格與全域規則，NAS 問答再附加 NAS 規則與不可覆寫的工具限制。草稿測試只替換選取的文件，其餘沿用目前版本。發布後於下一次請求套用。同工文件工具及 MCP 仍只載入全域規則，不套用人格，保留既有輸出格式。CMS、LINE 與其他服務維持各自的規則。草稿測試使用一次共用 Luna 額度。歷史版本載入為草稿，核對後才能重新發布。版本衝突時先複製草稿，再重新載入。全域規則會送至模型，請勿包含秘密或個資。

規則由內部普通帳號以未啟用、沒有分享權限的保留 Skill 保存。只有全域管理員可透過同源的管理介面讀寫。瀏覽器不能直接存取該紀錄。讀取失敗或紀錄不符時停止請求，未找到紀錄才使用內建規則。

管理員在「共用 Skills」選取教會公告、週報編輯、會議紀錄、講道整理、代禱事項、活動企劃或文字校對範本，逐份核對後發布。已發布的同名技能不會被範本覆寫。同工可在聊天室輸入 `$` 選用，或複製成私人版本。技能不會授予後台或 NAS 權限。

## NAS 搜尋與文件

受控寫入與備份復原依 [NAS RW 分階段契約](MCP.md#nas-受控寫入分階段預設停用) 配置，先在固定子樹驗收全域管理員的 TXT、Markdown；預設停用，既有 RO 搜尋及文件摘要仍可用。

直接在聊天輸入「幫我找一下 NAS 裡的週報，找到後摘要」。Ezra 透過原生 MCP 使用已發布的 NAS AGENTS.md 與主題搜尋索引，查詢核准資料夾、選擇符合需求的文件並讀取文字。模型會在當次對話處理取得的文件內容。臨時對話可用於無需保存聊天的任務。

「教會設定與服務 → NAS 文件」以獨立頁面開啟。切換前只有全域管理員可用個人 Synology 帳號登入。唯讀服務啟用後，全域管理員和已授權同工選取核准的共用資料夾即可，無須提供 DSM 密碼。兩種角色目前都只能讀取。授予 `ai:webui:use` 前務必確認同工可讀取全部 12 個核准共用資料夾，服務帳號無法繼承個人 DSM 權限。排除個人空間、系統、備份、隱藏路徑及非預期掛載。不得在 ACL、路徑與中繼驗收前啟用。

輸入檔名的一部分後搜尋，最多列出 50 筆結果中的可讀候選。選擇文件才會重新核對檔案資訊、下載並擷取文字。支援 8 MiB 以內的 DOCX 與文字型 PDF，適用既有轉換器的安全和文字長度限制。預覽不會送交模型、建立聊天或寫入私人文件庫。重新讀取同一檔案需再次搜尋。

每次登入只在該分頁有效，最長 10 分鐘。使用完畢請按「切換資料夾或結束」，個人模式則按「登出 NAS」。關閉分頁會嘗試登出，若斷線或工作負載重新啟動，遠端工作階段可能需等待 NAS 自行清除。請勿使用共用瀏覽器儲存密碼。權限或帳號變更後須重新登入。

開發驗收只使用合成資料。設定 NAS_TEST_PLAYWRIGHT 指向本機 Playwright 套件的絕對路徑並安裝對應 Chromium 後，執行 `go test -race -count=1 -run '^TestNASReaderBrowser$' .`。測試會在 loopback 開啟暫時服務，以兩種角色和畫面寬度驗證登入、搜尋、明確選檔、純文字預覽及登出。

### Monthly usage

The staff tools menu exposes AI 用量 to current global admins only. It shows
Taipei-month estimated charges plus outstanding holds, with warnings at 80%
and 100%. These are local caps, not provider balances. User labels are scoped
pseudonyms. Missing identities, including pre-migration charges, stay unassigned.
The pinned chat server forwards identity to the loopback bridge only. Do not
enable forwarding to external endpoints. See infra/README.md for rollout order.


## Sunday audio jobs

The account sidecar checks the global administrator session and exposes the
fixed [native worker protocol](worker/README.md) only with a dedicated token.
Only the sidecar calls the private worker endpoint using its WebUI credential.
The inference service stores job metadata in its existing PostgreSQL database.
No audio, file paths, account names or credentials enter the queue.
See the [staged release and rollback](infra/README.md) before activation.

## Ezra

Ezra（以斯拉）是 Open WebUI 的共用人格，直接在聊天使用。四款模型均走 Native Function Calling。Open WebUI 自動探索已啟用的 Skills 和 MCP 工具，並將工具結果送回模型完成當次任務。全域管理員可在聊天查詢後台或提交 Windows 分檔，異動及新派工會出現原生確認。

## 通用 Agent 能力

全域管理員與已獲 AI 授權的同工使用相同的原生通用工具，NAS 與教會後台由各 MCP 工具依 HHC 身分查驗。

- 第一階段採官方 Open WebUI v0.14.2 完整映像及原生 DDGS 網路搜尋。搜尋工具可在聊天中自動調用，也可由本人關閉。外部搜尋與網頁擷取使用公開網路，既有 pgvector、OpenAI embedding、記憶、模型與 HHC MCP 保持原設定。
- 接續在完整映像上驗收本人原生檔案上傳、持久儲存與原生圖片辨識，再開啟瀏覽器 Python、文件與 Artifact 產製。子代理與背景自動化須完成原生工作階段和 HHC 授權的銜接。

各階段獨立驗收後發布，通用功能的開放對象一致。尚需完成的功能不因換成完整映像而自動啟用。

## 共用 Skill 與 MCP

[工具登錄與權限契約](MCP.md) 說明如何讓相容的唯讀工具重用同一個查詢入口。未掛載登錄資料時停用。啟用後由原生聊天工具自動探索並調用。此入口不會自動發現個人電腦上的工具。全域管理員可在「MCP 管理」測試受保護目錄內的工具、設定角色、啟用或停用。同工從「我的連結」自行授權及解除，個人 OAuth 可跨登入保留加密授權。需先建兩張 MCP 表與掛載專用金鑰。Google Drive 和 OneDrive 只列檔名，Canva 只列設計標題。這三項均需獨立登錄與驗收。

### 我的 MCP

同工與全域管理員可從左側「教會設定與服務 → 我的 MCP」自行登錄相容的遠端服務、設定個人認證及長期 OAuth 連結。原生聊天可探索並調用本人已連結的工具。個人工具與共用工具分屬不同授權，現有 AI API、模型、額度和業務服務維持原契約。詳細支援範圍及安全邊界見 [個人遠端工具](MCP.md#我的-mcp個人遠端工具)。

### 官方 Open WebUI OIDC 切換契約

`WEBUI_MCP_NATIVE_OIDC=true` 時，官方 Open WebUI 直接管理登入工作階段、聊天、記憶、Skills 及一般 Agent 功能。既有 sidecar 在 8081 只轉送官方介面並保留固定教會派工與 OAuth 回呼路徑，教會 MCP 在 127.0.0.1:8082/mcp 接收原生 Streamable HTTP。未啟用時仍使用既有登入模式。

- 官方模型連線 `/priv/v1/webui-native` 使用 `system_oauth`。聊天與本人模型查詢驗證 HHC OIDC access token、Account 即時資格和官方簽署的使用者 JWT；原用量帳本與額度路由沿用既有合約。向量使用另設的服務憑證，並以官方簽署的身分資訊核對本人資格。LINE、CMS 與其他工作量路由沿用各自服務帳號。
- 推論端需同時配置 `AI_WEBUI_NATIVE_TOKEN`、`AI_WEBUI_NATIVE_JWT_SECRET`、`AI_WEBUI_ACCOUNT_ADMISSION_TOKEN`。MCP 端需後兩項，官方 Open WebUI 使用 `FORWARD_USER_INFO_HEADER_JWT_SECRET` 與 `system_oauth`。HHC OIDC 的 `hhc_webui_email` 保持既有不可變識別碼。
- 原生 Skill 分享權限啟用後，擁有者可在 Open WebUI 選取公開給已登入同工的唯讀分享。本人也可撤回分享。既有私人 Skill 仍依原有授權管理；匿名訪客沒有 Skill 存取權。
- MCP 從原生聊天自動探索本人已啟用的工具。`hhc_cloud_connections` 與 `hhc_cloud_connection` 管理 Google Drive、OneDrive、Canva 等平台已登錄的 OAuth 連結。`my_mcp_list`、`my_mcp_add` 與 `my_mcp_manage` 管理本人遠端工具，沿用現有加密連結資料與註冊規則。
- 私人 MCP 的 Bearer、API Key 或 confidential OAuth client secret，透過原生 URL elicitation 開啟一次性同網域認證表單。只有原始已授權 HHC 身分與本人的官方 Open WebUI 瀏覽器工作階段能送出；工具參數、對話及工具結果皆不包含秘密。
- NAS、教會後台及 Windows 派工仍由各工具查核 HHC 角色與資格。教會後台的短期委派 token 僅供核准的既有工具呼叫。需要確認的操作透過原生 MCP form elicitation，未確認不執行。

此契約需先完成 Account OIDC、實際官方映像和各工具的切換驗收後才啟用。

### 原生圖片生成（預設停用）

推論端明確設定 `AI_WEBUI_NATIVE_IMAGES=true` 才開放私有 `POST /priv/v1/webui-native/images/generations`。共用既有 WebUI 服務憑證，圖片請求一律要求官方使用者簽章及 Account 即時資格。服務憑證與簽章只能在受信任的內部連線傳遞。短效簽章未綁定請求內容，不能當成單次授權。

- 只接受 `gpt-image-2.6-flare`、`n=1`、`size=1024x1024`、`quality=low`、文字 `prompt` 最多 4096 UTF-8 bytes。只回傳已驗證的 PNG，最多 6 MiB。無圖片編輯、影片、重送或 Azure 備援。
- 沿用 WebUI 並行限制與本人用量歸戶。依[模型費率](https://developers.openai.com/api/docs/models/gpt-image-2.6-flare)，文字輸入每百萬 tokens 5 美元，圖片輸出 30 美元。每張先預留 286,720 微美元，結算按回傳用量。狀態未知時保留預留款，實際超過預留仍計費並拒絕送回圖片。預留金額不保證上游最高收費。
- 另須核對教會 OpenAI 專案、金鑰和模型權限。WebUI 使用內部 AI API 位址與原生服務憑證，禁止直接套用供應商金鑰。原生圖片連線使用 `IMAGES_OPENAI_PARAMS={"quality":"low"}`。啟用功能與模型權限前應先驗證實際用量格式及上游費率。
- 服務端從既有使用者 HMAC 衍生 OpenAI 圖片專用的 `safety_identifier`，不傳送原始帳號或內部用量代碼，不接受呼叫端指定識別碼。
- 受保護環境可執行 `/hhc-ai-api image-ready`。僅在上述開關開啟後以既有供應商設定經 CONNECT proxy 唯讀查詢指定模型，單次、逾時十秒。只有輸出 `model_match` 且結束碼 0 表示模型可見。失敗只顯示 `disabled`、`invalid`、`unavailable` 或 `http_狀態碼`。不使用資料庫、不生成圖片。查詢成功仍須另行確認生成權限。
